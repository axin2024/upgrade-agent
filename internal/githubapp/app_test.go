package githubapp

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

type fixtureTransport http.HandlerFunc

func (transport fixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	http.HandlerFunc(transport).ServeHTTP(recorder, req)
	return recorder.Result(), nil
}

func TestInstallationDraftAndExactHeadChecks(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	app, err := New("17", pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	if err != nil {
		t.Fatal(err)
	}
	base, head, old := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40)
	branch := "upgrade-agent/" + strings.Repeat("a", 64)
	repository := "/repos/acme/quotes"
	repo := map[string]string{"full_name": "acme/quotes"}
	pull := map[string]any{
		"number": 4, "draft": true, "state": "open",
		"head": map[string]any{"ref": branch, "sha": head, "repo": repo},
		"base": map[string]any{"ref": "release/stable", "sha": base, "repo": repo},
	}
	var writes int
	app.client.Transport = fixtureTransport(func(w http.ResponseWriter, r *http.Request) {
		answer := func(value any) { _ = json.NewEncoder(w).Encode(value) }
		if r.URL.Path == "/app/installations/8/access_tokens" && r.Method == http.MethodPost {
			var in struct {
				Repositories []string          `json:"repositories"`
				Permissions  map[string]string `json:"permissions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || !slices.Equal(in.Repositories, []string{"quotes"}) ||
				len(in.Permissions) != 4 || in.Permissions["contents"] != "write" || in.Permissions["pull_requests"] != "write" ||
				in.Permissions["checks"] != "read" || in.Permissions["statuses"] != "read" || strings.Count(r.Header.Get("Authorization"), ".") != 2 {
				t.Error("JWT or scoped installation permissions differ")
				w.WriteHeader(http.StatusForbidden)
				return
			}
			answer(map[string]any{"token": "test-installation", "repositories": []any{repo}, "permissions": in.Permissions})
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-installation" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.Method + " " + strings.TrimPrefix(r.URL.Path, repository) {
		case "GET /git/ref/heads/release/stable":
			answer(map[string]any{"object": map[string]string{"sha": base}})
		case "GET /git/ref/heads/" + branch:
			answer(map[string]any{"object": map[string]string{"sha": head}})
		case "GET /pulls":
			if p := r.URL.Query(); p.Get("head") != "acme:"+branch || p.Get("base") != "release/stable" || p.Get("state") != "all" {
				t.Error("unscoped draft lookup")
			}
			if writes == 0 {
				answer([]any{})
				return
			}
			answer([]any{pull})
		case "POST /pulls":
			var in struct {
				Head  string
				Base  string
				Draft bool
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Head != branch || in.Base != "release/stable" || !in.Draft {
				t.Error("draft write did not match approved branch")
			}
			writes++
			w.WriteHeader(http.StatusGatewayTimeout)
		case "GET /pulls/4":
			answer(pull)
		case "GET /commits/" + head + "/check-runs":
			answer(map[string]any{"total_count": 3, "check_runs": []map[string]any{
				{"id": 4, "name": "test", "head_sha": old, "status": "completed", "conclusion": "success", "app": map[string]int{"id": 7}},
				{"id": 5, "name": "test", "head_sha": head, "status": "completed", "conclusion": "success", "app": map[string]int{"id": 9}},
				{"id": 3, "name": "test", "head_sha": head, "status": "in_progress", "app": map[string]int{"id": 7}},
			}})
		default:
			t.Errorf("unexpected endpoint: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	r, err := app.Open(t.Context(), Location{Owner: "acme", Name: "quotes", Installation: 8, Base: "release/stable"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.Open(t.Context(), Location{Owner: "other", Name: "quotes", Installation: 8, Base: "release/stable"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("installation authorized a different owner: %v", err)
	}
	for range 2 {
		p, err := r.CreateDraft(t.Context(), branch, head, base, "fixture")
		if err != nil || p.Number != 4 || !p.Draft || p.Head.SHA != head {
			t.Fatalf("draft: %+v %v", p, err)
		}
	}
	if writes != 1 {
		t.Fatalf("duplicate draft writes: %d", writes)
	}
	checks, err := r.Checks(t.Context(), head, []CheckRequirement{{Name: "test", Kind: "check", AppID: 7}})
	if err != nil || len(checks) != 1 || checks[0].Result != "pending" || checks[0].Head != head {
		t.Fatalf("checks: %+v %v", checks, err)
	}
}

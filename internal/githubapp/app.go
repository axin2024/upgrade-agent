package githubapp

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var ErrMissing = errors.New("GitHub object missing")
var ErrDenied = errors.New("GitHub installation permission is unavailable")
var ErrConflict = errors.New("GitHub ref or pull request has changed")

type App struct {
	id     string
	key    *rsa.PrivateKey
	host   string
	client *http.Client
}

type Location struct {
	Owner        string `json:"owner"`
	Name         string `json:"name"`
	Installation int64  `json:"installation_id"`
	Base         string `json:"target_branch"`
}

func New(id string, keyPEM []byte) (*App, error) {
	if value, err := strconv.ParseUint(id, 10, 64); err != nil || value == 0 {
		return nil, errors.New("invalid GitHub App ID")
	}
	block, tail := pem.Decode(keyPEM)
	if block == nil || len(bytes.TrimSpace(tail)) != 0 {
		return nil, errors.New("invalid GitHub App key")
	}
	var key *rsa.PrivateKey
	switch block.Type {
	case "RSA PRIVATE KEY":
		key, _ = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "PRIVATE KEY":
		value, _ := x509.ParsePKCS8PrivateKey(block.Bytes)
		key, _ = value.(*rsa.PrivateKey)
	}
	if key == nil || key.Size() < 256 || key.Validate() != nil {
		return nil, errors.New("invalid GitHub App signing key")
	}
	return &App{id: id, key: key, host: "https://api.github.com", client: &http.Client{
		Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (a *App) jwt() (string, error) {
	encoding := base64.RawURLEncoding
	now := time.Now()
	header := encoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payload, _ := json.Marshal(map[string]any{"iat": now.Add(-30 * time.Second).Unix(), "exp": now.Add(8 * time.Minute).Unix(), "iss": a.id})
	part := header + "." + encoding.EncodeToString(payload)
	sum := sha256.Sum256([]byte(part))
	signature, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, sum[:])
	return part + "." + encoding.EncodeToString(signature), err
}

type HTTPError struct{ Status int }

func (e *HTTPError) Error() string { return fmt.Sprintf("GitHub API returned HTTP %d", e.Status) }

func (e *HTTPError) Is(target error) bool {
	switch target {
	case ErrMissing:
		return e.Status == 404
	case ErrDenied:
		return e.Status == 401 || e.Status == 403
	case ErrConflict:
		return e.Status == 409 || e.Status == 422
	default:
		return false
	}
}

func (a *App) request(ctx context.Context, token, method, endpoint string, body, out any) error {
	var input io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return err
		}
		input = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.host+endpoint, input)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := a.client.Do(req)
	if err != nil {
		return errors.New("GitHub request did not return a response")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return &HTTPError{response.StatusCode}
	}
	if out == nil {
		return nil
	}
	const maxResponse = 24 << 20
	bodyBytes, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil {
		return err
	}
	if len(bodyBytes) > maxResponse {
		return errors.New("GitHub response exceeds the supported size")
	}
	if err := json.Unmarshal(bodyBytes, out); err != nil {
		return errors.New("GitHub returned unexpected response data")
	}
	return nil
}

type Repository struct {
	app      *App
	location Location
	root     string
	token    string
}

func (a *App) Open(ctx context.Context, location Location) (*Repository, error) {
	if a == nil || !location.Valid() {
		return nil, ErrDenied
	}
	jwt, err := a.jwt()
	if err != nil {
		return nil, err
	}
	required := map[string]string{"contents": "write", "pull_requests": "write", "checks": "read", "statuses": "read"}
	var granted struct {
		Token        string            `json:"token"`
		Permissions  map[string]string `json:"permissions"`
		Repositories []struct {
			FullName string `json:"full_name"`
		} `json:"repositories"`
	}
	err = a.request(ctx, jwt, http.MethodPost, "/app/installations/"+strconv.FormatInt(location.Installation, 10)+"/access_tokens",
		map[string]any{"repositories": []string{location.Name}, "permissions": required}, &granted)
	if err != nil {
		return nil, err
	}
	if granted.Token == "" || len(granted.Repositories) != 1 || !strings.EqualFold(granted.Repositories[0].FullName, location.Owner+"/"+location.Name) {
		return nil, ErrDenied
	}
	for name, permission := range required {
		if granted.Permissions[name] != permission {
			return nil, ErrDenied
		}
	}
	return &Repository{app: a, location: location, token: granted.Token,
		root: "/repos/" + url.PathEscape(location.Owner) + "/" + url.PathEscape(location.Name)}, nil
}

func (r *Repository) send(ctx context.Context, method, endpoint string, body, out any) error {
	return r.app.request(ctx, r.token, method, r.root+endpoint, body, out)
}

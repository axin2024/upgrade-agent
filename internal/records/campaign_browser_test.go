package records

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

type campaignBrowser struct {
	t        *testing.T
	endpoint string
	evidence string
}

func startCampaignBrowser(t *testing.T, dsn string) *campaignBrowser {
	t.Helper()
	evidence := os.Getenv("UPGRADE_CAMPAIGN_EVIDENCE")
	if evidence == "" {
		return nil
	}
	must(t, os.MkdirAll(evidence, 0755))
	log := filepath.Join(evidence, "workspace.log")
	serviceLog, err := os.Create(log)
	must(t, err)
	t.Cleanup(func() { _ = serviceLog.Close() })
	binary := filepath.Join(t.TempDir(), "upgrade-agent.exe")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "../../cmd/upgrade-agent")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build browser fixture: %v\n%s", err, output)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	must(t, err)
	address := listener.Addr().String()
	must(t, listener.Close())
	server := exec.Command(binary, "serve", "-listen", address)
	server.Env = append(os.Environ(), "UPGRADE_MYSQL_DSN="+dsn, "UPGRADE_DOCKER=", "UPGRADE_MODEL_URL=")
	server.Stderr, server.Stdout = serviceLog, serviceLog
	must(t, server.Start())
	t.Cleanup(func() { _ = server.Process.Kill(); _ = server.Wait() })
	endpoint := "http://" + address
	client := &http.Client{Timeout: time.Second}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		if response, err := client.Get(endpoint + "/healthz"); err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return &campaignBrowser{t: t, endpoint: endpoint, evidence: evidence}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("browser fixture HTTP service unavailable, see %s", log)
	return nil
}

func (browser *campaignBrowser) run(stage string, input map[string]any, result any) {
	browser.t.Helper()
	input["stage"], input["origin"], input["evidence"] = stage, browser.endpoint, browser.evidence
	data, err := json.Marshal(input)
	must(browser.t, err)
	command := exec.CommandContext(browser.t.Context(), "node", "../../scripts/browser-campaign-delivery.cjs")
	command.Stdin = bytes.NewReader(data)
	output, err := command.Output()
	if failure, ok := err.(*exec.ExitError); ok {
		browser.t.Fatal(fmt.Errorf("campaign browser %s: %w\n%s", stage, err, failure.Stderr))
	}
	must(browser.t, err)
	if result != nil {
		must(browser.t, json.Unmarshal(output, result))
	}
	must(browser.t, os.WriteFile(filepath.Join(browser.evidence, stage+".json"), output, 0644))
}

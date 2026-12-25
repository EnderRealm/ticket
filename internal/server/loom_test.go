package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWeaverLoom(t *testing.T) {
	root, ms := fixture(t)
	disabled := start(t, root, ms)
	if status, _ := apiPost(t, disabled.url, ownerToken, "loom/sessions", map[string]any{}); status != 503 {
		t.Fatal(status)
	}
	disabled.stop()

	bin := filepath.Join(t.TempDir(), "loom")
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
echo 'stderr must stay private' >&2
case "$*" in
    "sessions --project=ticket --project=loom --since=2026-10-02 --cursor=page2 --limit=1000")
        echo '{"state":"empty","sessions":[]}' ;;
    "session-report --agent=codex-cli --session=--db=bad --limit=1000")
        echo '{"state":"not_found","session":null}'
        exit 1 ;;
    "cost-report --since=2026-10-02")
        echo '{"runs":[{"ticket":"ticket/a-0001","cost_usd":0},{"ticket":"loom/a-0001","cost_usd":19},{"ticket":"a-0001","cost_usd":4}]}' ;;
    "run-report --run=worker-2")
        echo '{"run":{"run_id":"worker-2"}}' ;;
    "sessions --project=unavailable --limit=1000")
        echo '{"state":"unavailable","reason":{"code":"store_missing"}}'
        exit 1 ;;
    *) echo 'no document'; exit 1 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"loom", filepath.Dir(bin), bin + ".missing"} {
		if WithLoom(path)(&api{}) == nil {
			t.Errorf("accepted %q", path)
		}
	}
	srv := start(t, root, ms, WithLoom(bin))
	var dashboard struct {
		Available bool `json:"loom_available"`
	}
	if status, body := apiGet(t, srv.url, ownerToken, "/api/dashboard"); status != 200 || json.Unmarshal(body, &dashboard) != nil || !dashboard.Available || strings.Contains(string(body), bin) {
		t.Fatal("Loom discovery")
	}
	if status, _ := request(t, "POST", srv.url+"/api/loom/sessions", "", nil); status != 401 {
		t.Errorf("anonymous report %d", status)
	}
	for _, tc := range []struct {
		path, body string
		status     int
		want       string
	}{
		{"sessions", `{"projects":["ticket","loom"],"since":"2026-10-02","cursor":"page2"}`, 200, "empty"},
		{"sessions", `{"projects":["unavailable"]}`, 200, "store_missing"},
		{"session-report", `{"agent":"codex-cli","session":"--db=bad"}`, 200, "not_found"},
		{"run-report", `{"run":"worker-2"}`, 200, "worker-2"},
		{"cost-report", `{"projects":["ticket"],"since":"2026-10-02"}`, 200, `"runs":[{"ticket":"ticket/a-0001","cost_usd":0}]`},
		{"cost-report", `{"projects":["missing"],"since":"2026-10-02"}`, 200, `"runs":[]`},
		{"cost-report", `{}`, 400, ""},
		{"cost-report", `{"projects":["ticket"],"cursor":"more"}`, 400, ""},
		{"run-report", `{"run":"missing"}`, 502, "loom_unavailable"},
		{"sessions", `{}`, 400, ""},
		{"sessions", `{"projects":[""]}`, 400, ""},
		{"session-report", `{"session":"s-1"}`, 400, ""},
		{"sessions", `{"projects":["ticket"],"db":"other"}`, 400, ""},
		{"sessions?project=all", `{"projects":["ticket"]}`, 400, ""},
		{"sessions", `{"projects":["ticket"]}{}`, 400, ""},
		{"summarize", `{"run":"worker-2"}`, 400, ""},
	} {
		status, body := request(t, "POST", srv.url+"/api/loom/"+tc.path, "Bearer "+clientToken, []byte(tc.body))
		if status != tc.status || !strings.Contains(string(body), tc.want) || strings.Contains(string(body), "stderr") {
			t.Errorf("%s %s: %d %s", tc.path, tc.body, status, body)
		}
	}
}

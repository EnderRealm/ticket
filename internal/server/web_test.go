package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/EnderRealm/ticket/v8/pkg/ticket"
)

func TestWeaverShell(t *testing.T) {
	root, ms := fixture(t)
	srv := start(t, root, ms)
	for _, path := range []string{"/", "/web/app.js", "/web/reader.js", "/web/style.css", "/web/tokens.css"} {
		code, body := request(t, http.MethodGet, srv.url+path, "", nil)
		if code != http.StatusOK || len(body) == 0 || bytes.Contains(body, []byte("loom/l-0003")) {
			t.Errorf("GET %s returned %d, %d bytes", path, code, len(body))
		}
		if path == "/" && !bytes.Contains(body, []byte("Inbox · Weaver")) {
			t.Errorf("unexpected index: %s", body)
		}
	}
	for path, want := range map[string]int{
		"/api/dashboard": 401, "/api/graph": 401, "/mcp": 401,
		"/other": 404, "/web/": 404, "/web/unknown.js": 404, "/healthz": 200,
	} {
		if code, _ := request(t, http.MethodGet, srv.url+path, "", nil); code != want {
			t.Errorf("GET %s: got %d, want %d", path, code, want)
		}
	}
}

func TestWeaverDashboard(t *testing.T) {
	root, ms := fixture(t)
	if err := ms.Create(mk("loom/finished-1000", ticket.TypeFeature, ticket.StatusDone, "")); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"warp/same-1234", "loom/same-1234"} {
		item := mk(id, ticket.TypeFeature, ticket.StatusTesting, "_root/idea-0001")
		item.Body = "\n## Description\n\nOnly visible in detail.\n\n## Acceptance Criteria\n\n- Visible\n  test: Check the screen.\n- Reviewed\n"
		if err := ms.Create(item); err != nil {
			t.Fatal(err)
		}
	}
	srv := start(t, root, ms)
	type row struct {
		Ticket            struct{ ID, Status string }
		Frontier, Blocked bool
		Parent, Revision  string
		HasCriteria       bool `json:"has_criteria"`
		TestCount         int  `json:"test_count"`
	}
	for _, token := range []string{ownerToken, clientToken} {
		status, body := apiGet(t, srv.url, token, "/api/dashboard")
		if status != 200 || bytes.Contains(body, []byte("Only visible in detail.")) ||
			bytes.Contains(body, []byte("Check the screen.")) {
			t.Fatalf("unexpected dashboard (%d): %s", status, body)
		}
		var d struct {
			Snapshot, Version       string
			Complete                bool
			Namespaces, Diagnostics []string
			Tickets                 []row
		}
		if err := json.Unmarshal(body, &d); err != nil {
			t.Fatal(err)
		}
		snap, err := srv.live.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		if d.Snapshot != snap.Revision() || d.Version != "test" || d.Complete || len(d.Diagnostics) == 0 ||
			len(d.Namespaces) != 3 || len(d.Tickets) != len(snap.Tickets) {
			t.Fatalf("dashboard missing the snapshot's partial state: %+v", d)
		}
		byID := map[string]row{}
		for _, r := range d.Tickets {
			byID[r.Ticket.ID] = r
		}
		if !byID["loom/l-0003"].Frontier || !byID["loom/l-0004"].Blocked || byID["loom/l-0004"].Frontier {
			t.Fatalf("frontier and dependency state: %+v", byID)
		}
		finished := byID["loom/finished-1000"]
		shown := mustPost(t, srv.url, token, "ticket_show", map[string]any{"id": finished.Ticket.ID})
		if finished.Revision == "" || finished.Revision != shown["precondition"] {
			t.Fatal("finished ticket cannot be checked against its detail revision")
		}
		for _, id := range []string{"warp/same-1234", "loom/same-1234"} {
			got := byID[id]
			if got.Parent != "_root/idea-0001" || !got.HasCriteria || got.TestCount != 1 || got.Revision == "" {
				t.Fatalf("bad testing summary for %s: %+v", id, got)
			}
			record := mustPost(t, srv.url, token, "ticket_show", map[string]any{"id": id})
			if record["id"] != id || record["precondition"] != got.Revision ||
				!strings.Contains(record["description"].(string), "Only visible in detail.") {
				t.Fatalf("detail for %s: %v", id, record)
			}
		}
	}
}

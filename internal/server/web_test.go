package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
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
	for _, path := range []string{"/", "/web/app.js", "/web/style.css"} {
		resp, err := http.Get(srv.url + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		policy := strings.Split(resp.Header.Get("Content-Security-Policy"), "; ")
		for _, want := range []string{"default-src 'self'", "script-src 'self'", "style-src 'self' 'unsafe-inline'", "connect-src 'self'",
			"object-src 'none'", "base-uri 'none'", "frame-ancestors 'none'"} {
			if !slices.Contains(policy, want) {
				t.Errorf("GET %s: policy %q lacks %s", path, policy, want)
			}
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

func TestWeaverGuardedEdit(t *testing.T) {
	root, ms := fixture(t)
	srv := start(t, root, ms)
	record := mustPost(t, srv.url, clientToken, "ticket_create", map[string]any{
		"project": "_root", "title": "Decide which steps need an operator",
		"tags": "planning", "parent": "warp/e-0005", "deps": []string{"loom/l-0003"},
		"description": "First draft", "design": "Plan A", "acceptance": "- Decide",
	})
	id := record["id"].(string)
	show := func() map[string]any {
		return mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": id})
	}
	first := show()
	if !strings.HasPrefix(id, "_root/") || len(first["deps"].([]any)) != 1 {
		t.Fatalf("create lost scope or deps: %v", first)
	}
	for _, bad := range []map[string]any{{"deps": []string{"loom/l-000"}}, {"deps": []string{id}}, {"parent": "loom/l-0003"}, {"clear_fields": []string{"status"}}} {
		bad["title"], bad["id"], bad["precondition"] = "Rejected", id, first["precondition"]
		status, _ := apiPost(t, srv.url, clientToken, "ticket_edit", bad)
		if status == 200 || show()["precondition"] != first["precondition"] {
			t.Fatalf("edit should be refused intact: %v", bad)
		}
	}
	mustPost(t, srv.url, ownerToken, "ticket_dep", map[string]any{"id": id, "dep_id": "loom/l-0003", "action": "add", "cargo": "Data model"})
	edit := map[string]any{"id": id, "precondition": first["precondition"], "title": "Final decision", "priority": 0,
		"clear_fields": []string{"tags", "design", "acceptance", "description"}, "parent": "", "deps": []string{"loom/l-0003", "warp/w-0002"}}
	code, body := apiPost(t, srv.url, clientToken, "ticket_edit", edit)
	wantError(t, "competing update", code, body, http.StatusConflict, kindPreconditionConflict)
	edit["precondition"] = show()["precondition"]
	mustPost(t, srv.url, clientToken, "ticket_edit", edit)
	latest := show()
	for _, key := range []string{"description", "design", "tags", "acceptance_criteria", "parent"} {
		if _, ok := latest[key]; ok {
			t.Errorf("%s was not cleared: %v", key, latest[key])
		}
	}
	if latest["title"] != edit["title"] || len(latest["deps"].([]any)) != 2 || latest["dep_cargo"].(map[string]any)["loom/l-0003"] != "Data model" {
		t.Fatalf("unexpected result: %v", latest)
	}
	mustPost(t, srv.url, clientToken, "ticket_edit", map[string]any{"id": id, "precondition": latest["precondition"], "deps": []string{}, "status": "ready"})
	ready := show()
	if len(ready["deps"].([]any)) != 0 || ready["dep_cargo"] != nil || ready["status"] != "ready" {
		t.Fatalf("unexpected ready ticket: %v", ready)
	}
}

func TestWeaverDashboard(t *testing.T) {
	root, ms := fixture(t)
	if err := ms.Create(mk("loom/finished-1000", ticket.TypeFeature, ticket.StatusDone, "")); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"warp/same-1234", "loom/same-1234"} {
		item := mk(id, ticket.TypeFeature, ticket.StatusTesting, "_root/idea-0001")
		item.Body = "\n## Description\n\nOnly visible in detail.\n\n## Acceptance Criteria\n\n- Visible\n  test: Check the screen.\n- Reviewed\n  verify: go test ./...\n- Mobile\n  test: Check phone.\n"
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
		Checks            []manualCheck
		TestCount         int `json:"test_count"`
	}
	for _, token := range []string{ownerToken, clientToken} {
		status, body := apiGet(t, srv.url, token, "/api/dashboard")
		if status != 200 || bytes.Contains(body, []byte("Only visible in detail.")) ||
			bytes.Contains(body, []byte("verify: go test")) {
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
			if got.Parent != "_root/idea-0001" || !got.HasCriteria || got.TestCount != 2 || len(got.Checks) != 2 || got.Checks[0].Instruction != "Check the screen." || got.Checks[1].Criterion != "Mobile" || got.Revision == "" {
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

func TestWeaverManualResult(t *testing.T) {
	root, ms := fixture(t)
	item := mk("warp/test-0007", ticket.TypeBug, ticket.StatusTesting, "")
	item.Body = "\n## Acceptance Criteria\n\n- Small\n  test: Read the header.\n- Build\n  verify: go test ./...\n- Large\n  test: Compare columns.\n"
	if err := ms.Create(item); err != nil {
		t.Fatal(err)
	}
	srv := start(t, root, ms)
	show := func() map[string]any {
		return mustPost(t, srv.url, clientToken, "ticket_show", map[string]any{"id": item.ID})
	}
	act := func(verb string) map[string]any {
		return map[string]any{"id": item.ID, "precondition": show()["precondition"], "action_id": verb, "transition": verb, "note": "Checked the affected columns"}
	}
	fail := act("fail")
	fail["checks"] = []int{2}
	apply := func(args map[string]any) map[string]any {
		return mustPost(t, srv.url, ownerToken, "ticket_apply_action", args)
	}
	stale := act("pass")
	apply(fail)
	if apply(fail)["replayed"] != true {
		t.Fatal("failed check was duplicated")
	}
	code, body := apiPost(t, srv.url, ownerToken, "ticket_apply_action", stale)
	wantError(t, "stale pass", code, body, http.StatusConflict, kindPreconditionConflict)
	result := show()
	checks := result["last_test"].(map[string]any)["checks"].([]any)
	if len(checks) != 1 || checks[0].(map[string]any)["text"] != "Large" || result["status"] != "ready" {
		t.Fatalf("failed steps: %v", result)
	}
	apply(act("retest"))
	apply(act("pass"))
	if show()["status"] != "done" {
		t.Fatal("other client cannot see pass")
	}
}

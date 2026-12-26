package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EnderRealm/ticket/v8/pkg/ticket"
)

// forwarded is the request context Studio's Caddy hands the service: the
// public host, the tailnet peer's address and Tailscale identity headers,
// arriving over a connection from loopback. None of it names a caller.
var forwarded = map[string]string{
	"X-Forwarded-For":      "100.101.102.103",
	"X-Forwarded-Proto":    "https",
	"X-Forwarded-Host":     "tk.enderrealm.com",
	"Tailscale-User-Login": "steve@example.com",
	"Tailscale-User-Name":  "Steve",
}

// send sends one request as Caddy would forward it, with auth as the
// Authorization header when it is not empty, and returns the status and body.
// It never touches the test, so a goroutine other than the test's may call it.
func send(method, url, auth string, body []byte) (int, []byte, error) {
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Host = "tk.enderrealm.com"
	for k, v := range forwarded {
		req.Header.Set(k, v)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %s: %w", method, url, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}

// sendPost is send for /api/<op> with args as the JSON body, for a goroutine.
func sendPost(url, token, op string, args any) (int, []byte, error) {
	body, err := json.Marshal(args)
	if err != nil {
		return 0, nil, err
	}
	return send(http.MethodPost, url+"/api/"+op, "Bearer "+token, body)
}

// request is send on the test goroutine, failing the test when no answer
// comes back.
func request(t *testing.T, method, url, auth string, body []byte) (int, []byte) {
	t.Helper()
	status, data, err := send(method, url, auth, body)
	if err != nil {
		t.Fatal(err)
	}
	return status, data
}

func apiGet(t *testing.T, url, token, path string) (int, []byte) {
	t.Helper()
	return request(t, http.MethodGet, url+path, "Bearer "+token, nil)
}

// apiPost posts args as the JSON body of /api/<op>.
func apiPost(t *testing.T, url, token, op string, args any) (int, []byte) {
	t.Helper()
	body, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return request(t, http.MethodPost, url+"/api/"+op, "Bearer "+token, body)
}

// object decodes a JSON object body.
func object(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return m
}

// mustPost posts and fails the test unless the call answers 200.
func mustPost(t *testing.T, url, token, op string, args any) map[string]any {
	t.Helper()
	status, body := apiPost(t, url, token, op, args)
	if status != http.StatusOK {
		t.Fatalf("%s: %d %s", op, status, body)
	}
	return object(t, body)
}

// wantError checks an /api refusal: its status, and the error body's kind.
func wantError(t *testing.T, what string, status int, body []byte, wantStatus int, wantKind string) map[string]any {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("%s: %d %s, want %d %s", what, status, body, wantStatus, wantKind)
	}
	e := object(t, body)
	if e["kind"] != wantKind || e["error"] == "" {
		t.Fatalf("%s: error body %s, want kind %s", what, body, wantKind)
	}
	return e
}

// jsonEqual compares two JSON documents by value.
func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("decode %s: %v", a, err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return reflect.DeepEqual(x, y)
}

func revision(t *testing.T, srv *running) string {
	t.Helper()
	snap, err := srv.live.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return snap.Revision()
}

// subscription is one open GET /api/events.
type subscription struct {
	events chan sseEvent
	status int
	cancel func()
}

type sseEvent struct {
	ID   string
	Name string
	Data string
}

// subscribe opens the event stream as token, sending lastID as Last-Event-ID
// when it is not empty.
func subscribe(t *testing.T, url, token, lastID string) *subscription {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("GET /api/events: %v", err)
	}
	sub := &subscription{events: make(chan sseEvent, 64), status: resp.StatusCode}
	done := make(chan struct{})
	sub.cancel = func() {
		cancel()
		<-done
	}
	t.Cleanup(sub.cancel)
	go func() {
		defer close(done)
		defer resp.Body.Close()
		defer close(sub.events)
		scanner := bufio.NewScanner(resp.Body)
		var ev sseEvent
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case line == "":
				if ev != (sseEvent{}) {
					sub.events <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, "id: "):
				ev.ID = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "event: "):
				ev.Name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.Data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return sub
}

func (s *subscription) next(t *testing.T) sseEvent {
	t.Helper()
	select {
	case ev, ok := <-s.events:
		if !ok {
			t.Fatal("event stream ended")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event within 5s")
	}
	return sseEvent{}
}

// quiet fails the test if an event arrives within several poll intervals.
func (s *subscription) quiet(t *testing.T, why string) {
	t.Helper()
	select {
	case ev := <-s.events:
		t.Fatalf("%s: got event %+v", why, ev)
	case <-time.After(6 * eventPoll):
	}
}

// AC1: a paged read across projects and Root answers what tk answers, with
// mixed namespaces, one bare ID in two projects, Root membership and
// dependency state; a write between pages refuses the next page with the new
// revision; a skipped file is reported; an empty project is an empty success.
func TestHostedAPIReadParity(t *testing.T) {
	root, ms := fixture(t)
	for _, tk := range []*ticket.Ticket{
		mk("warp/same-0007", ticket.TypeFeature, ticket.StatusReady, "", "loom/l-0004"),
		mk("loom/same-0007", ticket.TypeBug, ticket.StatusOpen, "_root/idea-0001"),
	} {
		if err := ms.Create(tk); err != nil {
			t.Fatal(err)
		}
	}
	// An empty project: catalogued, with a directory and no tickets.
	catalog, err := os.ReadFile(ticket.CatalogPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ticket.CatalogPath(root), append(catalog, "  vacant: {kind: project}\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tickets", "vacant"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := start(t, root, ms)

	const size = 3
	page := func(offset int, snapshot string) (int, []byte) {
		args := map[string]any{"all_projects": true, "include_closed": true, "limit": size, "offset": offset}
		if snapshot != "" {
			args["snapshot"] = snapshot
		}
		return apiPost(t, srv.url, clientToken, "ticket_list", args)
	}

	// Pages cut from one revision, then a write between pages.
	status, body := page(0, "")
	if status != http.StatusOK {
		t.Fatalf("page 1: %d %s", status, body)
	}
	first := object(t, body)["snapshot"].(string)
	if status, body = page(size, first); status != http.StatusOK {
		t.Fatalf("page 2: %d %s", status, body)
	}
	if err := ticket.NewMultiStore(filepath.Join(root, "tickets")).Create(mk("warp/w-0010", ticket.TypeFeature, ticket.StatusReady, "warp/e-0005")); err != nil {
		t.Fatal(err)
	}
	status, body = page(2*size, first)
	e := wantError(t, "page 3 after a write", status, body, http.StatusConflict, kindSnapshotChanged)
	current := revision(t, srv)
	if current == first || !strings.Contains(e["error"].(string), current) {
		t.Fatalf("refusal %q does not name the new revision %s", e["error"], current)
	}

	// Restart from offset 0 and read every page of the new revision.
	var rows []any
	var last map[string]any
	for offset, token := 0, ""; ; offset += size {
		status, body := page(offset, token)
		if status != http.StatusOK {
			t.Fatalf("page at %d: %d %s", offset, status, body)
		}
		last = object(t, body)
		token = last["snapshot"].(string)
		rows = append(rows, last["tickets"].([]any)...)
		if offset+size >= int(last["total"].(float64)) {
			break
		}
	}
	want := mcpList(t, root)
	if !reflect.DeepEqual(rows, want["tickets"]) {
		a, _ := json.MarshalIndent(rows, "", " ")
		b, _ := json.MarshalIndent(want["tickets"], "", " ")
		t.Errorf("paged rows differ from tk's listing\n--- api\n%s\n--- tk\n%s", a, b)
	}
	for _, k := range []string{"snapshot", "complete", "namespaces", "skipped_files", "total"} {
		if !reflect.DeepEqual(last[k], want[k]) {
			t.Errorf("%s = %v, tk reads %v", k, last[k], want[k])
		}
	}
	if last["complete"] != false || !strings.Contains(fmt.Sprint(last["skipped_files"]), "broken-9999.md") {
		t.Errorf("complete %v skipped_files %v: the broken file makes the read partial and is named", last["complete"], last["skipped_files"])
	}
	ids := map[string]bool{}
	for _, r := range rows {
		ids[r.(map[string]any)["id"].(string)] = true
	}
	if !ids["warp/same-0007"] || !ids["loom/same-0007"] || !ids["_root/idea-0001"] {
		t.Errorf("rows %v: want both same-0007 tickets and the Root epic, qualified", ids)
	}

	// Membership, dependency state and a bare ID two projects hold: every
	// answer is the one tk gives.
	for _, c := range []struct {
		op   string
		args map[string]any
	}{
		{"ticket_list", map[string]any{"parent": "_root/idea-0001", "limit": 0}},
		{"ticket_frontier", map[string]any{"all_projects": true}},
		{"ticket_ready", map[string]any{"all_projects": true}},
		{"ticket_blocked", map[string]any{"all_projects": true}},
		{"ticket_inbox", map[string]any{"all_projects": true}},
		{"ticket_search", map[string]any{"query": "same-0007", "all_projects": true}},
		{"ticket_show", map[string]any{"id": "_root/idea-0001"}},
		{"ticket_show", map[string]any{"id": "warp/same-0007"}},
		{"ticket_show", map[string]any{"id": "loom/same-0007"}},
		{"ticket_show", map[string]any{"id": "same-0007"}},
	} {
		status, body := apiPost(t, srv.url, ownerToken, c.op, c.args)
		text, refused := mcpCall(t, root, c.op, c.args)
		if refused {
			if status == http.StatusOK || object(t, body)["error"] != text {
				t.Errorf("%s %v: api %d %s, tk refuses %q", c.op, c.args, status, body, text)
			}
			continue
		}
		if status != http.StatusOK || !jsonEqual(t, body, []byte(text)) {
			t.Errorf("%s %v: api %d\n%s\ntk\n%s", c.op, c.args, status, body, text)
		}
	}
	// The bare ID is refused rather than resolved to one of the two.
	if status, _ := apiPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": "same-0007"}); status == http.StatusOK {
		t.Error("a bare ID two projects hold resolved to one of them")
	}
	// The membership the parent listing reports is the graph's.
	snap, err := srv.live.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	var children []string
	for _, c := range snap.Children("_root/idea-0001") {
		children = append(children, c.ID)
	}
	if want := []string{"loom/l-0003", "loom/same-0007", "warp/w-0002"}; !reflect.DeepEqual(children, want) {
		t.Errorf("Root epic children %v, want %v", children, want)
	}
	blocked := mustPost(t, srv.url, ownerToken, "ticket_blocked", map[string]any{"all_projects": true})
	if !strings.Contains(fmt.Sprint(blocked["tickets"]), "warp/same-0007") {
		t.Errorf("warp/same-0007 depends on a ready ticket in loom and is not blocked: %v", blocked["tickets"])
	}

	// A genuinely empty project is an empty success, partial while the broken
	// file stands and complete once it is gone.
	empty := mustPost(t, srv.url, clientToken, "ticket_list", map[string]any{"project": "vacant"})
	if tickets, ok := empty["tickets"].([]any); !ok || len(tickets) != 0 || empty["total"] != float64(0) {
		t.Errorf("empty project: %v", empty)
	}
	if err := os.Remove(filepath.Join(root, "tickets", "loom", "broken-9999.md")); err != nil {
		t.Fatal(err)
	}
	status, body = apiPost(t, srv.url, clientToken, "ticket_list", map[string]any{"project": "vacant"})
	text, _ := mcpCall(t, root, "ticket_list", map[string]any{"project": "vacant"})
	empty = object(t, body)
	if status != http.StatusOK || empty["complete"] != true || len(empty["tickets"].([]any)) != 0 || empty["skipped_files"] != nil || !jsonEqual(t, body, []byte(text)) {
		t.Errorf("empty project on a whole store: %d %s\ntk %s", status, body, text)
	}
}

// Every ticket's full row in one read: GET /api/graph?full=true answers each
// ticket as ticket_show answers it with every note, off one snapshot whose
// token and completeness it carries, and ticket_frontier's full rows are the
// same rows.
func TestHostedAPIFullGraph(t *testing.T) {
	root, ms := fixture(t)
	noted := mk("warp/w-0007", ticket.TypeFeature, ticket.StatusReady, "warp/e-0005")
	noted.Body = "\nWhat it is for.\n\n## Design\n\nHow it goes.\n\n## Acceptance Criteria\n\n- It builds.\n  verify: make\n"
	for i := range 25 {
		noted.Notes = append(noted.Notes, ticket.Note{Timestamp: time.Date(2026, 1, 2, 0, i, 0, 0, time.UTC), Text: fmt.Sprintf("note %d", i)})
	}
	// A description with no criteria is an audit finding the row carries.
	bare := mk("loom/l-0008", ticket.TypeFeature, ticket.StatusReady, "")
	bare.Body = "\nNo criteria here.\n"
	for _, tk := range []*ticket.Ticket{noted, bare} {
		if err := ms.Create(tk); err != nil {
			t.Fatal(err)
		}
	}
	srv := start(t, root, ms)

	full := func() map[string]any {
		t.Helper()
		status, body := apiGet(t, srv.url, clientToken, "/api/graph?full=true")
		if status != http.StatusOK {
			t.Fatalf("full graph: %d %s", status, body)
		}
		return object(t, body)
	}
	graph := full()
	snap, err := srv.live.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if graph["snapshot"] != snap.Revision() || graph["complete"] != false || !strings.Contains(fmt.Sprint(graph["diagnostics"]), "broken-9999.md") {
		t.Errorf("full graph snapshot %v complete %v diagnostics %v, want %s, false and the broken file", graph["snapshot"], graph["complete"], graph["diagnostics"], snap.Revision())
	}
	rows := graph["tickets"].([]any)
	if len(rows) != len(snap.Tickets) {
		t.Fatalf("%d rows for %d tickets", len(rows), len(snap.Tickets))
	}
	byID := map[string]map[string]any{}
	for i, r := range rows {
		row := r.(map[string]any)
		id := row["id"].(string)
		if id != snap.Tickets[i].ID {
			t.Errorf("row %d is %s, the graph's order has %s", i, id, snap.Tickets[i].ID)
		}
		// The row is ticket_show's plus the ticket's file.
		if file, _ := row[ticket.GraphFileKey].(string); !strings.Contains(file, "# Ticket "+id) {
			t.Errorf("%s: %s %q, want the ticket's file", id, ticket.GraphFileKey, file)
		}
		shownKeys := maps.Clone(row)
		delete(shownKeys, ticket.GraphFileKey)
		byID[id] = shownKeys
		got, _ := json.Marshal(shownKeys)
		shown := mustPost(t, srv.url, clientToken, "ticket_show", map[string]any{"id": id, "notes_limit": 0})
		want, _ := json.Marshal(shown)
		if !jsonEqual(t, got, want) {
			t.Errorf("%s: full row differs from ticket_show\nrow:  %s\nshow: %s", id, got, want)
		}
	}
	w := byID["warp/w-0007"]
	if notes := w["notes"].([]any); len(notes) != 25 || w["notes_total"] != float64(25) || w["description"] != "What it is for." || !strings.Contains(fmt.Sprint(w["acceptance_criteria"]), "verify: make") {
		t.Errorf("warp/w-0007 row: %d notes, notes_total %v, description %q, acceptance %q", len(notes), w["notes_total"], w["description"], w["acceptance_criteria"])
	}
	if e := byID["warp/e-0005"]; e["children_total"] != float64(2) || !strings.Contains(fmt.Sprint(e["children"]), "warp/w-0007") {
		t.Errorf("warp/e-0005 row: children_total %v children %v", e["children_total"], e["children"])
	}
	if a := byID["loom/l-0008"]["audit"]; !strings.Contains(fmt.Sprint(a), "empty-acceptance") {
		t.Errorf("loom/l-0008 audit %v, want empty-acceptance", a)
	}

	// ticket_frontier's full rows are the rows the full graph serves, without
	// the ticket's file.
	frontier := mustPost(t, srv.url, clientToken, "ticket_frontier", map[string]any{"all_projects": true, "full": true})
	if frontier["snapshot"] != graph["snapshot"] || len(frontier["tickets"].([]any)) == 0 {
		t.Errorf("full frontier: %v", frontier)
	}
	for _, r := range frontier["tickets"].([]any) {
		row := r.(map[string]any)
		got, _ := json.Marshal(row)
		want, _ := json.Marshal(byID[row["id"].(string)])
		if !jsonEqual(t, got, want) {
			t.Errorf("%s: full frontier row differs from the full graph's\nfrontier: %s\ngraph:    %s", row["id"], got, want)
		}
	}

	// A whole store reads complete; a value of full that is not a boolean is
	// refused.
	if err := os.Remove(filepath.Join(root, "tickets", "loom", "broken-9999.md")); err != nil {
		t.Fatal(err)
	}
	if g := full(); g["complete"] != true || g["snapshot"] == graph["snapshot"] {
		t.Errorf("after the repair: complete %v snapshot %v", g["complete"], g["snapshot"])
	}
	status, body := apiGet(t, srv.url, clientToken, "/api/graph?full=yes")
	wantError(t, "full=yes", status, body, http.StatusBadRequest, kindBadRequest)
}

// A client holding no store rebuilds the server's snapshot from one GET
// /api/graph?full=true through ticket.SnapshotFromGraph: over mixed
// namespaces, Root, cross-project parents, invalid parents, blocked deps, a
// claim and the test, mark, note, attachment and extra fields, its graph
// answers and its tickets are the server's, incomplete while the store is
// incomplete and complete once it is not.
func TestHostedAPIGraphRebuild(t *testing.T) {
	root, ms := fixture(t)
	catalog := "required_features: [root-namespace, cross-project-parents]\n" +
		"namespaces:\n  _root: {kind: root}\n  warp: {kind: project}\n  loom: {kind: project}\n  gone: {kind: project}\n"
	if err := os.WriteFile(ticket.CatalogPath(root), []byte(catalog), 0o644); err != nil {
		t.Fatal(err)
	}
	noted := mk("warp/w-0007", ticket.TypeFeature, ticket.StatusReady, "warp/e-0005")
	noted.Body = "\nWhat it is for.\n\n## Context\n\nProse no section holds.\n\n## Acceptance Criteria\n\n- It builds.\n  test: open the page\n"
	noted.Extra = map[string]string{"reviewer": "alice"}
	noted.Tests = []ticket.TestRow{
		{Result: ticket.TestFailed, Note: "broken on load", At: "2026-01-02T00:00:00Z", By: "steve", Commit: "abc123"},
		{Result: ticket.TestPassed, At: "2026-01-03T00:00:00Z", By: "steve", Commit: "def456"},
	}
	for i := range 3 {
		noted.Notes = append(noted.Notes, ticket.Note{Timestamp: time.Date(2026, 1, 2, 0, i, 0, 0, time.UTC), Text: fmt.Sprintf("note %d", i)})
	}
	if err := ticket.SetAttachment(noted, ticket.Attachment{ID: "pic-1", Role: ticket.AttachmentBefore, Link: "https://example.com/before.png"}); err != nil {
		t.Fatal(err)
	}
	marked := mk("loom/l-0008", ticket.TypeFeature, ticket.StatusOpen, "")
	marked.WorkflowKind = ticket.WorkflowGeneric
	marked.Marks = []ticket.MarkRow{
		{Result: ticket.MarkFailed, Note: "not yet", At: "2026-01-02T00:00:00Z", By: "steve", Host: "studio", Prior: ticket.StatusReady},
		{Result: ticket.MarkDone, Note: "installed", At: "2026-01-03T00:00:00Z", By: "steve", Host: "studio", Prior: ticket.StatusReady},
	}
	for _, tk := range []*ticket.Ticket{
		noted, marked,
		mk("loom/l-0009", ticket.TypeFeature, ticket.StatusReady, ""),
		mk("loom/l-0012", ticket.TypeFeature, ticket.StatusReady, "", "loom/l-9999"),
		mk("_root/r-0013", ticket.TypeFeature, ticket.StatusReady, ""),
	} {
		if err := ms.Create(tk); err != nil {
			t.Fatalf("Create %s: %v", tk.ID, err)
		}
	}
	if _, err := ticket.ClaimTicket(ms, "loom/l-0009", "weft-run-1", time.Hour, false); err != nil {
		t.Fatal(err)
	}
	// Parents no write accepts: a leaf under a leaf, and one under an epic in
	// a namespace that cannot be read.
	for ns, tk := range map[string]*ticket.Ticket{
		"warp": mk("w-0010", ticket.TypeFeature, ticket.StatusReady, "w-0006"),
		"loom": mk("l-0011", ticket.TypeFeature, ticket.StatusReady, "gone/g-0001"),
	} {
		data, err := ticket.Serialize(tk)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "tickets", ns, tk.ID+".md"), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	srv := start(t, root, ms)

	rebuild := func() (*ticket.Snapshot, *ticket.Snapshot) {
		t.Helper()
		status, body := apiGet(t, srv.url, clientToken, "/api/graph?full=true")
		if status != http.StatusOK {
			t.Fatalf("full graph: %d %s", status, body)
		}
		got, err := ticket.SnapshotFromGraph(bytes.NewReader(body))
		if err != nil {
			t.Fatalf("SnapshotFromGraph: %v", err)
		}
		want, err := srv.live.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		if got.Revision() != want.Revision() || got.Complete != want.Complete || !reflect.DeepEqual(got.Diagnostics(), want.Diagnostics()) ||
			!reflect.DeepEqual(got.Namespaces(), want.Namespaces()) || got.CrossProjectParents() != want.CrossProjectParents() {
			t.Errorf("rebuilt graph: revision %s complete %t namespaces %v cross-project %t diagnostics %v\nserver's:      revision %s complete %t namespaces %v cross-project %t diagnostics %v",
				got.Revision(), got.Complete, got.Namespaces(), got.CrossProjectParents(), got.Diagnostics(),
				want.Revision(), want.Complete, want.Namespaces(), want.CrossProjectParents(), want.Diagnostics())
		}
		if len(got.Tickets) != len(want.Tickets) {
			t.Fatalf("rebuilt %d tickets, the server holds %d", len(got.Tickets), len(want.Tickets))
		}
		ids := func(ts []*ticket.Ticket) []string {
			out := []string{}
			for _, tk := range ts {
				out = append(out, tk.ID)
			}
			return out
		}
		for i, w := range want.Tickets {
			g := got.Tickets[i]
			gf, _ := ticket.Serialize(g)
			wf, _ := ticket.Serialize(w)
			if g.ID != w.ID || string(gf) != string(wf) {
				t.Errorf("ticket %d: rebuilt\n%s\nserver's\n%s", i, gf, wf)
				continue
			}
			if g.Precondition() != w.Precondition() || ticket.RelationshipIssue(g) != ticket.RelationshipIssue(w) ||
				g.Body != w.Body || !reflect.DeepEqual(g.Notes, w.Notes) || !reflect.DeepEqual(g.Tests, w.Tests) || !reflect.DeepEqual(g.Marks, w.Marks) ||
				!reflect.DeepEqual(g.Extra, w.Extra) || !reflect.DeepEqual(ticket.Attachments(g), ticket.Attachments(w)) {
				t.Errorf("%s: rebuilt %+v\nserver's %+v", w.ID, g, w)
			}
			if gc, wc := ids(got.Children(w.ID)), ids(want.Children(w.ID)); !reflect.DeepEqual(gc, wc) {
				t.Errorf("%s: rebuilt children %v, server's %v", w.ID, gc, wc)
			}
			if got.IsBlocked(w.ID) != want.IsBlocked(w.ID) {
				t.Errorf("%s: rebuilt blocked %t, server's %t", w.ID, got.IsBlocked(w.ID), want.IsBlocked(w.ID))
			}
			gt, gok := got.Get(w.ID)
			wt, wok := want.Get(w.ID)
			if gok != wok || (gok && gt.ID != wt.ID) {
				t.Errorf("%s: rebuilt Get %t, server's %t", w.ID, gok, wok)
			}
		}
		if gf, wf := ids(got.Frontier()), ids(ticket.FrontierOf(srv.live.Store(), want.Tickets)); !reflect.DeepEqual(gf, wf) {
			t.Errorf("rebuilt frontier %v, server's %v", gf, wf)
		}
		return got, want
	}

	got, _ := rebuild()
	diagnostics := strings.Join(got.Diagnostics(), "; ")
	if got.Complete || !strings.Contains(diagnostics, "broken-9999.md") || !strings.Contains(diagnostics, `namespace "gone"`) {
		t.Errorf("incomplete store rebuilt complete %t, diagnostics %s", got.Complete, diagnostics)
	}
	if c := got.Children("_root/idea-0001"); len(c) != 2 {
		t.Errorf("_root/idea-0001 children %d, want the two cross-project leaves", len(c))
	}
	for id, want := range map[string]string{"warp/w-0010": "not an epic", "loom/l-0011": "could not be read", "warp/w-0007": ""} {
		tk, _ := got.Get(id)
		if issue := ticket.RelationshipIssue(tk); (want == "") != (issue == "") || !strings.Contains(issue, want) {
			t.Errorf("%s: relationship issue %q, want %q", id, issue, want)
		}
	}
	frontier := map[string]bool{}
	for _, tk := range got.Frontier() {
		frontier[tk.ID] = true
	}
	for id, want := range map[string]bool{"_root/r-0013": true, "loom/l-0003": true, "warp/w-0007": true, "loom/l-0009": false, "warp/w-0010": false, "loom/l-0011": false, "loom/l-0004": false, "loom/l-0012": false} {
		if frontier[id] != want {
			t.Errorf("%s in the rebuilt frontier: %t, want %t", id, frontier[id], want)
		}
	}

	// Repaired, the store rebuilds complete.
	if err := os.Remove(filepath.Join(root, "tickets", "loom", "broken-9999.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tickets", "gone"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, _ := rebuild(); !got.Complete || len(got.Diagnostics()) != 0 {
		t.Errorf("repaired store rebuilt complete %t, diagnostics %v", got.Complete, got.Diagnostics())
	}

	// The summary rows carry no file to rebuild from.
	_, body := apiGet(t, srv.url, clientToken, "/api/graph")
	if _, err := ticket.SnapshotFromGraph(bytes.NewReader(body)); err == nil || !strings.Contains(err.Error(), ticket.GraphFileKey) {
		t.Errorf("summary graph rebuilt: %v", err)
	}
}

// GET /api/graph?parent resolves the parent on the reading the rows come from,
// by the rules a local --parent uses: a fragment relative to project, an
// ambiguous one refused, a missing one not found, and one in a namespace that
// could not be read said to be there.
func TestHostedAPIGraphParent(t *testing.T) {
	root, ms := fixture(t)
	catalog := "required_features: [root-namespace, cross-project-parents]\n" +
		"namespaces:\n  _root: {kind: root}\n  warp: {kind: project}\n  loom: {kind: project}\n  gone: {kind: project}\n"
	if err := os.WriteFile(ticket.CatalogPath(root), []byte(catalog), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := start(t, root, ms)

	status, body := apiGet(t, srv.url, clientToken, "/api/graph?full=true&parent=0005&project=warp")
	if status != http.StatusOK {
		t.Fatalf("parent fragment: %d %s", status, body)
	}
	if g := object(t, body); g["parent"] != "warp/e-0005" || len(g["tickets"].([]any)) == 0 {
		t.Errorf("parent fragment: parent %v with %d rows, want warp/e-0005 and the graph", g["parent"], len(g["tickets"].([]any)))
	}
	for _, c := range []struct {
		query, text string
		status      int
		kind        string
	}{
		{"parent=w-00&project=warp", `ambiguous ID "w-00" matches: warp/w-0002, warp/w-0006`, http.StatusUnprocessableEntity, kindRefused},
		{"parent=warp/e-0404", "ticket warp/e-0404 not found", http.StatusNotFound, kindNotFound},
		{"parent=gone/g-0001", `ticket gone/g-0001 is in namespace "gone", which could not be read`, http.StatusUnprocessableEntity, kindRefused},
	} {
		status, body := apiGet(t, srv.url, clientToken, "/api/graph?"+c.query)
		if e := wantError(t, c.query, status, body, c.status, c.kind); !strings.Contains(e["error"].(string), c.text) {
			t.Errorf("%s: error %q, want %q", c.query, e["error"], c.text)
		}
	}
}

// AC2: two callers create, edit, note, relate and race for a claim; a stale
// write is a conflict that leaves the winner's state; every write is the
// authenticated caller's, and the workflow transitions are tk's.
func TestHostedAPIMutations(t *testing.T) {
	root, ms := fixture(t)
	srv := start(t, root, ms)

	acceptance := "- the page renders\n  test: open the page"
	created := mustPost(t, srv.url, ownerToken, "ticket_create", map[string]any{"title": "Shared work", "project": "warp", "description": "why", "acceptance": acceptance})
	id := created["id"].(string)
	other := mustPost(t, srv.url, clientToken, "ticket_create", map[string]any{"title": "Client's own", "project": "loom", "description": "why", "acceptance": "- it works"})
	mustPost(t, srv.url, clientToken, "ticket_edit", map[string]any{"id": id, "title": "Shared work, edited"})
	mustPost(t, srv.url, ownerToken, "ticket_add_note", map[string]any{"id": id, "text": "owner note"})
	mustPost(t, srv.url, clientToken, "ticket_dep", map[string]any{"id": id, "dep_id": "loom/l-0003", "action": "add"})
	mustPost(t, srv.url, ownerToken, "ticket_link", map[string]any{"id": id, "target_id": other["id"], "action": "add"})

	shown := mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": id})
	if shown["title"] != "Shared work, edited" || !reflect.DeepEqual(shown["deps"], []any{"loom/l-0003"}) || !reflect.DeepEqual(shown["links"], []any{other["id"]}) || len(shown["notes"].([]any)) != 1 {
		t.Fatalf("after both callers wrote: %v", shown)
	}

	// A body-supplied source is refused and writes nothing.
	status, body := apiPost(t, srv.url, clientToken, "ticket_add_note", map[string]any{"id": id, "text": "forged", "source": ownerName})
	wantError(t, "source argument", status, body, http.StatusBadRequest, kindBadRequest)

	// Both callers race for the claim: one holds it, the other is refused.
	type answer struct {
		status int
		body   []byte
		err    error
	}
	var wg sync.WaitGroup
	results := map[string]answer{}
	var mu sync.Mutex
	for _, c := range []struct{ token, owner string }{{ownerToken, "steve-session"}, {clientToken, "weft-session"}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, body, err := sendPost(srv.url, c.token, "ticket_claim", map[string]any{"id": id, "owner": c.owner})
			mu.Lock()
			results[c.owner] = answer{status, body, err}
			mu.Unlock()
		}()
	}
	wg.Wait()
	winner := ""
	for owner, a := range results {
		if a.err != nil {
			t.Fatalf("%s claim: %v", owner, a.err)
		}
		if a.status != http.StatusOK {
			wantError(t, "losing claim", a.status, a.body, http.StatusConflict, kindClaimConflict)
			continue
		}
		if winner != "" {
			t.Fatalf("both claims succeeded: %v", results)
		}
		winner = owner
	}
	if winner == "" {
		t.Fatalf("no claim succeeded: %v", results)
	}
	shown = mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": id})
	if claim, _ := shown["claim"].(map[string]any); claim["owner"] != winner || claim["live"] != true {
		t.Fatalf("claim after the race = %v, want %s's", shown["claim"], winner)
	}

	// Two actions held against one read: the first lands, the stale one is
	// a conflict and leaves the first's state.
	pre := shown["precondition"].(string)
	won := mustPost(t, srv.url, clientToken, "ticket_apply_action", map[string]any{"id": id, "action_id": "client-1", "precondition": pre, "note": "client decided"})
	if won["receipt"].(map[string]any)["source"] != clientName {
		t.Errorf("receipt %v, want source %s", won["receipt"], clientName)
	}
	status, body = apiPost(t, srv.url, ownerToken, "ticket_apply_action", map[string]any{"id": id, "action_id": "owner-1", "precondition": pre, "note": "owner decided", "transition": "reopen"})
	wantError(t, "stale action", status, body, http.StatusConflict, kindPreconditionConflict)
	after := mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": id})
	notes := fmt.Sprint(after["notes"])
	if after["status"] != shown["status"] || !strings.Contains(notes, "client decided") || strings.Contains(notes, "owner decided") || strings.Contains(notes, "forged") {
		t.Fatalf("after the stale action: status %v notes %s", after["status"], notes)
	}
	if claim, _ := after["claim"].(map[string]any); claim["owner"] != winner {
		t.Errorf("the stale action disturbed the claim: %v", after["claim"])
	}

	// Two edits decided on one read: the first lands, the second is a
	// conflict and the first's value stands.
	read := mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": id})["precondition"].(string)
	mustPost(t, srv.url, clientToken, "ticket_edit", map[string]any{"id": id, "precondition": read, "design": "the client's design"})
	status, body = apiPost(t, srv.url, ownerToken, "ticket_edit", map[string]any{"id": id, "precondition": read, "design": "the owner's design"})
	wantError(t, "stale edit", status, body, http.StatusConflict, kindPreconditionConflict)
	if got := mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": id}); got["design"] != "the client's design" {
		t.Fatalf("after the stale edit: design %q, want the client's", got["design"])
	}
	// Edits racing on one read: whichever check refuses a loser, it is the
	// same precondition conflict.
	read = mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": id})["precondition"].(string)
	const editors = 8
	edits := make([]answer, editors)
	for i := range editors {
		wg.Add(1)
		go func() {
			defer wg.Done()
			token := []string{ownerToken, clientToken}[i%2]
			status, body, err := sendPost(srv.url, token, "ticket_edit", map[string]any{"id": id, "precondition": read, "design": fmt.Sprintf("design %d", i)})
			edits[i] = answer{status, body, err}
		}()
	}
	wg.Wait()
	landed := 0
	for i, a := range edits {
		if a.err != nil {
			t.Fatalf("edit %d: %v", i, a.err)
		}
		if a.status == http.StatusOK {
			landed++
			continue
		}
		wantError(t, fmt.Sprintf("racing edit %d", i), a.status, a.body, http.StatusConflict, kindPreconditionConflict)
	}
	if landed != 1 {
		t.Fatalf("%d of %d edits on one read landed, want 1", landed, editors)
	}
	after = mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": id})

	// Workflow transitions answer as tk's own do on a twin of the ticket.
	twin := mk("warp/twin-0011", ticket.TypeFeature, ticket.Status(after["status"].(string)), "")
	twin.Body = "\n## Acceptance Criteria\n\n" + acceptance + "\n"
	if err := ms.Create(twin); err != nil {
		t.Fatal(err)
	}
	commit := strings.Repeat("ab", 20)
	for i, step := range []map[string]any{
		{"transition": "land", "commit": commit, "note": "landed"},
		{"transition": "fail", "checks": []int{1}, "note": "the page is blank"},
		{"transition": "land", "commit": strings.Repeat("cd", 20), "note": "landed again"},
		{"transition": "pass", "note": "looks right"},
	} {
		args := map[string]any{"id": id, "action_id": fmt.Sprintf("step-%d", i)}
		for k, v := range step {
			args[k] = v
		}
		got := mustPost(t, srv.url, clientToken, "ticket_apply_action", args)["ticket"].(map[string]any)
		req := ticket.ActionRequest{ID: twin.ID, ActionID: fmt.Sprintf("step-%d", i), Note: step["note"].(string), Transition: ticket.Transition(step["transition"].(string))}
		if c, ok := step["commit"]; ok {
			req.Commit = c.(string)
		}
		if _, ok := step["checks"]; ok {
			req.Checks = []int{1}
		}
		res, err := ticket.ApplyAction(ms, req)
		if err != nil {
			t.Fatalf("tk %s: %v", step["transition"], err)
		}
		if got["status"] != string(res.Ticket.Status) {
			t.Errorf("%s: api leaves %v, tk leaves %s", step["transition"], got["status"], res.Ticket.Status)
		}
		if lt, ok := got["last_test"].(map[string]any); ok && lt["by"] != clientName {
			t.Errorf("%s: last_test by %v, want %s", step["transition"], lt["by"], clientName)
		}
	}

	// The mutation log names the authenticated caller for every write.
	path := filepath.Join(root, "state", "warp", "mutations.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, bare := ticket.ParseNamespacedID(id)
	bySource := map[ticket.MutationOp][]string{}
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var e ticket.MutationEntry
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		if e.TicketID != bare {
			continue
		}
		if e.Source != ownerName && e.Source != clientName {
			t.Errorf("mutation %+v attributed to neither caller", e)
		}
		bySource[e.Operation] = append(bySource[e.Operation], e.Source)
	}
	if got := bySource[ticket.MutationCreate]; !reflect.DeepEqual(got, []string{ownerName}) {
		t.Errorf("create attributed to %v, want %s", got, ownerName)
	}
	if got := bySource[ticket.MutationDep]; !reflect.DeepEqual(got, []string{clientName}) {
		t.Errorf("dep attributed to %v, want %s", got, clientName)
	}
	if got := bySource[ticket.MutationLink]; !reflect.DeepEqual(got, []string{ownerName}) {
		t.Errorf("link attributed to %v, want %s", got, ownerName)
	}
	if got := bySource[ticket.MutationAddNote]; len(got) == 0 || got[0] != ownerName {
		t.Errorf("first note attributed to %v, want %s", got, ownerName)
	}
}

// An RFC3339 timestamp and a JSON object, which Shuttle records report moves
// as, are extra-field values over /api: ticket_edit takes them, and ticket_show
// and the full graph return each exactly as sent.
func TestAPIEditExtraPunctuation(t *testing.T) {
	root, ms := fixture(t)
	srv := start(t, root, ms)
	const id = "warp/w-0006"
	set := map[string]any{
		"report-decided-at": "2026-12-25T01:02:03.000Z",
		"report-undo":       `{"move":"keep","was":["ready", null],"note":"it's #1: \"a\" & b"}`,
	}
	for key, value := range set {
		mustPost(t, srv.url, clientToken, "ticket_edit", map[string]any{"id": id, "set": map[string]any{key: value}})
	}

	status, body := apiGet(t, srv.url, clientToken, "/api/graph?full=true")
	if status != http.StatusOK {
		t.Fatalf("full graph: %d %s", status, body)
	}
	var row map[string]any
	for _, r := range object(t, body)["tickets"].([]any) {
		if r := r.(map[string]any); r["id"] == id {
			row = r
		}
	}
	shown := mustPost(t, srv.url, clientToken, "ticket_show", map[string]any{"id": id})
	for key, value := range set {
		if shown[key] != value {
			t.Errorf("ticket_show %s = %#v, want %q", key, shown[key], value)
		}
		if row[key] != value {
			t.Errorf("full graph %s = %#v, want %q", key, row[key], value)
		}
	}
}

// AC3: a verify run made elsewhere is recorded with its ticket, acceptance ID
// and candidate; a changed contract refuses it; nothing runs on the server.
func TestHostedAPIVerificationReport(t *testing.T) {
	root, ms := fixture(t)
	srv := start(t, root, ms)

	marker := filepath.Join(t.TempDir(), "ran")
	created := mustPost(t, srv.url, ownerToken, "ticket_create", map[string]any{
		"title": "Reported work", "project": "loom", "description": "why",
		"acceptance": "- the marker is written\n  verify: touch " + marker + "\n- the docs read well",
	})
	id := created["id"].(string)
	criteria := mustPost(t, srv.url, clientToken, "ticket_criteria", map[string]any{"id": id})
	acceptanceID := criteria["acceptance_id"].(string)
	if n := len(criteria["criteria"].([]any)); n != 2 {
		t.Fatalf("%d criteria", n)
	}

	report := map[string]any{
		"id": id, "acceptance_id": acceptanceID, "candidate": "0123abcd", "dir": "/Users/dev/worktrees/reported",
		"results": []map[string]any{
			{"criterion": "the marker is written", "command": "touch " + marker, "status": "pass", "exit_code": 0},
			{"criterion": "the docs read well", "status": "unverified"},
		},
	}
	got := mustPost(t, srv.url, clientToken, "verification_reports", report)
	if got["id"] != id || got["acceptance_id"] != acceptanceID || got["candidate"] != "0123abcd" || got["dir"] != "/Users/dev/worktrees/reported" || got["ok"] != true {
		t.Errorf("report = %v", got)
	}
	shown := mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": id})
	recorded, _ := shown["test_results"].(string)
	for _, want := range []string{
		"checkout /Users/dev/worktrees/reported; acceptance " + acceptanceID + "; candidate 0123abcd",
		"- PASS (exit 0): the marker is written",
		"- UNVERIFIED: the docs read well",
	} {
		if !strings.Contains(recorded, want) {
			t.Errorf("Test Results lacks %q:\n%s", want, recorded)
		}
	}

	// The report `tk verify --json` prints posts as it stands, its summary,
	// ok, context and record_error included. The CLI prints the ticket's ID
	// bare, and here that bare ID is also a ticket in warp, so the caller
	// names its project.
	ns, bare := ticket.ParseNamespacedID(id)
	twin := mk("warp/"+bare, ticket.TypeFeature, ticket.StatusReady, "")
	if err := ms.Create(twin); err != nil {
		t.Fatal(err)
	}
	cli := ticket.NewVerifyReport(bare, ticket.VerifyProvenance{Dir: "/Users/dev/worktrees/cli", AcceptanceID: acceptanceID, Candidate: "cli-run"}, []ticket.VerifyResult{
		{Criterion: ticket.Criterion{Text: "the marker is written", Command: "touch " + marker}, Status: ticket.VerifyPass},
		{Criterion: ticket.Criterion{Text: "the docs read well"}, Status: ticket.VerifyUnverified},
	})
	cli.Context = &ticket.VerifyContext{Dir: "/Users/dev/worktrees/cli"}
	cli.RecordError = "recorded through the server instead"

	status, body := apiPost(t, srv.url, clientToken, "verification_reports", cli)
	if e := wantError(t, "bare id two projects hold, no project", status, body, http.StatusUnprocessableEntity, kindRefused); !strings.Contains(e["error"].(string), "ambiguous") {
		t.Errorf("refusal %q does not say the id is ambiguous", e["error"])
	}
	mismatch := cli
	mismatch.ID = id
	status, body = apiPost(t, srv.url, clientToken, "verification_reports?project=warp", mismatch)
	wantError(t, "qualified id in another project", status, body, http.StatusBadRequest, kindBadRequest)

	if got := mustPost(t, srv.url, clientToken, "verification_reports?project="+ns, cli); got["id"] != id {
		t.Errorf("recorded on %v, want %s", got["id"], id)
	}
	recorded, _ = mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": id})["test_results"].(string)
	if want := "checkout /Users/dev/worktrees/cli; acceptance " + acceptanceID + "; candidate cli-run"; !strings.Contains(recorded, want) {
		t.Errorf("Test Results after the CLI's report lacks %q:\n%s", want, recorded)
	}
	if other := mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": twin.ID}); other["test_results"] != nil {
		t.Errorf("the report also landed on %s: %v", twin.ID, other["test_results"])
	}

	// A ticket whose file cannot be read is told apart from a refusal.
	const broken = "loom/broken-9999"
	status, body = apiPost(t, srv.url, ownerToken, "ticket_edit", map[string]any{"id": broken, "title": "x"})
	wantError(t, "edit of an unreadable file", status, body, http.StatusUnprocessableEntity, kindUnreadable)
	status, body = apiPost(t, srv.url, ownerToken, "ticket_add_note", map[string]any{"id": broken, "text": "x"})
	wantError(t, "note on an unreadable file", status, body, http.StatusUnprocessableEntity, kindUnreadable)
	status, body = apiPost(t, srv.url, clientToken, "verification_reports", map[string]any{"id": broken, "acceptance_id": acceptanceID, "dir": "/d", "results": []any{}})
	wantError(t, "report on an unreadable file", status, body, http.StatusUnprocessableEntity, kindUnreadable)

	// The contract changes: the same report is refused and the record stays.
	mustPost(t, srv.url, ownerToken, "ticket_edit", map[string]any{"id": id, "acceptance": "- the marker is written\n  verify: touch " + marker + "\n- the docs read well\n- a third thing"})
	status, body = apiPost(t, srv.url, clientToken, "verification_reports", report)
	wantError(t, "report on changed criteria", status, body, http.StatusConflict, kindCriteriaChanged)
	again := mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": id})
	if again["test_results"] != recorded {
		t.Errorf("a refused report changed Test Results:\n%v", again["test_results"])
	}

	// Malformed reports and unknown tickets are told apart.
	criteria = mustPost(t, srv.url, clientToken, "ticket_criteria", map[string]any{"id": id})
	report["acceptance_id"] = criteria["acceptance_id"]

	// A run of one criterion names it and carries its one result, under the
	// whole contract's acceptance_id, and is recorded alone.
	one := map[string]any{
		"id": id, "acceptance_id": criteria["acceptance_id"], "candidate": "one-run", "dir": "/Users/dev/worktrees/one",
		"results": []map[string]any{{"criterion": "the docs read well", "status": "unverified"}},
	}
	if got := mustPost(t, srv.url, clientToken, "verification_reports?criterion=2", one); len(got["results"].([]any)) != 1 {
		t.Errorf("single-criterion report = %v", got)
	}
	recorded, _ = mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": id})["test_results"].(string)
	for _, want := range []string{"checkout /Users/dev/worktrees/one; acceptance " + criteria["acceptance_id"].(string) + "; candidate one-run", "- UNVERIFIED: the docs read well"} {
		if !strings.Contains(recorded, want) {
			t.Errorf("Test Results after a single-criterion report lack %q:\n%s", want, recorded)
		}
	}
	if strings.Contains(recorded, "the marker is written") || strings.Contains(recorded, "a third thing") {
		t.Errorf("a single-criterion report recorded other criteria:\n%s", recorded)
	}
	for q, want := range map[string]int{"criterion=0": http.StatusBadRequest, "criterion=x": http.StatusBadRequest, "criterion=4": http.StatusUnprocessableEntity} {
		status, _ := apiPost(t, srv.url, clientToken, "verification_reports?"+q, one)
		if status != want {
			t.Errorf("%s answered %d, want %d", q, status, want)
		}
	}
	status, body = apiPost(t, srv.url, clientToken, "verification_reports?criterion=1", report)
	wantError(t, "two results for one criterion", status, body, http.StatusUnprocessableEntity, kindRefused)
	one["acceptance_id"] = acceptanceID
	status, body = apiPost(t, srv.url, clientToken, "verification_reports?criterion=1", one)
	wantError(t, "single-criterion report on changed criteria", status, body, http.StatusConflict, kindCriteriaChanged)

	status, body = apiPost(t, srv.url, clientToken, "verification_reports", report)
	wantError(t, "two results for three criteria", status, body, http.StatusUnprocessableEntity, kindRefused)
	report["id"] = "loom/nope-0000"
	status, body = apiPost(t, srv.url, clientToken, "verification_reports", report)
	wantError(t, "unknown ticket", status, body, http.StatusNotFound, kindNotFound)

	// Running the criteria on the server is not served at all.
	for _, op := range []string{"ticket_verify", "ticket_verify_status", "ticket_verify_cancel"} {
		status, body = apiPost(t, srv.url, ownerToken, op, map[string]any{"id": id})
		wantError(t, op, status, body, http.StatusNotFound, kindNotServed)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("a verify command ran on the server: %s exists (%v)", marker, err)
	}
}

// AC4: a subscriber sees a concurrent write as one revision, nothing for a
// failed write, and after a disconnect and another client's edit recovers the
// current revision on reconnect, with no update lost or applied twice.
func TestHostedAPIResubscribe(t *testing.T) {
	root, ms := fixture(t)
	if err := os.Remove(filepath.Join(root, "tickets", "loom", "broken-9999.md")); err != nil {
		t.Fatal(err)
	}
	// A ticket whose stored parent no longer resolves, as a hand edit or a
	// store predating the rule leaves one: any write to it is refused.
	if err := ms.Create(mk("warp/orphan-0012", ticket.TypeFeature, ticket.StatusReady, "warp/e-0005")); err != nil {
		t.Fatal(err)
	}
	orphanPath := filepath.Join(root, "tickets", "warp", "orphan-0012.md")
	data, err := os.ReadFile(orphanPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphanPath, bytes.ReplaceAll(data, []byte("e-0005"), []byte("gone-0000")), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := start(t, root, ms)
	const id = "loom/l-0004"

	sub := subscribe(t, srv.url, ownerToken, "")
	if sub.status != http.StatusOK {
		t.Fatalf("subscribe: %d", sub.status)
	}
	r0 := sub.next(t)
	if r0.Name != "revision" || r0.ID != revision(t, srv) || !strings.Contains(r0.Data, `"complete":true`) {
		t.Fatalf("first event %+v, want the current revision %s", r0, revision(t, srv))
	}

	// Two callers write against one read at once: one lands.
	pre := mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": id})["precondition"].(string)
	var wg sync.WaitGroup
	statuses := map[string]int{}
	var mu sync.Mutex
	for _, c := range []struct{ token, action string }{{ownerToken, "owner-saw"}, {clientToken, "client-saw"}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, _, err := sendPost(srv.url, c.token, "ticket_apply_action", map[string]any{"id": id, "action_id": c.action, "precondition": pre, "note": c.action})
			if err != nil {
				t.Errorf("%s: %v", c.action, err)
			}
			mu.Lock()
			statuses[c.action] = status
			mu.Unlock()
		}()
	}
	wg.Wait()
	winner, loser := "owner-saw", "client-saw"
	if statuses[winner] != http.StatusOK {
		winner, loser = loser, winner
	}
	if statuses[winner] != http.StatusOK || statuses[loser] != http.StatusConflict {
		t.Fatalf("racing actions answered %v, want one 200 and one 409", statuses)
	}
	r1 := revision(t, srv)
	if ev := sub.next(t); ev.ID != r1 {
		t.Fatalf("event after the race %+v, want revision %s", ev, r1)
	}
	sub.quiet(t, "one write landed, so one revision")

	// A failed write sends nothing.
	loserToken := ownerToken
	if loser == "client-saw" {
		loserToken = clientToken
	}
	status, body := apiPost(t, srv.url, loserToken, "ticket_apply_action", map[string]any{"id": id, "action_id": loser, "precondition": pre, "note": loser})
	wantError(t, "stale retry", status, body, http.StatusConflict, kindPreconditionConflict)
	sub.quiet(t, "a failed write")

	// A link refused at its target leaves neither side written.
	nearPath := filepath.Join(root, "tickets", "loom", "l-0003.md")
	read := func() [2][]byte {
		var out [2][]byte
		for i, p := range []string{nearPath, orphanPath} {
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			out[i] = b
		}
		return out
	}
	before := read()
	status, body = apiPost(t, srv.url, ownerToken, "ticket_link", map[string]any{"id": "loom/l-0003", "target_id": "warp/orphan-0012", "action": "add"})
	if e := wantError(t, "link to a ticket with a broken parent", status, body, http.StatusUnprocessableEntity, kindRefused); !strings.Contains(e["error"].(string), "does not resolve") {
		t.Errorf("refusal %q does not name the parent", e["error"])
	}
	if after := read(); !bytes.Equal(after[0], before[0]) || !bytes.Equal(after[1], before[1]) {
		t.Errorf("a refused link changed a file:\n--- loom/l-0003 before\n%s\n--- after\n%s", before[0], after[0])
	}
	sub.quiet(t, "a refused link")

	// A link whose target project cannot be written leaves neither side
	// written either: the store refuses the write, not a rule.
	if os.Geteuid() != 0 {
		warpDir := filepath.Join(root, "tickets", "warp")
		farPath := filepath.Join(warpDir, "w-0002.md")
		read := func() [2][]byte {
			var out [2][]byte
			for i, p := range []string{nearPath, farPath} {
				b, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				out[i] = b
			}
			return out
		}
		if err := os.Chmod(warpDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(warpDir, 0o755) })
		before, rev := read(), revision(t, srv)
		status, body = apiPost(t, srv.url, ownerToken, "ticket_link", map[string]any{"id": "loom/l-0003", "target_id": "warp/w-0002", "action": "add"})
		if e := wantError(t, "link into a project that cannot be written", status, body, http.StatusUnprocessableEntity, kindRefused); !strings.Contains(e["error"].(string), "permission denied") {
			t.Errorf("refusal %q does not name the permission", e["error"])
		}
		if after := read(); !bytes.Equal(after[0], before[0]) || !bytes.Equal(after[1], before[1]) {
			t.Errorf("a link the store could not write changed a file:\n--- loom/l-0003 before\n%s\n--- after\n%s", before[0], after[0])
		}
		if got := revision(t, srv); got != rev {
			t.Errorf("revision moved from %s to %s", rev, got)
		}
		sub.quiet(t, "a link the store could not write")
		if err := os.Chmod(warpDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Disconnected, another client edits.
	sub.cancel()
	mustPost(t, srv.url, clientToken, "ticket_add_note", map[string]any{"id": id, "text": "while you were away"})
	r2 := revision(t, srv)

	// Reconnect from the last event seen: the current revision at once.
	sub = subscribe(t, srv.url, ownerToken, r1)
	if ev := sub.next(t); ev.ID != r2 {
		t.Fatalf("reconnect from %s: event %+v, want %s", r1, ev, r2)
	}
	// The winner, unsure its write landed, retries it: replayed, not reapplied.
	retried := mustPost(t, srv.url, map[string]string{"owner-saw": ownerToken, "client-saw": clientToken}[winner], "ticket_apply_action", map[string]any{"id": id, "action_id": winner, "precondition": pre, "note": winner})
	if retried["replayed"] != true {
		t.Errorf("retry of a landed action: %v", retried)
	}
	sub.quiet(t, "a replayed action")

	// The re-read is complete and current, every update once.
	st := object(t, func() []byte { _, b := apiGet(t, srv.url, ownerToken, "/api/status"); return b }())
	if st["snapshot"] != r2 || st["complete"] != true {
		t.Errorf("status %v, want snapshot %s complete", st, r2)
	}
	shown := mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": id})
	var texts []string
	for _, n := range shown["notes"].([]any) {
		texts = append(texts, n.(map[string]any)["text"].(string))
	}
	if !reflect.DeepEqual(texts, []string{winner, "while you were away"}) {
		t.Errorf("notes %q, want the winner's and the edit made while away, once each", texts)
	}

	// Reconnecting already current sends nothing until something changes.
	sub.cancel()
	sub = subscribe(t, srv.url, ownerToken, r2)
	sub.quiet(t, "reconnect at the current revision")
}

// AC6: the owner and a configured client read, subscribe and write; a peer
// with only network access — a loopback connection carrying what Caddy
// forwards and no valid bearer token — reads nothing, hears nothing and
// changes nothing.
func TestHostedAPICallerAccess(t *testing.T) {
	root, ms := fixture(t)
	srv := start(t, root, ms)

	files := func() map[string]string {
		out := map[string]string{}
		filepath.Walk(filepath.Join(root, "tickets"), func(p string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				data, _ := os.ReadFile(p)
				out[p] = string(data)
			}
			return nil
		})
		return out
	}
	before, rev := files(), revision(t, srv)

	report, _ := json.Marshal(map[string]any{"id": "loom/l-0004", "acceptance_id": "x", "dir": "/tmp", "results": []any{}})
	requests := []struct {
		method, path string
		body         string
	}{
		{http.MethodGet, "/api/status", ""},
		{http.MethodGet, "/api/graph", ""},
		{http.MethodGet, "/api/audit", ""},
		{http.MethodGet, "/api/events", ""},
		{http.MethodPost, "/api/ticket_list", `{"all_projects":true}`},
		{http.MethodPost, "/api/ticket_show", `{"id":"loom/l-0003"}`},
		{http.MethodPost, "/api/ticket_create", `{"title":"intruder","project":"warp"}`},
		{http.MethodPost, "/api/ticket_add_note", `{"id":"loom/l-0003","text":"intruder"}`},
		{http.MethodPost, "/api/ticket_claim", `{"id":"loom/l-0003","owner":"intruder"}`},
		{http.MethodPost, "/api/ticket_delete", `{"id":"loom/l-0003"}`},
		{http.MethodPost, "/api/verification_reports", string(report)},
		{http.MethodGet, "/api/nothing-here", ""},
	}
	for _, auth := range []string{
		"",
		"Bearer",
		"Bearer not-a-token",
		"Bearer " + tokenHash(ownerToken),
		"Basic " + ownerToken,
		"Bearer " + ownerToken + "x",
	} {
		for _, r := range requests {
			status, body := request(t, r.method, srv.url+r.path, auth, []byte(r.body))
			what := fmt.Sprintf("%s %s with %q", r.method, r.path, auth)
			wantError(t, what, status, body, http.StatusUnauthorized, kindUnauthenticated)
			if bytes.Contains(body, []byte("l-000")) || bytes.Contains(body, []byte("snapshot")) {
				t.Errorf("%s: the refusal carries ticket data: %s", what, body)
			}
		}
	}
	if after := files(); !reflect.DeepEqual(after, before) {
		t.Error("an unauthenticated request changed the store")
	}
	if got := revision(t, srv); got != rev {
		t.Errorf("revision moved from %s to %s", rev, got)
	}

	// Health carries no ticket data and needs no token; the old graph route
	// is gone.
	if status, body := request(t, http.MethodGet, srv.url+"/healthz", "", nil); status != http.StatusOK || string(body) != "ok\n" {
		t.Errorf("/healthz: %d %q", status, body)
	}
	if status, _ := request(t, http.MethodGet, srv.url+"/graph", "", nil); status != http.StatusNotFound {
		t.Errorf("GET /graph: %d, want 404", status)
	}

	// The owner and the configured client, through the same forwarded
	// context: read, subscribe and write.
	for _, c := range []struct {
		name, token string
		owner       bool
	}{{ownerName, ownerToken, true}, {clientName, clientToken, false}} {
		status, body := apiGet(t, srv.url, c.token, "/api/status")
		if status != http.StatusOK {
			t.Fatalf("%s status: %d %s", c.name, status, body)
		}
		if st := object(t, body); st["caller"] != c.name || st["owner"] != c.owner || st["snapshot"] == "" {
			t.Errorf("%s status: %v", c.name, st)
		}
		if status, body := apiGet(t, srv.url, c.token, "/api/graph"); status != http.StatusOK || !bytes.Contains(body, []byte("loom/l-0003")) {
			t.Errorf("%s graph: %d %s", c.name, status, body)
		}
		mustPost(t, srv.url, c.token, "ticket_list", map[string]any{"all_projects": true})
		sub := subscribe(t, srv.url, c.token, "")
		if sub.status != http.StatusOK {
			t.Fatalf("%s subscribe: %d", c.name, sub.status)
		}
		first := sub.next(t)
		mustPost(t, srv.url, c.token, "ticket_add_note", map[string]any{"id": "loom/l-0003", "text": "from " + c.name})
		if ev := sub.next(t); ev.ID == first.ID || ev.ID != revision(t, srv) {
			t.Errorf("%s: event after its write %+v, first %+v", c.name, ev, first)
		}
		sub.cancel()
	}
}

func TestLoadClientsRefusesAnUnsafeOrAmbiguousFile(t *testing.T) {
	h := tokenHash(ownerToken)
	for name, c := range map[string]struct {
		mode os.FileMode
		data string
	}{
		"group readable": {0o640, "clients:\n  - {name: a, owner: true, token_sha256: " + h + "}\n"},
		"no owner":       {0o600, "clients:\n  - {name: a, token_sha256: " + h + "}\n"},
		"two owners":     {0o600, "clients:\n  - {name: a, owner: true, token_sha256: " + h + "}\n  - {name: b, owner: true, token_sha256: " + tokenHash("b") + "}\n"},
		"duplicate name": {0o600, "clients:\n  - {name: a, owner: true, token_sha256: " + h + "}\n  - {name: a, token_sha256: " + tokenHash("b") + "}\n"},
		"shared hash":    {0o600, "clients:\n  - {name: a, owner: true, token_sha256: " + h + "}\n  - {name: b, token_sha256: " + h + "}\n"},
		"short hash":     {0o600, "clients:\n  - {name: a, owner: true, token_sha256: abc}\n"},
		"no name":        {0o600, "clients:\n  - {owner: true, token_sha256: " + h + "}\n"},
	} {
		path := filepath.Join(t.TempDir(), "clients.yaml")
		if err := os.WriteFile(path, []byte(c.data), c.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, c.mode); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadClients(path); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
	if _, err := LoadClients(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("a missing clients file loaded")
	}
}

// A delegate field that is not true or false, a delegate owner, and a client
// whose name a delegate's sub-source could spell each fail the load, naming
// the client; a well-formed one marks its client alone.
func TestLoadClientsDelegate(t *testing.T) {
	load := func(ownerExtra, delegate, other string) (*Clients, error) {
		path := filepath.Join(t.TempDir(), "clients.yaml")
		data := fmt.Sprintf("clients:\n  - name: %s\n    token_sha256: %s\n  - name: steve\n    owner: true\n    token_sha256: %s\n%s  - name: shuttle\n    token_sha256: %s\n%s",
			other, tokenHash("other"), tokenHash("owner"), ownerExtra, tokenHash("shuttle"), delegate)
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		return LoadClients(path)
	}
	for _, v := range []string{"", " ~", " yes", " on", " 1", ` "true"`, " maybe", " [true]", " {a: true}"} {
		if _, err := load("", "    delegate:"+v+"\n", "weft"); err == nil || !strings.Contains(err.Error(), "shuttle's delegate") {
			t.Errorf("delegate:%s: %v, want a refusal naming shuttle", v, err)
		}
	}
	if _, err := load("    delegate: true\n", "", "weft"); err == nil || !strings.Contains(err.Error(), "steve") {
		t.Errorf("a delegate owner: %v, want a refusal naming steve", err)
	}
	if _, err := load("", "    delegate: true\n", "shuttle/observer"); err == nil || !strings.Contains(err.Error(), `"shuttle/observer"`) {
		t.Errorf("a client under the delegate's prefix: %v, want a refusal naming it", err)
	}
	for _, c := range []struct {
		delegate, other string
		want            bool
	}{
		{"    delegate: true\n", "shuttle-observer", true},
		{"    delegate: false\n", "shuttle/observer", false},
		{"", "shuttle/observer", false},
	} {
		clients, err := load("    delegate: false\n", c.delegate, c.other)
		if err != nil {
			t.Errorf("delegate %q beside %s: %v", c.delegate, c.other, err)
			continue
		}
		for _, caller := range clients.byHash {
			if want := c.want && caller.Name == "shuttle"; caller.Delegate != want {
				t.Errorf("delegate %q: %s loaded as delegate=%t, want %t", c.delegate, caller.Name, caller.Delegate, want)
			}
		}
	}
}

func TestServeRefusesTKSource(t *testing.T) {
	root, ms := fixture(t)
	t.Setenv(ticket.SourceEnv, "someone")
	ln, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := Serve(context.Background(), ticket.NewLive(ms), root, testClients(t), ln, nil, "test"); err == nil || !strings.Contains(err.Error(), ticket.SourceEnv) {
		t.Fatalf("Serve with TK_SOURCE set: %v", err)
	}
}

// An unreadable store is an outage on every surface, a tool call included,
// never an operation's refusal.
func TestHostedAPIUnavailableStore(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root lists every directory")
	}
	root, ms := fixture(t)
	srv := start(t, root, ms)
	dir := filepath.Join(root, "tickets")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })

	status, body := apiPost(t, srv.url, ownerToken, "ticket_list", map[string]any{"all_projects": true})
	wantError(t, "ticket_list on an unreadable store", status, body, http.StatusServiceUnavailable, kindUnavailable)
	status, body = apiGet(t, srv.url, ownerToken, "/api/status")
	wantError(t, "status on an unreadable store", status, body, http.StatusServiceUnavailable, kindUnavailable)
	status, body = apiPost(t, srv.url, ownerToken, "verification_reports", map[string]any{
		"id": "loom/l-0004", "acceptance_id": "a1f3", "dir": "/Users/dev/wt", "results": []any{},
	})
	wantError(t, "verification report on an unreadable store", status, body, http.StatusServiceUnavailable, kindUnavailable)

	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mustPost(t, srv.url, ownerToken, "ticket_list", map[string]any{"all_projects": true})
}

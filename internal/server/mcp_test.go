package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ticketmcp "github.com/EnderRealm/ticket/v8/internal/mcp"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// bearerTransport sends token, when there is one, on every request of an MCP
// session, as a configured client does.
type bearerTransport struct {
	token string
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b.token != "" {
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// openMCP opens an MCP session on the service's /mcp as token, for project ns
// when it is not empty. The client names itself "mcp-test-client", which is
// never a configured caller.
func openMCP(url, token, ns string) (*mcp.ClientSession, error) {
	endpoint := url + "/mcp"
	if ns != "" {
		endpoint += "?project=" + ns
	}
	transport := &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: bearerTransport{token}}, MaxRetries: -1}
	return mcp.NewClient(&mcp.Implementation{Name: "mcp-test-client", Version: "1"}, nil).Connect(context.Background(), transport, nil)
}

func mustOpen(t *testing.T, url, token, ns string) *mcp.ClientSession {
	t.Helper()
	s, err := openMCP(url, token, ns)
	if err != nil {
		t.Fatalf("open an MCP session for %q: %v", ns, err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// callMCP is one tool call: the result's text and whether the tool refused.
// It never touches the test, so a goroutine other than the test's may call it.
func callMCP(s *mcp.ClientSession, name string, args map[string]any) (string, bool, error) {
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return "", false, err
	}
	text := ""
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			text = tc.Text
		}
	}
	return text, res.IsError, nil
}

// mustCall is callMCP on the test goroutine, failing the test unless the tool
// answers.
func mustCall(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) map[string]any {
	t.Helper()
	text, isErr, err := callMCP(s, name, args)
	if err != nil || isErr {
		t.Fatalf("%s %v: %v %s", name, args, err, text)
	}
	return object(t, []byte(text))
}

// refusedMCP is a tool call that must be refused; it returns the refusal.
func refusedMCP(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	text, isErr, err := callMCP(s, name, args)
	if err != nil {
		t.Fatalf("%s %v: %v", name, args, err)
	}
	if !isErr {
		t.Fatalf("%s %v answered %s, want a refusal", name, args, text)
	}
	return text
}

// listedIDs is the IDs of a ticket_list result's rows.
func listedIDs(list map[string]any) []string {
	var ids []string
	for _, r := range list["tickets"].([]any) {
		ids = append(ids, r.(map[string]any)["id"].(string))
	}
	return ids
}

// mutationSources is the source of every mutation logged for project ns's
// ticket bare, by operation.
func mutationSources(t *testing.T, root, ns, bare string) map[ticket.MutationOp][]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "state", ns, "mutations.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[ticket.MutationOp][]string{}
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var e ticket.MutationEntry
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		if e.TicketID == bare {
			out[e.Operation] = append(out[e.Operation], e.Source)
		}
	}
	return out
}

// Two concurrent sessions with different projects, one with none and one in
// Root, on one service started from a directory a local tk serve would read
// as warp: each resolves a bare ID and a default in its own project, an
// explicit project and a qualified ID override that, and the session with no
// project inherits neither the service's directory nor another session's.
func TestHostedMCPSessionScope(t *testing.T) {
	root, ms := fixture(t)
	for _, tk := range []*ticket.Ticket{
		mk("warp/dup-0101", ticket.TypeFeature, ticket.StatusReady, ""),
		mk("loom/dup-0101", ticket.TypeBug, ticket.StatusOpen, ""),
	} {
		if err := ms.Create(tk); err != nil {
			t.Fatal(err)
		}
	}
	cwd := filepath.Join(t.TempDir(), "warp")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)
	srv := start(t, root, ms)

	warp := mustOpen(t, srv.url, ownerToken, "warp")
	loom := mustOpen(t, srv.url, clientToken, "loom")
	none := mustOpen(t, srv.url, ownerToken, "")
	rootSession := mustOpen(t, srv.url, clientToken, "_root")

	// The same bare ID, read in both sessions at once, is each session's own.
	type answer struct {
		session, id string
		err         error
	}
	answers := make(chan answer, 40)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name, s := "warp", warp
			if i%2 == 1 {
				name, s = "loom", loom
			}
			text, isErr, err := callMCP(s, "ticket_show", map[string]any{"id": "dup-0101"})
			if err == nil && isErr {
				err = fmt.Errorf("refused: %s", text)
			}
			var shown struct {
				ID string `json:"id"`
			}
			if err == nil {
				err = json.Unmarshal([]byte(text), &shown)
			}
			answers <- answer{name, shown.ID, err}
		}()
	}
	wg.Wait()
	close(answers)
	for a := range answers {
		if a.err != nil || a.id != a.session+"/dup-0101" {
			t.Fatalf("%s session read dup-0101 as %q (%v), want %s/dup-0101", a.session, a.id, a.err, a.session)
		}
	}

	// A qualified ID is read where it names, in any session; Root is
	// reachable qualified, and bare from a Root session.
	if got := mustCall(t, warp, "ticket_show", map[string]any{"id": "loom/dup-0101"})["id"]; got != "loom/dup-0101" {
		t.Errorf("warp session read loom/dup-0101 as %v", got)
	}
	if got := mustCall(t, loom, "ticket_show", map[string]any{"id": "_root/idea-0001"})["id"]; got != "_root/idea-0001" {
		t.Errorf("loom session read _root/idea-0001 as %v", got)
	}
	if got := mustCall(t, rootSession, "ticket_show", map[string]any{"id": "idea-0001"})["id"]; got != "_root/idea-0001" {
		t.Errorf("Root session read idea-0001 as %v", got)
	}
	refusedMCP(t, rootSession, "ticket_show", map[string]any{"id": "dup-0101"})

	// The session with no project resolves a bare ID across every project:
	// one two projects hold is refused rather than read as warp's.
	if refusal := refusedMCP(t, none, "ticket_show", map[string]any{"id": "dup-0101"}); !strings.Contains(refusal, "dup-0101") {
		t.Errorf("ambiguous bare ID refused with %q", refusal)
	}
	if got := mustCall(t, none, "ticket_show", map[string]any{"id": "w-0006"})["id"]; got != "warp/w-0006" {
		t.Errorf("no-project session read w-0006 as %v", got)
	}

	// Listings default to the session's project; an explicit project and
	// all_projects override it.
	inNamespace := func(ids []string, ns string) bool {
		for _, id := range ids {
			if p, _ := ticket.ParseNamespacedID(id); p != ns {
				return false
			}
		}
		return len(ids) > 0
	}
	if ids := listedIDs(mustCall(t, warp, "ticket_list", map[string]any{"limit": 0})); !inNamespace(ids, "warp") {
		t.Errorf("warp session's default listing: %v", ids)
	}
	if ids := listedIDs(mustCall(t, loom, "ticket_list", map[string]any{"limit": 0})); !inNamespace(ids, "loom") {
		t.Errorf("loom session's default listing: %v", ids)
	}
	if ids := listedIDs(mustCall(t, warp, "ticket_list", map[string]any{"limit": 0, "project": "loom"})); !inNamespace(ids, "loom") {
		t.Errorf("warp session's listing of project loom: %v", ids)
	}
	all := listedIDs(mustCall(t, warp, "ticket_list", map[string]any{"limit": 0, "all_projects": true}))
	unscoped := listedIDs(mustCall(t, none, "ticket_list", map[string]any{"limit": 0}))
	if !reflect.DeepEqual(all, unscoped) || !slices.Contains(unscoped, "warp/dup-0101") || !slices.Contains(unscoped, "loom/dup-0101") || !slices.Contains(unscoped, "_root/idea-0001") {
		t.Errorf("no-project session lists %v, want every namespace as all_projects does: %v", unscoped, all)
	}

	// A create lands in the session's project, or in the project it names;
	// the session with no project names one or is refused, and is never
	// placed in the service's directory's project.
	if id := mustCall(t, warp, "ticket_create", map[string]any{"title": "Warp's own", "acceptance": "- done"})["id"].(string); !strings.HasPrefix(id, "warp/") {
		t.Errorf("warp session created %s", id)
	}
	if id := mustCall(t, warp, "ticket_create", map[string]any{"title": "Into loom", "acceptance": "- done", "project": "loom"})["id"].(string); !strings.HasPrefix(id, "loom/") {
		t.Errorf("warp session's create into project loom made %s", id)
	}
	refusedMCP(t, none, "ticket_create", map[string]any{"title": "Nowhere", "acceptance": "- done"})
	idea := mustCall(t, none, "ticket_create", map[string]any{"title": "An idea", "acceptance": "- done", "project": "_root"})["id"].(string)
	if !strings.HasPrefix(idea, "_root/") {
		t.Errorf("create into Root made %s", idea)
	}

	// Writes by bare ID land in the session's project: the loom session's
	// edit leaves warp's dup-0101 alone, and a bare dep_id is warp's in the
	// warp session. Each is attributed to the caller, not the client's name.
	mustCall(t, loom, "ticket_edit", map[string]any{"id": "dup-0101", "title": "Loom's, edited"})
	if got := mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": "warp/dup-0101"})["title"]; got != "Ticket warp/dup-0101" {
		t.Errorf("warp/dup-0101 title %v after the loom session's edit", got)
	}
	if got := mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": "loom/dup-0101"})["title"]; got != "Loom's, edited" {
		t.Errorf("loom/dup-0101 title %v, want the loom session's edit", got)
	}
	deps := mustCall(t, warp, "ticket_dep", map[string]any{"id": "dup-0101", "dep_id": "w-0006", "action": "add"})["deps"]
	if !reflect.DeepEqual(deps, []any{"warp/w-0006"}) {
		t.Errorf("warp session's bare dep: deps %v", deps)
	}
	if got := mutationSources(t, root, "loom", "dup-0101")[ticket.MutationEdit]; !reflect.DeepEqual(got, []string{clientName}) {
		t.Errorf("loom session's edit attributed to %v, want %s", got, clientName)
	}

	// A session's project is one the store holds, named bare, or Root.
	for _, ns := range []string{"nowhere", "..%2Fwarp", "warp%2Fx"} {
		if s, err := openMCP(srv.url, ownerToken, ns); err == nil {
			s.Close()
			t.Errorf("a session for project %q opened", ns)
		}
	}
	status, body := request(t, http.MethodPost, srv.url+"/mcp?project=nowhere", "Bearer "+ownerToken, []byte(initializeBody))
	wantError(t, "a session for an unknown project", status, body, http.StatusBadRequest, kindBadRequest)
}

// initializeBody is an MCP initialize request, as a client opening a session
// sends it.
const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"peer","version":"1"}}}`

// Two callers' sessions share one graph with /api: an MCP create and edit
// read the same over REST, revisions match, a stale precondition and a lost
// claim race are the same conflicts on both paths, and a partial read is
// reported on both. A session that disconnects leaves the other live, and
// the service still stops promptly with a session's stream open.
func TestHostedMCPSharedGraph(t *testing.T) {
	root, ms := fixture(t)
	srv := start(t, root, ms)
	owner := mustOpen(t, srv.url, ownerToken, "warp")
	client := mustOpen(t, srv.url, clientToken, "warp")
	sub := subscribe(t, srv.url, ownerToken, "")
	sub.next(t)

	created := mustCall(t, owner, "ticket_create", map[string]any{"title": "Shared over MCP", "description": "why", "acceptance": "- it works"})
	id := created["id"].(string)
	_, bare := ticket.ParseNamespacedID(id)
	if ev := sub.next(t); ev.ID != revision(t, srv) {
		t.Errorf("event %+v after the MCP create, revision %s", ev, revision(t, srv))
	}
	mustCall(t, client, "ticket_edit", map[string]any{"id": bare, "design": "the client's design"})

	// The ticket reads the same through MCP and through REST.
	mcpText, _, err := callMCP(owner, "ticket_show", map[string]any{"id": bare})
	if err != nil {
		t.Fatal(err)
	}
	status, restBody := apiPost(t, srv.url, clientToken, "ticket_show", map[string]any{"id": id})
	if status != http.StatusOK || !jsonEqual(t, []byte(mcpText), restBody) {
		t.Fatalf("ticket_show over MCP and REST differ:\nmcp %s\nrest %d %s", mcpText, status, restBody)
	}
	shown := object(t, restBody)
	if shown["design"] != "the client's design" || shown["title"] != "Shared over MCP" {
		t.Fatalf("after both sessions wrote: %v", shown)
	}

	// One revision on every path, and the broken file makes each read
	// partial and is named.
	list := mustCall(t, client, "ticket_list", map[string]any{"all_projects": true, "limit": 0})
	g := getGraph(t, srv.url)
	_, statusBody := apiGet(t, srv.url, ownerToken, "/api/status")
	if list["snapshot"] != g.Snapshot || object(t, statusBody)["snapshot"] != g.Snapshot || g.Snapshot != revision(t, srv) {
		t.Errorf("revisions differ: mcp %v, graph %s, status %v", list["snapshot"], g.Snapshot, object(t, statusBody)["snapshot"])
	}
	if list["complete"] != false || !strings.Contains(fmt.Sprint(list["skipped_files"]), "broken-9999.md") {
		t.Errorf("MCP listing: complete %v skipped_files %v, want the partial read named", list["complete"], list["skipped_files"])
	}
	if g.Complete || !strings.Contains(strings.Join(g.Diagnostics, "\n"), "broken-9999.md") {
		t.Errorf("graph: complete %v diagnostics %v, want the partial read named", g.Complete, g.Diagnostics)
	}

	// Two edits decided on one read: the first lands, the second is a
	// precondition conflict over MCP and over REST, and the first stands.
	pre := shown["precondition"].(string)
	mustCall(t, owner, "ticket_edit", map[string]any{"id": bare, "precondition": pre, "design": "the owner's design"})
	if refusal := refusedMCP(t, client, "ticket_edit", map[string]any{"id": bare, "precondition": pre, "design": "stale"}); !strings.HasPrefix(refusal, ticketmcp.PreconditionConflictPrefix) {
		t.Errorf("stale MCP edit refused with %q", refusal)
	}
	status, body := apiPost(t, srv.url, clientToken, "ticket_edit", map[string]any{"id": id, "precondition": pre, "design": "stale"})
	wantError(t, "stale REST edit", status, body, http.StatusConflict, kindPreconditionConflict)
	if got := mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": id})["design"]; got != "the owner's design" {
		t.Fatalf("design %v after the stale edits, want the owner's", got)
	}

	// Both sessions race for the claim: one holds it, the other is refused
	// with the claim conflict /api answers 409 for.
	type answer struct {
		text  string
		isErr bool
		err   error
	}
	results := map[string]answer{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, c := range []struct {
		owner string
		s     *mcp.ClientSession
	}{{"owner-session", owner}, {"client-session", client}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			text, isErr, err := callMCP(c.s, "ticket_claim", map[string]any{"id": bare, "owner": c.owner})
			mu.Lock()
			results[c.owner] = answer{text, isErr, err}
			mu.Unlock()
		}()
	}
	wg.Wait()
	winner := ""
	for who, a := range results {
		if a.err != nil {
			t.Fatalf("%s claim: %v", who, a.err)
		}
		if a.isErr {
			if code, kind := classify(a.text); code != http.StatusConflict || kind != kindClaimConflict {
				t.Errorf("losing claim refused with %q", a.text)
			}
			continue
		}
		if winner != "" {
			t.Fatalf("both claims succeeded: %v", results)
		}
		winner = who
	}
	if winner == "" {
		t.Fatalf("no claim succeeded: %v", results)
	}
	if claim, _ := mustPost(t, srv.url, ownerToken, "ticket_show", map[string]any{"id": id})["claim"].(map[string]any); claim["owner"] != winner {
		t.Errorf("claim over REST is %v, want %s's", claim, winner)
	}
	status, body = apiPost(t, srv.url, ownerToken, "ticket_claim", map[string]any{"id": id, "owner": "rest-session"})
	wantError(t, "REST claim of a held ticket", status, body, http.StatusConflict, kindClaimConflict)

	// The writes are each caller's.
	sources := mutationSources(t, root, "warp", bare)
	if got := sources[ticket.MutationCreate]; !reflect.DeepEqual(got, []string{ownerName}) {
		t.Errorf("create attributed to %v, want %s", got, ownerName)
	}
	// The claim is an edit too, by the session that won it.
	if got := sources[ticket.MutationEdit]; len(got) != 3 || got[0] != clientName || got[1] != ownerName {
		t.Errorf("edits attributed to %v, want %s then %s, then the claim's", got, clientName, ownerName)
	}

	// The owner disconnects: its session is gone, and the client's goes on
	// reading and writing.
	ownerID := owner.ID()
	owner.Close()
	if _, _, err := callMCP(owner, "ticket_list", nil); err == nil {
		t.Error("a call on the closed session answered")
	}
	status, body = mcpRequest(t, srv.url, ownerToken, ownerID, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if status != http.StatusNotFound {
		t.Errorf("the closed session's ID answered %d %s, want 404", status, body)
	}
	mustCall(t, client, "ticket_add_note", map[string]any{"id": bare, "text": "after the owner left"})
	if got := mustCall(t, client, "ticket_show", map[string]any{"id": bare})["notes"]; !strings.Contains(fmt.Sprint(got), "after the owner left") {
		t.Errorf("notes %v after the owner's disconnect", got)
	}

	// The service stops with the client's session open.
	srv.stop()
}

// streamWatch is a bearerTransport that closes ended when the body of a GET,
// the session's standing stream, ends.
type streamWatch struct {
	bearerTransport
	opened, ended chan struct{}
}

func (s streamWatch) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := s.bearerTransport.RoundTrip(r)
	if err == nil && r.Method == http.MethodGet && resp.StatusCode == http.StatusOK {
		close(s.opened)
		resp.Body = &watchedBody{ReadCloser: resp.Body, end: sync.OnceFunc(func() { close(s.ended) })}
	}
	return resp, err
}

type watchedBody struct {
	io.ReadCloser
	end func()
}

func (b *watchedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.end()
	}
	return n, err
}

// waitCallOnStoreLock waits until an /mcp tool call of this process is waiting
// for the store lock.
func waitCallOnStoreLock() error {
	buf := make([]byte, 1<<20)
	deadline := time.Now().Add(5 * time.Second)
	for {
		n := runtime.Stack(buf, true)
		for _, g := range strings.Split(string(buf[:n]), "\n\n") {
			if strings.Contains(g, ".acquireStoreLock(") && strings.Contains(g, ".scopeCalls.") {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return errors.New("no tool call waited on the store lock within 5s")
		}
		time.Sleep(time.Millisecond)
	}
}

// A graceful stop ends a session's standing stream at once and lets its tool
// call in flight finish: the caller reads the result of the write that landed,
// and the stop does not run to shutdownTimeout.
func TestHostedMCPStopFinishesCalls(t *testing.T) {
	root, ms := fixture(t)
	srv := start(t, root, ms)
	watch := streamWatch{bearerTransport{ownerToken}, make(chan struct{}), make(chan struct{})}
	// The default retries, not openMCP's none: a client that gives up on the
	// stream when it ends fails the calls it has pending.
	session, err := mcp.NewClient(&mcp.Implementation{Name: "mcp-test-client", Version: "1"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: srv.url + "/mcp?project=warp", HTTPClient: &http.Client{Transport: watch}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	select {
	case <-watch.opened:
	default:
		t.Fatal("the session holds no standing stream")
	}

	type answer struct {
		text  string
		isErr bool
		err   error
	}
	answered := make(chan answer, 1)
	stopped := make(chan struct{})
	// The call waits on the store lock until the stop has ended the stream.
	err = ticket.WithStoreLock(root, true, func() error {
		go func() {
			text, isErr, err := callMCP(session, "ticket_add_note", map[string]any{"id": "w-0006", "text": "written during the stop"})
			answered <- answer{text, isErr, err}
		}()
		if err := waitCallOnStoreLock(); err != nil {
			return err
		}
		go func() {
			defer close(stopped)
			srv.stop()
		}()
		select {
		case <-watch.ended:
			return nil
		case <-time.After(5 * time.Second):
			return errors.New("the stop did not end the standing stream within 5s")
		}
	})
	if err != nil {
		t.Fatal(err)
	}

	// stop fails the test unless Serve returns nil within half of
	// shutdownTimeout.
	<-stopped
	select {
	case a := <-answered:
		if a.err != nil || a.isErr || !strings.Contains(a.text, "written during the stop") {
			t.Errorf("the call in flight at the stop answered %q, refused %t, error %v; want the ticket with its note", a.text, a.isErr, a.err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the call in flight at the stop never answered")
	}
	got, err := ticket.NewMultiStore(filepath.Join(root, "tickets")).Get("warp/w-0006")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Notes) != 1 || got.Notes[0].Text != "written during the stop" {
		t.Errorf("notes %+v after the stop, want the call's", got.Notes)
	}
}

// A session that has sent nothing for the timeout is closed, its standing
// stream with it, and its ID answers 404. One whose calls come more often than
// the timeout stays open for longer than it, as does one waiting on a single
// call that takes longer.
func TestHostedMCPIdleSessionExpires(t *testing.T) {
	// The active session's calls come at a thirtieth of the timeout, so a
	// slow machine does not let it go idle.
	const timeout = 3 * time.Second
	root, ms := fixture(t)
	srv := start(t, root, ms, func(a *api) error {
		a.mcpIdleTimeout = timeout
		return nil
	})
	active, waiting := mustOpen(t, srv.url, ownerToken, "warp"), mustOpen(t, srv.url, ownerToken, "warp")
	watch := streamWatch{bearerTransport{ownerToken}, make(chan struct{}), make(chan struct{})}
	idle, err := mcp.NewClient(&mcp.Implementation{Name: "mcp-test-client", Version: "1"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: srv.url + "/mcp", HTTPClient: &http.Client{Transport: watch}, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { idle.Close() })
	id := idle.ID()
	select {
	case <-watch.opened:
	default:
		t.Fatal("the idle session holds no standing stream")
	}

	answered := make(chan error, 1)
	err = ticket.WithStoreLock(root, true, func() error {
		go func() {
			text, isErr, err := callMCP(waiting, "ticket_add_note", map[string]any{"id": "w-0006", "text": "written after the timeout"})
			if err == nil && isErr {
				err = errors.New(text)
			}
			answered <- err
		}()
		if err := waitCallOnStoreLock(); err != nil {
			return err
		}
		for begun := time.Now(); time.Since(begun) < timeout*3/2; time.Sleep(timeout / 30) {
			if err := active.Ping(context.Background(), nil); err != nil {
				return fmt.Errorf("the active session after %s: %w", time.Since(begun), err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-answered; err != nil {
		t.Errorf("a call in flight for longer than the timeout: %v", err)
	}
	for name, s := range map[string]*mcp.ClientSession{"active": active, "waiting": waiting} {
		if _, _, err := callMCP(s, "ticket_show", map[string]any{"id": "w-0006"}); err != nil {
			t.Errorf("the %s session was closed: %v", name, err)
		}
	}

	// A GET does not count as activity, so asking with one leaves the session
	// idle; it is refused while the session's own stream is open.
	for deadline := time.Now().Add(3 * timeout); ; time.Sleep(timeout / 30) {
		if status, _ := mcpSend(t, http.MethodGet, srv.url, "Bearer "+ownerToken, id, ""); status == http.StatusNotFound {
			break
		}
		if time.Now().After(deadline) {
			status, body := mcpRequest(t, srv.url, ownerToken, id, `{"jsonrpc":"2.0","id":2,"method":"ping"}`)
			t.Fatalf("a session idle for over %s answers %d %s, want 404 after %s", 3*timeout, status, body, timeout)
		}
	}
	if status, body := mcpRequest(t, srv.url, ownerToken, id, `{"jsonrpc":"2.0","id":2,"method":"ping"}`); status != http.StatusNotFound {
		t.Errorf("a call on the expired session: %d %s, want 404", status, body)
	}
	select {
	case <-watch.ended:
	case <-time.After(5 * time.Second):
		t.Error("the expired session's standing stream is still open")
	}
}

// mcpRequest posts one JSON-RPC message to /mcp as token on the session
// sessionID.
func mcpRequest(t *testing.T, url, token, sessionID, body string) (int, []byte) {
	t.Helper()
	return mcpSend(t, http.MethodPost, url, "Bearer "+token, sessionID, body)
}

// mcpSend sends one request to /mcp as Caddy would forward it, with auth as
// the Authorization header when it is not empty, on the session sessionID
// when it is not empty, as a peer replaying a session ID would.
func mcpSend(t *testing.T, method, url, auth, sessionID, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range forwarded {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
	if sessionID != "" {
		req.Header.Set(mcpSessionHeader, sessionID)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatalf("%s /mcp: %v", method, err)
	}
	defer resp.Body.Close()
	var out bytes.Buffer
	out.ReadFrom(resp.Body)
	return resp.StatusCode, out.Bytes()
}

// A delegate's sub-source is recorded as <caller>/<source> in the mutation
// log, an action receipt and a mark's by, over /api and over /mcp sessions
// with a project and without one, whoever it names; without a source the write
// is the delegate's own.
func TestDelegateSource(t *testing.T) {
	root, ms := fixture(t)
	srv := start(t, root, ms)
	scoped := mustOpen(t, srv.url, delegateToken, "loom")
	unscoped := mustOpen(t, srv.url, delegateToken, "")

	for _, s := range []struct {
		name string
		call func(tool string, args map[string]any) map[string]any
		bare bool
	}{
		{"api", func(tool string, args map[string]any) map[string]any {
			return mustPost(t, srv.url, delegateToken, tool, args)
		}, false},
		{"mcp with a project", func(tool string, args map[string]any) map[string]any {
			return mustCall(t, scoped, tool, args)
		}, true},
		{"mcp without a project", func(tool string, args map[string]any) map[string]any {
			return mustCall(t, unscoped, tool, args)
		}, false},
	} {
		const observer = "observer:loom/flaky"
		id := s.call("ticket_create", map[string]any{"title": "Step for " + s.name, "project": "loom", "workflow_kind": "generic", "source": observer})["id"].(string)
		_, bare := ticket.ParseNamespacedID(id)
		if s.bare {
			id = bare
		}
		s.call("ticket_add_note", map[string]any{"id": id, "text": "padded", "source": "  groomer:7 "})
		s.call("ticket_add_note", map[string]any{"id": id, "text": "as the owner", "source": ownerName})
		s.call("ticket_add_note", map[string]any{"id": id, "text": "as another client", "source": clientName})
		s.call("ticket_add_note", map[string]any{"id": id, "text": "as itself"})
		marked := s.call("ticket_apply_action", map[string]any{"id": id, "action_id": "mark-1", "note": "done by hand", "transition": "mark", "mark": "done", "source": observer})

		want := delegateName + "/" + observer
		if got := marked["receipt"].(map[string]any)["source"]; got != want {
			t.Errorf("%s: receipt source %v, want %s", s.name, got, want)
		}
		last, _ := s.call("ticket_show", map[string]any{"id": id})["last_mark"].(map[string]any)
		if last["by"] != want {
			t.Errorf("%s: last_mark by %v, want %s", s.name, last["by"], want)
		}
		sources := mutationSources(t, root, "loom", bare)
		if got := sources[ticket.MutationCreate]; !reflect.DeepEqual(got, []string{want}) {
			t.Errorf("%s: create attributed to %v, want %s", s.name, got, want)
		}
		if got, want := sources[ticket.MutationAddNote], []string{delegateName + "/groomer:7", delegateName + "/" + ownerName, delegateName + "/" + clientName, delegateName}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: notes attributed to %v, want %v", s.name, got, want)
		}
		for op, got := range sources {
			if slices.Contains(got, ownerName) || slices.Contains(got, clientName) {
				t.Errorf("%s: %s attributed to %v, one of them another caller", s.name, op, got)
			}
		}
	}
}

// A source from a caller that is not a delegate, and a delegate's blank or
// non-string one, are refused alike over /api, /mcp and the verification
// report, and write nothing; a delegate's report is recorded under its
// sub-source.
func TestSourceRefusals(t *testing.T) {
	root, ms := fixture(t)
	srv := start(t, root, ms)
	created := mustPost(t, srv.url, ownerToken, "ticket_create", map[string]any{"title": "Reported", "project": "loom", "acceptance": "- the docs read well"})
	id := created["id"].(string)
	_, bare := ticket.ParseNamespacedID(id)
	report := map[string]any{
		"id": id, "dir": "/Users/dev/worktrees/reported",
		"acceptance_id": mustPost(t, srv.url, ownerToken, "ticket_criteria", map[string]any{"id": id})["acceptance_id"],
		"results":       []map[string]any{{"criterion": "the docs read well", "status": "unverified"}},
	}
	rev := revision(t, srv)

	for _, c := range []struct {
		token   string
		sources []any
	}{
		{ownerToken, []any{"observer", ownerName, "", nil}},
		{clientToken, []any{"observer", clientName, ownerName, delegateName + "/observer", "", nil}},
		{delegateToken, []any{"", " \t", nil, 7, true, []string{"observer"}, map[string]any{"name": "observer"}}},
	} {
		scoped, unscoped := mustOpen(t, srv.url, c.token, "loom"), mustOpen(t, srv.url, c.token, "")
		for _, source := range c.sources {
			what := fmt.Sprintf("source %#v with %s", source, c.token)
			args := map[string]any{"id": id, "text": "forged", "source": source}
			status, body := apiPost(t, srv.url, c.token, "ticket_add_note", args)
			e := wantError(t, what, status, body, http.StatusBadRequest, kindBadRequest)
			for _, s := range []*mcp.ClientSession{scoped, unscoped} {
				if refusal := refusedMCP(t, s, "ticket_add_note", args); refusal != e["error"] {
					t.Errorf("%s: /mcp refused with %q, /api with %q", what, refusal, e["error"])
				}
			}
			report["source"] = source
			status, body = apiPost(t, srv.url, c.token, "verification_reports", report)
			if got := wantError(t, what+" on a report", status, body, http.StatusBadRequest, kindBadRequest); got["error"] != e["error"] {
				t.Errorf("%s: a report refused with %q, a call with %q", what, got["error"], e["error"])
			}
		}
	}
	if got := revision(t, srv); got != rev {
		t.Errorf("a refused source moved the revision from %s to %s", rev, got)
	}

	report["source"] = "verifier:3"
	mustPost(t, srv.url, delegateToken, "verification_reports", report)
	delete(report, "source")
	mustPost(t, srv.url, delegateToken, "verification_reports", report)
	var got []string
	for op, sources := range mutationSources(t, root, "loom", bare) {
		if op != ticket.MutationCreate {
			got = append(got, sources...)
		}
	}
	if want := []string{delegateName + "/verifier:3", delegateName}; !reflect.DeepEqual(got, want) {
		t.Errorf("reports attributed to %v, want %v", got, want)
	}
}

// Only the owner and configured clients open a working session. A peer with
// network access and no valid token opens nothing and cannot ride an open
// session's ID; another configured caller cannot either. What /api refuses
// a caller, /mcp refuses too.
func TestHostedMCPCallerAccess(t *testing.T) {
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

	// The owner and the configured client each open a session, read and
	// write, attributed to themselves.
	sessions := map[string]*mcp.ClientSession{}
	for _, c := range []struct{ name, token string }{{ownerName, ownerToken}, {clientName, clientToken}} {
		s := mustOpen(t, srv.url, c.token, "loom")
		sessions[c.name] = s
		if ids := listedIDs(mustCall(t, s, "ticket_list", nil)); !slices.Contains(ids, "loom/l-0003") {
			t.Errorf("%s's listing: %v", c.name, ids)
		}
		mustCall(t, s, "ticket_add_note", map[string]any{"id": "l-0003", "text": "from " + c.name})
	}
	if got := mutationSources(t, root, "loom", "l-0003")[ticket.MutationAddNote]; !reflect.DeepEqual(got, []string{ownerName, clientName}) {
		t.Errorf("notes attributed to %v, want %s then %s", got, ownerName, clientName)
	}
	open := sessions[ownerName]
	before, rev := files(), revision(t, srv)

	calls := []string{
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"ticket_list","arguments":{"all_projects":true}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"ticket_show","arguments":{"id":"loom/l-0003"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"ticket_create","arguments":{"title":"intruder","project":"warp"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"ticket_add_note","arguments":{"id":"loom/l-0003","text":"intruder"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"ticket_claim","arguments":{"id":"loom/l-0003","owner":"intruder"}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"ticket_delete","arguments":{"id":"loom/l-0003"}}}`,
	}
	// A peer without a valid token: no session opens, and an open session's
	// ID admits nothing, a GET stream and a DELETE included.
	for _, auth := range []string{"", "Bearer", "Bearer not-a-token", "Bearer " + tokenHash(ownerToken), "Basic " + ownerToken, "Bearer " + ownerToken + "x"} {
		status, body := mcpSend(t, http.MethodPost, srv.url, auth, "", initializeBody)
		wantError(t, fmt.Sprintf("initialize with %q", auth), status, body, http.StatusUnauthorized, kindUnauthenticated)
		for _, call := range calls {
			status, body := mcpSend(t, http.MethodPost, srv.url, auth, open.ID(), call)
			wantError(t, fmt.Sprintf("%s with %q on an open session", call, auth), status, body, http.StatusUnauthorized, kindUnauthenticated)
			if bytes.Contains(body, []byte("l-000")) {
				t.Errorf("the refusal carries ticket data: %s", body)
			}
		}
		for _, method := range []string{http.MethodGet, http.MethodDelete} {
			status, body := mcpSend(t, method, srv.url, auth, open.ID(), "")
			wantError(t, fmt.Sprintf("%s with %q on an open session", method, auth), status, body, http.StatusUnauthorized, kindUnauthenticated)
		}
	}
	for _, token := range []string{"", "not-a-token"} {
		if s, err := openMCP(srv.url, token, ""); err == nil {
			s.Close()
			t.Errorf("an MCP session opened with token %q", token)
		}
	}

	// The configured client presenting the owner's session ID is refused:
	// the session answers the caller that opened it alone.
	for _, call := range calls {
		if status, body := mcpSend(t, http.MethodPost, srv.url, "Bearer "+clientToken, open.ID(), call); status != http.StatusForbidden {
			t.Errorf("%s by %s on %s's session: %d %s, want 403", call, clientName, ownerName, status, body)
		}
	}
	if status, body := mcpSend(t, http.MethodDelete, srv.url, "Bearer "+clientToken, open.ID(), ""); status != http.StatusForbidden {
		t.Errorf("DELETE by %s of %s's session: %d %s, want 403", clientName, ownerName, status, body)
	}
	if after := files(); !reflect.DeepEqual(after, before) {
		t.Error("a refused request changed the store")
	}
	if got := revision(t, srv); got != rev {
		t.Errorf("revision moved from %s to %s", rev, got)
	}
	mustCall(t, open, "ticket_show", map[string]any{"id": "l-0003"})

	// What /api refuses a caller, /mcp refuses too, with the same reason.
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"ticket_add_note", map[string]any{"id": "loom/l-0003", "text": "forged", "source": clientName}},
		{"ticket_create", map[string]any{"title": "Elsewhere", "acceptance": "- done", "repo": "/tmp"}},
	} {
		status, body := apiPost(t, srv.url, ownerToken, c.tool, c.args)
		e := wantError(t, c.tool+" over /api", status, body, http.StatusBadRequest, kindBadRequest)
		if refusal := refusedMCP(t, open, c.tool, c.args); refusal != e["error"] {
			t.Errorf("%s over /mcp refused with %q, /api with %q", c.tool, refusal, e["error"])
		}
	}
	var listed []string
	for tool, err := range open.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		listed = append(listed, tool.Name)
	}
	for tool := range notServed {
		status, body := apiPost(t, srv.url, ownerToken, tool, map[string]any{"id": "loom/l-0003"})
		wantError(t, tool+" over /api", status, body, http.StatusNotFound, kindNotServed)
		if slices.Contains(listed, tool) {
			t.Errorf("/mcp offers %s", tool)
		}
		if text, isErr, err := callMCP(open, tool, map[string]any{"id": "l-0003"}); err == nil && !isErr {
			t.Errorf("%s over /mcp answered %s", tool, text)
		}
	}
	if !slices.Contains(listed, "ticket_criteria") || !slices.Contains(listed, "ticket_show") {
		t.Errorf("/mcp offers %v", listed)
	}
	if after := files(); !reflect.DeepEqual(after, before) {
		t.Error("a refused call changed the store")
	}
}

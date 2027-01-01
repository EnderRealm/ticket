package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	ticketmcp "github.com/EnderRealm/ticket/v8/internal/mcp"
	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestMain points the user cache directory, where the store and ticket lock
// files live, at a temp tree: os.UserCacheDir reads HOME on darwin and prefers
// XDG_CACHE_HOME elsewhere.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "tk-server-test")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", dir)
	os.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	eventPoll = 50 * time.Millisecond
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// fixture is an existing central store with Root and cross-project parents
// activated: a Root epic with children in two projects, qualified and bare
// deps, a project epic whose status derives from its child, and a file no
// parse can structure, so the read is partial.
func fixture(t *testing.T) (root string, ms *ticket.MultiStore) {
	t.Helper()
	root = t.TempDir()
	t.Setenv(project.StoreRootEnv, root)
	catalog := "required_features: [root-namespace, cross-project-parents]\n" +
		"namespaces:\n  _root: {kind: root}\n  warp: {kind: project}\n  loom: {kind: project}\n"
	if err := os.WriteFile(ticket.CatalogPath(root), []byte(catalog), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, ns := range []string{project.RootNamespace, "warp", "loom"} {
		if err := os.MkdirAll(filepath.Join(root, "tickets", ns), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ms = ticket.NewMultiStore(filepath.Join(root, "tickets"))
	for _, tk := range []*ticket.Ticket{
		mk("_root/idea-0001", ticket.TypeEpic, ticket.StatusBacklog, ""),
		mk("warp/w-0002", ticket.TypeFeature, ticket.StatusDone, "_root/idea-0001"),
		mk("loom/l-0003", ticket.TypeFeature, ticket.StatusReady, "_root/idea-0001", "warp/w-0002"),
		mk("loom/l-0004", ticket.TypeBug, ticket.StatusReady, "", "l-0003"),
		mk("warp/e-0005", ticket.TypeEpic, ticket.StatusBacklog, ""),
		mk("warp/w-0006", ticket.TypeFeature, ticket.StatusOpen, "warp/e-0005"),
	} {
		if err := ms.Create(tk); err != nil {
			t.Fatalf("Create %s: %v", tk.ID, err)
		}
	}
	broken := []byte("---\nid: x\n  status: open\n---\n# Broken\n")
	if err := os.WriteFile(filepath.Join(root, "tickets", "loom", "broken-9999.md"), broken, 0o644); err != nil {
		t.Fatal(err)
	}
	return root, ms
}

func mk(id string, typ ticket.TicketType, status ticket.Status, parent string, deps ...string) *ticket.Ticket {
	return &ticket.Ticket{
		ID:       id,
		Title:    "Ticket " + id,
		Type:     typ,
		Status:   status,
		Priority: 2,
		Parent:   parent,
		Deps:     deps,
		Created:  time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Body:     "\n",
	}
}

// The callers every test start admits: the owner, one configured client, and
// one delegate.
const (
	ownerName     = "steve"
	ownerToken    = "owner-token-5d1c0b7e"
	clientName    = "weft"
	clientToken   = "client-token-a83f22d4"
	delegateName  = "shuttle"
	delegateToken = "delegate-token-7be0915c"
)

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// testClients writes the clients file `tk server --clients` reads, mode 0600,
// and loads it.
func testClients(t *testing.T) *Clients {
	t.Helper()
	path := filepath.Join(t.TempDir(), "clients.yaml")
	data := fmt.Sprintf("clients:\n  - name: %s\n    owner: true\n    token_sha256: %s\n  - name: %s\n    token_sha256: %s\n  - name: %s\n    delegate: true\n    token_sha256: %s\n",
		ownerName, tokenHash(ownerToken), clientName, tokenHash(clientToken), delegateName, tokenHash(delegateToken))
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	clients, err := LoadClients(path)
	if err != nil {
		t.Fatal(err)
	}
	return clients
}

// running is one start of the service.
type running struct {
	url  string
	live *ticket.Live
	stop func()
}

// start runs the service the way `tk server` does, on an ephemeral loopback
// port, and stops it at cleanup if the test has not.
func start(t *testing.T, root string, ms *ticket.MultiStore, options ...Option) *running {
	t.Helper()
	ln, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	clients := testClients(t)
	live := ticket.NewLive(ms)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, live, root, clients, ln, nil, "test", options...) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			// A connection the client dialed and never sent a request on
			// holds a graceful shutdown for five seconds; the client drops
			// its idle ones first, as an exiting client would.
			http.DefaultClient.CloseIdleConnections()
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("Serve: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Error("Serve did not return after cancel")
			}
		})
	}
	t.Cleanup(stop)
	// Serve accepts nothing until the graph is built, so a health answer
	// means the start finished.
	resp, err := http.Get("http://" + ln.Addr().String() + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz: %d", resp.StatusCode)
	}
	if got := resp.Header.Get(versionHeader); got != "test" {
		t.Errorf("GET /healthz: %s = %q, want the version served", versionHeader, got)
	}
	return &running{url: "http://" + ln.Addr().String(), live: live, stop: stop}
}

// graphRow is the part of a /graph row the comparisons read.
type graphRow struct {
	ID     string              `json:"id"`
	Status string              `json:"status"`
	Type   string              `json:"type"`
	Parent string              `json:"parent"`
	Deps   []string            `json:"deps"`
	Links  []string            `json:"links"`
	Claim  *ticket.ClaimReport `json:"claim"`
}

type graphResponse struct {
	Snapshot    string            `json:"snapshot"`
	Complete    bool              `json:"complete"`
	Namespaces  []string          `json:"namespaces"`
	Diagnostics []string          `json:"diagnostics"`
	Tickets     []json.RawMessage `json:"tickets"`
}

func (g graphResponse) rows(t *testing.T) map[string]graphRow {
	t.Helper()
	rows := map[string]graphRow{}
	for _, raw := range g.Tickets {
		var r graphRow
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		rows[r.ID] = r
	}
	return rows
}

func getGraph(t *testing.T, url string) graphResponse {
	t.Helper()
	status, body := apiGet(t, url, ownerToken, "/api/graph")
	if status != http.StatusOK {
		t.Fatalf("GET /api/graph: %d %s", status, body)
	}
	var g graphResponse
	if err := json.Unmarshal(body, &g); err != nil {
		t.Fatalf("decode /graph: %v\n%s", err, body)
	}
	return g
}

// mcpList is ticket_list over every namespace, closed included and unpaged,
// from an MCP server built over its own MultiStore — what `tk serve` answers
// an agent with on the same data.
func mcpList(t *testing.T, root string) map[string]any {
	t.Helper()
	text, isErr := mcpCall(t, root, "ticket_list", map[string]any{"all_projects": true, "include_closed": true, "limit": 0})
	if isErr {
		t.Fatalf("ticket_list: %s", text)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// mcpCall is one tool call to an MCP server built over its own MultiStore of
// the store at root, the way `tk serve` runs: the result's text and whether
// the tool refused.
func mcpCall(t *testing.T, root, name string, args map[string]any) (string, bool) {
	t.Helper()
	server := ticketmcp.NewServer(ticket.NewMultiStore(filepath.Join(root, "tickets")), "", root)
	st, ct := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		server.Run(ctx, st)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0.1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return result.Content[0].(*mcp.TextContent).Text, result.IsError
}

// AC1: the service started on an existing store answers with what tk reads
// from it: the same qualified IDs, Root membership, dependencies, derived
// statuses and partial-read diagnostics.
func TestGraphMatchesWhatTkReads(t *testing.T) {
	root, ms := fixture(t)
	srv := start(t, root, ms)
	g := getGraph(t, srv.url)

	snap, err := ticket.NewMultiStore(filepath.Join(root, "tickets")).Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if g.Snapshot != snap.Revision() {
		t.Errorf("snapshot = %s, tk reads %s", g.Snapshot, snap.Revision())
	}
	if g.Complete != snap.Complete || g.Complete {
		t.Errorf("complete = %t, tk reads %t; the broken file makes the read partial", g.Complete, snap.Complete)
	}
	if !reflect.DeepEqual(g.Namespaces, snap.Namespaces()) {
		t.Errorf("namespaces = %v, tk reads %v", g.Namespaces, snap.Namespaces())
	}
	if !reflect.DeepEqual(g.Diagnostics, snap.Diagnostics()) || !strings.Contains(strings.Join(g.Diagnostics, "\n"), "broken-9999.md") {
		t.Errorf("diagnostics = %q, tk reads %q", g.Diagnostics, snap.Diagnostics())
	}

	rows := g.rows(t)
	if len(rows) != len(snap.Tickets) {
		t.Errorf("%d rows, tk reads %d tickets", len(rows), len(snap.Tickets))
	}
	for _, tk := range snap.Tickets {
		r, ok := rows[tk.ID]
		if !ok {
			t.Errorf("no row for %s", tk.ID)
			continue
		}
		deps := tk.Deps
		if deps == nil {
			deps = []string{}
		}
		if r.Status != string(tk.Status) || r.Type != string(tk.Type) || r.Parent != tk.Parent || !reflect.DeepEqual(r.Deps, deps) {
			t.Errorf("row %+v, tk reads status %s type %s parent %q deps %v", r, tk.Status, tk.Type, tk.Parent, deps)
		}
	}

	// Root membership: the Root epic holds children in two projects, and the
	// service names each of them with that epic as parent.
	var children []string
	for _, c := range snap.Children("_root/idea-0001") {
		children = append(children, c.ID)
	}
	sort.Strings(children)
	if want := []string{"loom/l-0003", "warp/w-0002"}; !reflect.DeepEqual(children, want) {
		t.Fatalf("tk places %v under the Root epic, want %v", children, want)
	}
	for _, id := range children {
		if rows[id].Parent != "_root/idea-0001" {
			t.Errorf("%s parent = %q in the service, want _root/idea-0001", id, rows[id].Parent)
		}
	}
	if rows["_root/idea-0001"].Type != "epic" {
		t.Errorf("Root epic row = %+v", rows["_root/idea-0001"])
	}
	// Derived, not stored: the project epic reads its open child's status, and
	// the Root epic is held off done by the partial read.
	if rows["warp/e-0005"].Status != string(ticket.StatusOpen) {
		t.Errorf("warp/e-0005 = %s, want open derived from its child", rows["warp/e-0005"].Status)
	}

	// The same rows ticket_list hands an agent over `tk serve`, byte for byte.
	list := mcpList(t, root)
	if list["snapshot"] != g.Snapshot || list["complete"] != g.Complete {
		t.Errorf("ticket_list snapshot %v complete %v, service %s %t", list["snapshot"], list["complete"], g.Snapshot, g.Complete)
	}
	listed := map[string]string{}
	for _, row := range list["tickets"].([]any) {
		b, _ := json.Marshal(row)
		listed[row.(map[string]any)["id"].(string)] = string(b)
	}
	for _, raw := range g.Tickets {
		var row map[string]any
		json.Unmarshal(raw, &row)
		b, _ := json.Marshal(row)
		if listed[row["id"].(string)] != string(b) {
			t.Errorf("service row %s\nticket_list row %s", b, listed[row["id"].(string)])
		}
	}
	if len(listed) != len(g.Tickets) {
		t.Errorf("ticket_list has %d rows, service %d", len(listed), len(g.Tickets))
	}
}

// AC2: concurrent readers share one graph between changes; competing claims
// and preconditioned edits keep their preconditions and land exactly once,
// and the outcome — and a write by a client outside the service — is what the
// next read of the service shows.
func TestReadersShareOneGraphAndCompetingWritesLandOnce(t *testing.T) {
	root, ms := fixture(t)
	srv := start(t, root, ms)
	if got := srv.live.Builds(); got != 1 {
		t.Fatalf("builds after start = %d, want 1", got)
	}

	readAll := func() string {
		const readers = 32
		revs := make([]string, readers)
		var wg sync.WaitGroup
		for i := range readers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				revs[i] = getGraph(t, srv.url).Snapshot
			}()
		}
		wg.Wait()
		for _, r := range revs[1:] {
			if r != revs[0] {
				t.Fatalf("concurrent readers saw %s and %s with no change between", revs[0], r)
			}
		}
		return revs[0]
	}
	rev := readAll()
	if got := srv.live.Builds(); got != 1 {
		t.Fatalf("builds after 32 concurrent reads with no change = %d, want 1", got)
	}

	// Competing claims: one holder.
	const racers = 12
	var wg sync.WaitGroup
	errs := make([]error, racers)
	for i := range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = ticket.ClaimTicket(srv.live.Store(), "loom/l-0004", fmt.Sprintf("agent-%d", i), time.Hour, false)
		}()
	}
	wg.Wait()
	winner := ""
	for i, err := range errs {
		var conflict *ticket.ClaimConflictError
		switch {
		case err == nil && winner == "":
			winner = fmt.Sprintf("agent-%d", i)
		case err == nil:
			t.Errorf("agent-%d also claimed, after %s", i, winner)
		case !errors.As(err, &conflict):
			t.Errorf("agent-%d: %v, want a claim conflict", i, err)
		}
	}
	if winner == "" {
		t.Fatal("no claim succeeded")
	}
	g := getGraph(t, srv.url)
	if c := g.rows(t)["loom/l-0004"].Claim; c == nil || c.Owner != winner || !c.Live {
		t.Errorf("service shows claim %+v, want %s live", c, winner)
	}
	if g.Snapshot == rev || srv.live.Builds() != 2 {
		t.Errorf("after the claim: snapshot %s (was %s), builds %d, want a new snapshot off one rebuild", g.Snapshot, rev, srv.live.Builds())
	}

	// Competing edits held against one precondition: one lands.
	snap, err := srv.live.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	read, _ := snap.Get("loom/l-0003")
	pre := read.Precondition()
	for i := range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = ticket.ApplyAction(srv.live.Store(), ticket.ActionRequest{
				ID: "loom/l-0003", ActionID: fmt.Sprintf("act-%d", i), Precondition: pre,
				Note: fmt.Sprintf("observed by %d", i), Transition: ticket.TransitionReopen,
			})
		}()
	}
	wg.Wait()
	landed := -1
	for i, err := range errs {
		switch {
		case err == nil && landed < 0:
			landed = i
		case err == nil:
			t.Errorf("act-%d also landed, after act-%d", i, landed)
		case !errors.Is(err, ticket.ErrConflict):
			t.Errorf("act-%d: %v, want ErrConflict", i, err)
		}
	}
	if landed < 0 {
		t.Fatal("no action landed")
	}
	snap, err = srv.live.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	after, _ := snap.Get("loom/l-0003")
	if after.Status != ticket.StatusOpen || len(after.Notes) != 1 || after.Notes[0].Text != fmt.Sprintf("observed by %d", landed) {
		t.Errorf("service reads l-0003 as %s with notes %+v, want open with act-%d's note alone", after.Status, after.Notes, landed)
	}
	// Another client reads the same outcome.
	other, err := ticket.NewMultiStore(filepath.Join(root, "tickets")).Get("loom/l-0003")
	if err != nil {
		t.Fatal(err)
	}
	if other.Precondition() != after.Precondition() {
		t.Error("another client reads a different l-0003 than the service")
	}

	// Writers outside the service: another tk process (its own MultiStore
	// over the same directory) and a hand edit that takes no lock at all.
	builds := srv.live.Builds()
	outside := ticket.NewMultiStore(filepath.Join(root, "tickets"))
	if err := outside.Create(mk("warp/w-0007", ticket.TypeFeature, ticket.StatusReady, "")); err != nil {
		t.Fatal(err)
	}
	g = getGraph(t, srv.url)
	if _, ok := g.rows(t)["warp/w-0007"]; !ok {
		t.Error("a ticket another client created is missing from the next read")
	}
	if err := os.Remove(filepath.Join(root, "tickets", "loom", "broken-9999.md")); err != nil {
		t.Fatal(err)
	}
	g = getGraph(t, srv.url)
	if !g.Complete || len(g.Diagnostics) != 0 {
		t.Errorf("after the broken file was removed: complete %t diagnostics %q", g.Complete, g.Diagnostics)
	}
	if got := srv.live.Builds(); got != builds+2 {
		t.Errorf("builds = %d, want %d: one per change", got, builds+2)
	}
}

// AC3: a change the service's store acknowledged survives a restart, in the
// markdown and in the graph rebuilt at start; a refused write changes neither
// the file nor the graph and reports an error.
func TestAcknowledgedChangesSurviveRestartAndRefusalsChangeNothing(t *testing.T) {
	root, ms := fixture(t)
	path := filepath.Join(root, "tickets", "loom", "l-0004.md")

	first := start(t, root, ms)
	if _, err := ticket.ClaimTicket(first.live.Store(), "loom/l-0004", "agent-a", time.Hour, false); err != nil {
		t.Fatalf("claim: %v", err)
	}
	acknowledged := getGraph(t, first.url).Snapshot
	first.stop()
	if _, err := http.Get(first.url + "/healthz"); err == nil {
		t.Fatal("the stopped service still answers")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("claim: agent-a ")) {
		t.Fatalf("the acknowledged claim is not in the markdown:\n%s", data)
	}

	second := start(t, root, ticket.NewMultiStore(filepath.Join(root, "tickets")))
	g := getGraph(t, second.url)
	if g.Snapshot != acknowledged {
		t.Errorf("rebuilt snapshot %s, acknowledged %s", g.Snapshot, acknowledged)
	}
	if c := g.rows(t)["loom/l-0004"].Claim; c == nil || c.Owner != "agent-a" {
		t.Errorf("rebuilt graph shows claim %+v, want agent-a's", c)
	}

	// Refused writes: another owner's claim, and an action held against a
	// state the ticket has left.
	builds := second.live.Builds()
	snap, err := second.live.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	read, _ := snap.Get("loom/l-0004")
	stale := read.Precondition()
	if _, err := ticket.ApplyAction(second.live.Store(), ticket.ActionRequest{ID: "loom/l-0004", ActionID: "first", Precondition: stale, Note: "first"}); err != nil {
		t.Fatalf("first action: %v", err)
	}
	g = getGraph(t, second.url)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var conflict *ticket.ClaimConflictError
	if res, err := ticket.ClaimTicket(second.live.Store(), "loom/l-0004", "agent-b", time.Hour, false); !errors.As(err, &conflict) || res != nil {
		t.Errorf("competing claim = %+v, %v; want a claim conflict and no result", res, err)
	}
	if res, err := ticket.ApplyAction(second.live.Store(), ticket.ActionRequest{ID: "loom/l-0004", ActionID: "second", Precondition: stale, Note: "second"}); !errors.Is(err, ticket.ErrConflict) || res != nil {
		t.Errorf("stale action = %+v, %v; want ErrConflict and no result", res, err)
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("a refused write changed the file:\n--- before\n%s\n--- after\n%s", before, after)
	}
	if again := getGraph(t, second.url); again.Snapshot != g.Snapshot {
		t.Errorf("a refused write moved the snapshot from %s to %s", g.Snapshot, again.Snapshot)
	}
	if got := second.live.Builds(); got != builds+1 {
		t.Errorf("builds = %d, want %d: the first action alone rebuilt", got, builds+1)
	}
}

func TestStartFailsWhenTheStoreCannotBeRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root lists every directory")
	}
	root, ms := fixture(t)
	dir := filepath.Join(root, "tickets")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	ln, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := Serve(context.Background(), ticket.NewLive(ms), root, testClients(t), ln, nil, "test"); err == nil {
		t.Fatal("Serve started over a store it cannot read")
	}
}

func TestListenRefusesAnAddressOffLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", ":0", "localhost:0", "192.168.1.10:0"} {
		if ln, err := Listen(addr); err == nil {
			ln.Close()
			t.Errorf("Listen(%q) bound off loopback", addr)
		}
	}
}

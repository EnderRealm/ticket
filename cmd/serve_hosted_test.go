package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	ticketmcp "github.com/EnderRealm/ticket/v8/internal/mcp"
	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// adapterSession starts `tk serve` as the client machine whose HOME is home,
// in dir, and opens an MCP session on its stdio. Its stderr is in the
// returned buffer.
func adapterSession(t *testing.T, home, dir string) (*gomcp.ClientSession, *bytes.Buffer) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHostedCLIHelper$", "--", "serve")
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, project.StoreRootEnv+"=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "TK_HOSTED_CLI_HELPER=1", "TK_HOSTED_HOME="+home)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	session, err := gomcp.NewClient(&gomcp.Implementation{Name: "agent", Version: "1"}, nil).Connect(context.Background(), &gomcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("start tk serve: %v\n%s", err, stderr)
	}
	t.Cleanup(func() {
		session.Close()
		if cmd.Process != nil {
			cmd.Process.Kill()
		}
	})
	return session, stderr
}

// toolResult is one call's text, failing the test when the call itself
// errs.
func toolResult(t *testing.T, s *gomcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := s.CallTool(context.Background(), &gomcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res.Content[0].(*gomcp.TextContent).Text, res.IsError
}

func toolObject(t *testing.T, s *gomcp.ClientSession, name string, args map[string]any, out any) {
	t.Helper()
	text, isErr := toolResult(t, s, name, args)
	if isErr {
		t.Fatalf("%s %v refused: %s", name, args, text)
	}
	if err := json.Unmarshal([]byte(text), out); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, text)
	}
}

func toolResultOK(t *testing.T, s *gomcp.ClientSession, name string, args map[string]any) {
	t.Helper()
	if text, isErr := toolResult(t, s, name, args); isErr {
		t.Fatalf("%s %v refused: %s", name, args, text)
	}
}

// toolSet is each tool a session offers, by name, as it is described and
// schemed.
func toolSet(t *testing.T, s *gomcp.ClientSession) map[string]string {
	t.Helper()
	out := map[string]string{}
	for tool, err := range s.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		schema, _ := json.Marshal(tool.InputSchema)
		out[tool.Name] = tool.Description + "\n" + string(schema)
	}
	return out
}

// waitForFile returns the trimmed contents of path once it has some.
func waitForFile(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if data, err := os.ReadFile(path); err == nil && len(bytes.TrimSpace(data)) > 0 {
			return strings.TrimSpace(string(data))
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s was never written", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The stdio adapter on a client machine offers the tools a local tk serve
// does, forwards ticket operations to the server's /mcp in the project its
// checkout resolves to, and runs ticket_verify itself: in a linked worktree
// of this machine's checkout, under this machine's policy, recorded on the
// server under the run's directory and acceptance ID. A job is interrupted
// by ticket_verify_cancel and by the adapter's disconnect, and neither a
// direct /mcp session nor a disconnected adapter runs a command on the
// service host.
func TestHostedMCPVerifyLocality(t *testing.T) {
	f := newHostedFixture(t)
	f.seed("alpha", &ticket.Ticket{ID: "alpha-m001", Title: "Verified through the adapter", Body: "\n## Acceptance Criteria\n\n" +
		"- The marker is written.\n  verify: touch adapter-ran\n" +
		"- A person looks.\n  test: open it\n"})
	for _, id := range []string{"alpha-m002", "alpha-m003"} {
		f.seed("alpha", &ticket.Ticket{ID: id, Title: "Runs long", Body: "\n## Acceptance Criteria\n\n" +
			"- Runs until stopped.\n  verify: sh -c 'echo $$ > " + id + ".pid; sleep 30; touch " + id + ".finished'\n"})
	}
	// beta holds a ticket under the same bare ID, so a bare ID resolved
	// anywhere but alpha shows.
	f.seed("beta", &ticket.Ticket{ID: "alpha-m001", Title: "Beta's namesake", Body: "\n## Acceptance Criteria\n\n- Never run.\n  verify: touch beta-ran\n"})

	main := checkout(t, "alice alpha")
	worktree := filepath.Join(t.TempDir(), "candidate")
	runGit(t, main, "worktree", "add", "-q", "-b", "candidate", worktree)
	if resolved, err := filepath.EvalSymlinks(worktree); err == nil {
		worktree = resolved
	}
	alice := f.client("alice-token", map[string]string{"alpha": main}, project.Config{Projects: map[string]project.ProjectConfig{"alpha": {VerifyTimeout: "90s"}}})
	adapter, stderr := adapterSession(t, alice, main)

	// The adapter offers exactly the tools a local tk serve offers, each
	// described and schemed the same.
	local := ticketmcp.NewServer(ticket.NewMultiStore(filepath.Join(f.root, "tickets")), "alpha", f.root)
	st, ct := gomcp.NewInMemoryTransports()
	if _, err := local.Connect(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(local.Shutdown)
	localSession, err := gomcp.NewClient(&gomcp.Implementation{Name: "oracle", Version: "1"}, nil).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { localSession.Close() })
	want, got := toolSet(t, localSession), toolSet(t, adapter)
	for name := range want {
		if got[name] != want[name] {
			t.Errorf("adapter's %s differs from tk serve's:\n%s\nwant\n%s", name, got[name], want[name])
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("adapter offers %s, which tk serve does not", name)
		}
	}

	// The checkout resolves the session to alpha: a bare ID is alpha's.
	var criteria struct {
		ID           string `json:"id"`
		AcceptanceID string `json:"acceptance_id"`
	}
	toolObject(t, adapter, "ticket_criteria", map[string]any{"id": "alpha-m001"}, &criteria)
	if criteria.ID != "alpha/alpha-m001" || criteria.AcceptanceID == "" {
		t.Fatalf("ticket_criteria through the adapter: %+v", criteria)
	}

	// ticket_store_info reports the policy runs here enforce.
	var info struct {
		VerifyPolicy struct {
			Timeouts map[string]ticket.VerifyTimeoutReport `json:"timeouts"`
		} `json:"verify_policy"`
		CentralRoot string `json:"central_root"`
	}
	toolObject(t, adapter, "ticket_store_info", nil, &info)
	if info.VerifyPolicy.Timeouts["alpha"].Timeout != "1m30s" || info.CentralRoot != f.root {
		t.Errorf("ticket_store_info through the adapter: %+v", info)
	}

	// A run in the linked worktree: the result names it and the acceptance
	// ID, the command ran there alone, and the server recorded the same.
	var report ticket.VerifyReport
	toolObject(t, adapter, "ticket_verify", map[string]any{"id": "alpha-m001", "dir": worktree, "acceptance_id": criteria.AcceptanceID, "candidate": "cand-mcp"}, &report)
	if report.ID != "alpha/alpha-m001" || report.Dir != worktree || report.AcceptanceID != criteria.AcceptanceID || report.Candidate != "cand-mcp" || report.RecordError != "" {
		t.Fatalf("report = id %q dir %q acceptance %q candidate %q record_error %q\n%s", report.ID, report.Dir, report.AcceptanceID, report.Candidate, report.RecordError, stderr)
	}
	if len(report.Results) != 2 || report.Results[0].Status != string(ticket.VerifyPass) || report.Results[1].Status != string(ticket.VerifyWaiting) {
		t.Errorf("results %+v", report.Results)
	}
	if !exists(filepath.Join(worktree, "adapter-ran")) {
		t.Error("the command did not run in the worktree")
	}
	for _, dir := range []string{main, f.serviceRepo["alpha"], f.serviceRepo["beta"]} {
		if exists(filepath.Join(dir, "adapter-ran")) || exists(filepath.Join(dir, "beta-ran")) {
			t.Errorf("a command ran in %s", dir)
		}
	}
	recorded := f.testResults("alpha", "alpha-m001")
	for _, want := range []string{"checkout " + worktree, "acceptance " + criteria.AcceptanceID, "candidate cand-mcp", "- PASS (exit 0): The marker is written."} {
		if !strings.Contains(recorded, want) {
			t.Errorf("recorded Test Results lack %q:\n%s", want, recorded)
		}
	}
	if got := f.testResults("beta", "alpha-m001"); got != "" {
		t.Errorf("beta's namesake was recorded:\n%s", got)
	}

	// An interrupted job: cancelled by ticket ID, its command stopped,
	// nothing recorded.
	started := make(chan string, 1)
	go func() {
		res, err := adapter.CallTool(context.Background(), &gomcp.CallToolParams{Name: "ticket_verify", Arguments: map[string]any{"id": "alpha-m002"}})
		if err != nil {
			started <- err.Error()
			return
		}
		started <- res.Content[0].(*gomcp.TextContent).Text
	}()
	pid, _ := strconv.Atoi(waitForFile(t, filepath.Join(main, "alpha-m002.pid")))
	var cancelled struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	toolObject(t, adapter, "ticket_verify_cancel", map[string]any{"id": "alpha-m002"}, &cancelled)
	if cancelled.ID != "alpha/alpha-m002" || (cancelled.State != "cancelling" && cancelled.State != "cancelled") {
		t.Errorf("ticket_verify_cancel: %+v", cancelled)
	}
	<-started
	toolObject(t, adapter, "ticket_verify_status", map[string]any{"id": "alpha-m002"}, &cancelled)
	if cancelled.State != "cancelled" {
		t.Errorf("ticket_verify_status after cancel: %+v", cancelled)
	}
	assertVerifyProcessesStopped(t, []int{pid})
	if exists(filepath.Join(main, "alpha-m002.finished")) || f.testResults("alpha", "alpha-m002") != "" {
		t.Error("the cancelled job finished or was recorded")
	}

	// A disconnected adapter: its job, which outlives the request that
	// started it, stops with it, and nothing is recorded or run on the
	// service host.
	second, _ := adapterSession(t, alice, main)
	call, abandon := context.WithCancel(context.Background())
	returned := make(chan struct{})
	go func() {
		second.CallTool(call, &gomcp.CallToolParams{Name: "ticket_verify", Arguments: map[string]any{"id": "alpha-m003"}})
		close(returned)
	}()
	pid, _ = strconv.Atoi(waitForFile(t, filepath.Join(main, "alpha-m003.pid")))
	abandon()
	<-returned
	time.Sleep(200 * time.Millisecond)
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the job stopped with its request (%v), before the disconnect", err)
	}
	second.Close()
	assertVerifyProcessesStopped(t, []int{pid})
	time.Sleep(200 * time.Millisecond)
	if f.testResults("alpha", "alpha-m003") != "" {
		t.Error("the disconnected adapter's job was recorded")
	}
	for _, dir := range []string{f.serviceRepo["alpha"], f.serviceRepo["beta"]} {
		for _, name := range []string{"alpha-m002.pid", "alpha-m003.pid", "alpha-m003.finished"} {
			if exists(filepath.Join(dir, name)) {
				t.Errorf("%s was written on the service host, in %s", name, dir)
			}
		}
	}

	// The adapter ran no sync or journal watch: either logs as it starts.
	adapter.Close()
	if log := stderr.String(); strings.Contains(log, "watch:") || strings.Contains(log, "sync") {
		t.Errorf("the adapter started background loops:\n%s", log)
	}

	// A direct /mcp session is offered no tool that runs commands, and a
	// call to one runs nothing.
	direct, err := gomcp.NewClient(&gomcp.Implementation{Name: "remote-agent", Version: "1"}, nil).Connect(context.Background(), &gomcp.StreamableClientTransport{
		Endpoint: f.url + "/mcp?project=alpha", HTTPClient: &http.Client{Transport: bearer{token: "alice-token"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { direct.Close() })
	remote := toolSet(t, direct)
	if err := os.Remove(filepath.Join(worktree, "adapter-ran")); err != nil {
		t.Fatal(err)
	}
	before := f.testResults("alpha", "alpha-m001")
	for _, name := range []string{"ticket_verify", "ticket_verify_status", "ticket_verify_cancel"} {
		if _, ok := remote[name]; ok {
			t.Errorf("/mcp offers %s", name)
		}
		if res, err := direct.CallTool(context.Background(), &gomcp.CallToolParams{Name: name, Arguments: map[string]any{"id": "alpha-m001"}}); err == nil && !res.IsError {
			t.Errorf("%s over /mcp answered", name)
		}
	}
	time.Sleep(200 * time.Millisecond)
	for _, dir := range []string{main, worktree, f.serviceRepo["alpha"], f.serviceRepo["beta"]} {
		if exists(filepath.Join(dir, "adapter-ran")) {
			t.Errorf("a direct /mcp call ran a command in %s", dir)
		}
	}
	if after := f.testResults("alpha", "alpha-m001"); after != before {
		t.Errorf("a direct /mcp call recorded a result:\n%s", after)
	}
}

// A result over 1 MiB, the longest event stream line the SDK's client reads,
// comes back through the adapter as the server's tool produced it, and the
// session answers the next call.
func TestServeHostedLargeResult(t *testing.T) {
	const limit = 1 << 20
	f := newHostedFixture(t)
	f.seed("alpha", &ticket.Ticket{ID: "alpha-l001", Title: "Long", Body: "\n" + strings.Repeat("long line ", limit/8) + "\n"})
	f.seed("alpha", &ticket.Ticket{ID: "alpha-l002", Title: "Short"})
	main := checkout(t, "alice alpha")
	adapter, stderr := adapterSession(t, f.client("alice-token", map[string]string{"alpha": main}, project.Config{}), main)

	for _, id := range []string{"alpha/alpha-l001", "alpha/alpha-l002"} {
		// /api answers with the tool's result and a newline, off no event
		// stream.
		resp, err := (&http.Client{Transport: bearer{token: "alice-token"}}).Post(f.url+"/api/ticket_show", "application/json", strings.NewReader(`{"id":"`+id+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("/api/ticket_show %s: %d %v", id, resp.StatusCode, err)
		}
		want := strings.TrimSuffix(string(body), "\n")
		if id == "alpha/alpha-l001" && len(want) <= limit {
			t.Fatalf("the long result is %d bytes, not over %d", len(want), limit)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		began := time.Now()
		res, err := adapter.CallTool(ctx, &gomcp.CallToolParams{Name: "ticket_show", Arguments: map[string]any{"id": id}})
		cancel()
		if err != nil {
			t.Errorf("ticket_show %s (%d bytes) after %s: %v\n%s", id, len(want), time.Since(began).Round(time.Millisecond), err, stderr)
			continue
		}
		if got := res.Content[0].(*gomcp.TextContent).Text; res.IsError || got != want {
			t.Errorf("ticket_show %s: isError %t, %d bytes, want the server's %d", id, res.IsError, len(got), len(want))
		}
	}
}

// A reply cut off partway fails its call alone: the session answers the next.
func TestServeHostedCutReply(t *testing.T) {
	f := newHostedFixture(t)
	f.seed("alpha", &ticket.Ticket{ID: "alpha-l001", Title: "Long", Body: "\n" + strings.Repeat("long line ", 10000) + "\n"})
	target, err := url.Parse(f.url)
	if err != nil {
		t.Fatal(err)
	}
	var cut atomic.Bool
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ErrorLog = log.New(io.Discard, "", 0)
	proxy.ModifyResponse = func(resp *http.Response) error {
		if cut.Load() {
			resp.Body = io.NopCloser(io.MultiReader(io.LimitReader(resp.Body, 50000), iotest.ErrReader(io.ErrUnexpectedEOF)))
		}
		return nil
	}
	front := httptest.NewServer(proxy)
	t.Cleanup(front.Close)
	f.url = front.URL
	main := checkout(t, "alice alpha")
	adapter, _ := adapterSession(t, f.client("alice-token", map[string]string{"alpha": main}, project.Config{}), main)

	show := &gomcp.CallToolParams{Name: "ticket_show", Arguments: map[string]any{"id": "alpha-l001"}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cut.Store(true)
	if res, err := adapter.CallTool(ctx, show); err == nil && !res.IsError {
		t.Error("the cut reply was answered as a result")
	} else {
		t.Logf("cut reply: %v", err)
	}
	cut.Store(false)
	if res, err := adapter.CallTool(ctx, show); err != nil || res.IsError {
		t.Errorf("the call after the cut reply: %v", err)
	}
}

// noteCount is how many of the ticket's notes on the service store read text.
func (f *hostedFixture) noteCount(ns, id, text string) int {
	f.t.Helper()
	tk, err := f.store(ns).Get(id)
	if err != nil {
		f.t.Fatal(err)
	}
	n := 0
	for _, note := range tk.Notes {
		if note.Text == text {
			n++
		}
	}
	return n
}

// A tk server restart costs the adapter nothing: the next call opens a new
// session in the same project, whether it is a read, a ticket_verify or a
// write, and a write sent once is applied once.
func TestHostedAdapterReconnects(t *testing.T) {
	f := newHostedFixture(t)
	f.seed("alpha", &ticket.Ticket{ID: "alpha-r001", Title: "Outlives the server", Body: "\n## Acceptance Criteria\n\n- The marker is written.\n  verify: touch reconnect-ran\n"})
	// A bare ID resolved outside the first session's project is ambiguous.
	f.seed("beta", &ticket.Ticket{ID: "alpha-r001", Title: "Beta's namesake"})
	main := checkout(t, "alice alpha")
	adapter, stderr := adapterSession(t, f.client("alice-token", map[string]string{"alpha": main}, project.Config{}), main)

	read := func(when string) {
		t.Helper()
		var shown struct {
			ID string `json:"id"`
		}
		toolObject(t, adapter, "ticket_show", map[string]any{"id": "alpha-r001"}, &shown)
		if shown.ID != "alpha/alpha-r001" {
			t.Errorf("ticket_show %s: id %q", when, shown.ID)
		}
	}
	read("before a restart")

	f.restart()
	read("after a restart")

	f.restart()
	var report ticket.VerifyReport
	toolObject(t, adapter, "ticket_verify", map[string]any{"id": "alpha-r001"}, &report)
	if !report.OK || report.RecordError != "" || !exists(filepath.Join(main, "reconnect-ran")) {
		t.Errorf("ticket_verify after a restart: %+v\n%s", report, stderr)
	}
	if got := f.testResults("alpha", "alpha-r001"); !strings.Contains(got, "- PASS (exit 0): The marker is written.") {
		t.Errorf("the run after a restart was not recorded:\n%s", got)
	}

	f.restart()
	toolResultOK(t, adapter, "ticket_add_note", map[string]any{"id": "alpha-r001", "text": "first after a restart"})
	if n := f.noteCount("alpha", "alpha-r001", "first after a restart"); n != 1 {
		t.Errorf("the note sent once after a restart is on the ticket %d times", n)
	}

	// Calls that meet the lost session together.
	f.restart()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			res, err := adapter.CallTool(context.Background(), &gomcp.CallToolParams{Name: "ticket_add_note", Arguments: map[string]any{"id": "alpha-r001", "text": "together " + strconv.Itoa(i)}})
			if err != nil || res.IsError {
				t.Errorf("concurrent note %d after a restart: %v", i, err)
			}
		})
	}
	wg.Wait()
	for i := range 8 {
		if n := f.noteCount("alpha", "alpha-r001", "together "+strconv.Itoa(i)); n != 1 {
			t.Errorf("concurrent note %d is on the ticket %d times", i, n)
		}
	}

	// A call made while the server is down fails, is not queued, and does not
	// cost the adapter the calls after it.
	f.stop()
	down := &gomcp.CallToolParams{Name: "ticket_add_note", Arguments: map[string]any{"id": "alpha-r001", "text": "while down"}}
	if res, err := adapter.CallTool(context.Background(), down); err == nil && !res.IsError {
		t.Error("a write was answered with the server down")
	}
	f.start(strings.TrimPrefix(f.url, "http://"))
	read("once the server is back")
	if n := f.noteCount("alpha", "alpha-r001", "while down"); n != 0 {
		t.Errorf("the note sent while the server was down is on the ticket %d times", n)
	}
}

// A connection the stopped server closed costs the adapter no call. The client
// of one can write its request before it learns of the close and then reads
// EOF, which net/http does not replay for a POST. The front server makes every
// connection older than the last restart one of those.
func TestHostedAdapterStaleConnection(t *testing.T) {
	f := newHostedFixture(t)
	f.seed("alpha", &ticket.Ticket{ID: "alpha-k001", Title: "Read on a live connection", Body: "\n## Acceptance Criteria\n\n- It runs.\n  verify: true\n"})
	target, err := url.Parse(f.url)
	if err != nil {
		t.Fatal(err)
	}
	var restarts atomic.Int64
	type openedKey struct{}
	proxy := httputil.NewSingleHostReverseProxy(target)
	// The proxy's own connections to the server must not go stale.
	proxy.Transport = &http.Transport{DisableKeepAlives: true}
	front := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Value(openedKey{}).(int64) == restarts.Load() {
			proxy.ServeHTTP(w, r)
			return
		}
		closeUnanswered(t, w, r)
	}))
	front.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, openedKey{}, restarts.Load())
	}
	front.Start()
	t.Cleanup(front.Close)
	main := checkout(t, "alice alpha")
	backend := f.url
	f.url = front.URL
	home := f.client("alice-token", map[string]string{"alpha": main}, project.Config{})
	f.url = backend
	adapter, stderr := adapterSession(t, home, main)
	restart := func() {
		t.Helper()
		f.restart()
		restarts.Add(1)
	}

	restart()
	var shown struct {
		ID string `json:"id"`
	}
	toolObject(t, adapter, "ticket_show", map[string]any{"id": "alpha-k001"}, &shown)
	if shown.ID != "alpha/alpha-k001" {
		t.Errorf("ticket_show after a restart: id %q", shown.ID)
	}

	restart()
	toolResultOK(t, adapter, "ticket_add_note", map[string]any{"id": "alpha-k001", "text": "after a restart"})
	if n := f.noteCount("alpha", "alpha-k001", "after a restart"); n != 1 {
		t.Errorf("the note sent once after a restart is on the ticket %d times", n)
	}

	restart()
	var report ticket.VerifyReport
	toolObject(t, adapter, "ticket_verify", map[string]any{"id": "alpha-k001"}, &report)
	if !report.OK || report.RecordError != "" {
		t.Errorf("ticket_verify after a restart: %+v\n%s", report, stderr)
	}
}

// closeUnanswered closes a request's connection with no answer, which its
// client reads as EOF. The body is read first: closing with it unread resets
// the connection instead.
func closeUnanswered(t *testing.T, w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		t.Errorf("hijack: %v", err)
		return
	}
	conn.Close()
}

// A call the server ran whose session is lost under it is an error, never a
// second application, and the calls after it get a new session.
func TestHostedAdapterUnknownOutcome(t *testing.T) {
	f := newHostedFixture(t)
	f.seed("alpha", &ticket.Ticket{ID: "alpha-u001", Title: "Noted once"})
	target, err := url.Parse(f.url)
	if err != nil {
		t.Fatal(err)
	}
	// In front of the server: the "held" note's answer waits for release, the
	// "refused" note is answered 404 once and never reaches the server, the
	// "broken" note runs and is answered 500, and the "dropped" note runs and
	// its connection is closed with no answer.
	var refused atomic.Bool
	ran, release := make(chan struct{}), make(chan struct{})
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		switch {
		case bytes.Contains(body, []byte("held note")):
			answer := httptest.NewRecorder()
			proxy.ServeHTTP(answer, r)
			close(ran)
			<-release
			w.Header().Set("Content-Type", answer.Header().Get("Content-Type"))
			w.Write(answer.Body.Bytes())
		case bytes.Contains(body, []byte("refused note")) && refused.CompareAndSwap(false, true):
			http.Error(w, "session not found", http.StatusNotFound)
		case bytes.Contains(body, []byte("broken note")):
			proxy.ServeHTTP(httptest.NewRecorder(), r)
			http.Error(w, "broken", http.StatusInternalServerError)
		case bytes.Contains(body, []byte("dropped note")):
			proxy.ServeHTTP(httptest.NewRecorder(), r)
			closeUnanswered(t, w, r)
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(front.Close)
	f.url = front.URL
	main := checkout(t, "alice alpha")
	adapter, _ := adapterSession(t, f.client("alice-token", map[string]string{"alpha": main}, project.Config{}), main)
	note := func(text string) error {
		res, err := adapter.CallTool(context.Background(), &gomcp.CallToolParams{Name: "ticket_add_note", Arguments: map[string]any{"id": "alpha-u001", "text": text}})
		if err == nil && res.IsError {
			t.Errorf("%s refused: %s", text, res.Content[0].(*gomcp.TextContent).Text)
		}
		return err
	}

	held := make(chan error, 1)
	go func() { held <- note("held note") }()
	<-ran
	if err := note("refused note"); err != nil {
		t.Errorf("the note the server answered 404: %v", err)
	}
	close(release)
	if err := <-held; err == nil {
		t.Error("the note in flight on the lost session was answered as a result")
	}
	if err := note("broken note"); err == nil {
		t.Error("the note answered 500 was answered as a result")
	}
	if err := note("dropped note"); err == nil {
		t.Error("the note whose connection was closed unanswered was answered as a result")
	} else if !strings.Contains(err.Error(), "EOF") {
		t.Errorf("the note whose connection was closed unanswered: %v, want EOF", err)
	}
	if err := note("last note"); err != nil {
		t.Errorf("the note after the lost sessions: %v", err)
	}
	for _, text := range []string{"held note", "refused note", "broken note", "dropped note", "last note"} {
		if n := f.noteCount("alpha", "alpha-u001", text); n != 1 {
			t.Errorf("the %s is on the ticket %d times", text, n)
		}
	}
}

package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/internal/server"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
)

const shuttleToken = "shuttle-secret"

// webTokens are the tokens the page is given.
var webTokens = []string{"alice-token", "bob-token", shuttleToken}

// dropped is the status a switchable server uses for a connection it cuts.
const dropped = -1

// gate answers for the server behind it while status is set, holds the requests
// for one path while it is told to, and keeps what each request that reached it
// carried.
type gate struct {
	*httptest.Server
	mu     sync.Mutex
	status int
	path   string
	held   chan struct{}
	// release ends the last hold, and does nothing once it has.
	release func()
	urls    []string
	tokens  []string
}

func newGate(t *testing.T, header string, gated func(path string) bool, next http.Handler) *gate {
	t.Helper()
	g := &gate{release: func() {}}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		path, held := g.path, g.held
		g.mu.Unlock()
		if held != nil && r.URL.Path == path {
			select {
			case <-held:
			case <-r.Context().Done():
				return
			}
		}
		g.mu.Lock()
		status := g.status
		g.urls = append(g.urls, r.URL.String())
		if token := r.Header.Get(header); token != "" {
			g.tokens = append(g.tokens, token)
		}
		g.mu.Unlock()
		switch {
		case status == 0 || !gated(r.URL.Path):
			next.ServeHTTP(w, r)
		case status == dropped:
			panic(http.ErrAbortHandler)
		default:
			http.Error(w, "unavailable", status)
		}
	}))
	g.Config.ErrorLog = log.New(os.Stderr, "", 0)
	t.Cleanup(func() {
		// Close waits for the requests in flight, a held one included.
		g.mu.Lock()
		release := g.release
		g.mu.Unlock()
		release()
		g.Close()
	})
	return g
}

func (g *gate) answer(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.status = status
}

// hold keeps requests for path in flight until release. They are answered as of
// the release, from what the server holds then.
func (g *gate) hold(path string) (release func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	held := make(chan struct{})
	g.path, g.held = path, held
	g.release = sync.OnceFunc(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.held = nil
		close(held)
	})
	return g.release
}

// carried is every token the gate has seen since the last call.
func (g *gate) carried() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	tokens := g.tokens
	g.tokens = nil
	return tokens
}

// newFront puts a gate between the browser and the fixture's tk server. The
// page always loads. The gate is on the API.
func newFront(t *testing.T, f *hostedFixture) *gate {
	t.Helper()
	target, err := url.Parse(f.url)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	// An idle connection would hold up the server's stop.
	proxy.Transport = &http.Transport{DisableKeepAlives: true}
	return newGate(t, "X-Weaver-Shuttle-Token", func(path string) bool { return strings.HasPrefix(path, "/api/") }, proxy)
}

// newShuttle is a Shuttle host with one finished job and one book, both of
// alpha/plan-e001, that admits shuttleToken. more adds to what it answers, by
// path.
func newShuttle(t *testing.T, more ...map[string]string) *gate {
	t.Helper()
	const run = `"project":"alpha","run_id":"r-1","ticket":"alpha/plan-e001","state":"over","outcome":"succeeded","landing":"landed","created_at":"2026-12-02T10:00:00Z","updated_at":"2026-12-02T11:00:00Z"`
	replies := map[string]string{
		"/v2/service":               `"service":{"host_name":"studio","service_versions":["weft-service/v2"],"capabilities":[{"id":"history","state":"served"},{"id":"questions","state":"served"},{"id":"queue","state":"served"},{"id":"books","state":"served"},{"id":"notebook","state":"served"}]}`,
		"/v2/runs":                  `"runs":[{` + run + `}],"page":{"next_before":null}`,
		"/v2/runs/r-1":              `"run":{` + run + `,"stages":[],"segments":[]}`,
		"/v2/questions":             `"questions":[]`,
		"/v2/queue":                 `"queue":{"entries":[]}`,
		"/v2/observers":             `"observers":[]`,
		"/v2/books":                 `"books":[{"epic":"alpha/plan-e001","name":"The plan","revision":1}]`,
		"/v2/books/alpha/plan-e001": `"book":{"epic":"alpha/plan-e001","revision":1,"phases":[{"name":"First","steps":[]}],"steps":[]}`,
	}
	for _, m := range more {
		maps.Copy(replies, m)
	}
	return newGate(t, "Authorization", func(string) bool { return true }, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+shuttleToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		reply, ok := replies[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"contract_version":"weft-service/v2","host_id":"h-studio","as_of":9,%s}`, reply)
	}))
}

// admit makes names the only callers the next start knows.
func (f *hostedFixture) admit(names ...string) {
	f.t.Helper()
	list := "clients:\n"
	for i, name := range names {
		sum := sha256.Sum256([]byte(name + "-token"))
		list += fmt.Sprintf("  - name: %s\n    owner: %t\n    token_sha256: %s\n", name, i == 0, hex.EncodeToString(sum[:]))
	}
	path := filepath.Join(f.t.TempDir(), "clients.yaml")
	if err := os.WriteFile(path, []byte(list), 0o600); err != nil {
		f.t.Fatal(err)
	}
	clients, err := server.LoadClients(path)
	if err != nil {
		f.t.Fatal(err)
	}
	f.clients = clients
}

func (f *hostedFixture) useShuttle(origin string) {
	f.t.Helper()
	f.options = []server.Option{server.WithShuttle(origin)}
	f.restart()
}

func (b *browser) connectShuttle(token string) {
	b.t.Helper()
	b.click("#settings", "")
	b.fill("#shuttle-token", token)
	b.click("#preferences button[type=submit]", "Save settings")
}

// saved waits until exactly wants are the tokens this browser keeps, and
// checks that the page shows none.
func (b *browser) saved(wants ...string) {
	b.t.Helper()
	b.until(fmt.Sprintf("the saved tokens to be %q", wants), func() bool {
		var kept string
		b.eval("JSON.stringify(Object.entries(localStorage))", &kept)
		return !slices.ContainsFunc(webTokens, func(token string) bool {
			return strings.Contains(kept, token) != slices.Contains(wants, token)
		})
	})
	var page string
	b.eval("location.href + '\\n' + document.body.innerText", &page)
	wantNoText(b.t, "the page", page, webTokens...)
}

// signedIn waits for live tickets and jobs, with no token asked for.
func (b *browser) signedIn() {
	b.t.Helper()
	b.shows("#stamp", "Tickets read")
	b.visit("Runs")
	b.shows("#results", "alpha/plan-e001")
	if form := b.text("#connect"); form != "" {
		b.t.Errorf("a signed-in page asks for a token: %s", form)
	}
}

func TestHostedWebStaysSignedIn(t *testing.T) {
	f := newHostedFixture(t)
	logged := filepath.Join(t.TempDir(), "log")
	out, err := os.Create(logged)
	if err != nil {
		t.Fatal(err)
	}
	log.SetOutput(out)
	t.Cleanup(func() {
		log.SetOutput(os.Stderr)
		out.Close()
	})
	f.seed("alpha", &ticket.Ticket{ID: "plan-e001", Title: "The plan", Type: ticket.TypeEpic, Status: ticket.StatusBacklog})
	shuttle, moved := newShuttle(t), newShuttle(t)
	f.useShuttle(shuttle.URL)
	front := newFront(t, f)
	b := newBrowser(t)

	// Entered once each, the tokens outlast the page and reach a new tab.
	b.connect(front.URL, "alice-token")
	b.saved("alice-token")
	b.pin("alpha")
	b.connectShuttle(shuttleToken)
	b.signedIn()
	b.saved("alice-token", shuttleToken)
	b.reload()
	b.signedIn()
	first := b.tab()
	b.open(front.URL + "/#runs")
	b.signedIn()

	// Disconnect Shuttle removes its token alone, and the tab still using it
	// does not put it back.
	b.click("#settings", "")
	b.click("#forget-shuttle", "")
	b.shows("#results", "Shuttle disconnected")
	b.saved("alice-token")
	second := b.session
	first()
	b.click("#refresh", "")
	b.signedIn()
	b.saved("alice-token")
	b.reload()
	b.shows("#stamp", "Tickets read")
	b.shows("#results", "Shuttle disconnected")

	// A read that fails is not a refusal, of either token.
	b.connectShuttle(shuttleToken)
	b.signedIn()
	for _, status := range []int{http.StatusInternalServerError, dropped} {
		shuttle.answer(status)
		b.reload()
		b.shows("#results", "Shuttle ")
		b.shows("#notice", "Retry")
		b.saved("alice-token", shuttleToken)
		shuttle.answer(0)
		b.click("#notice button", "Retry")
		b.signedIn()

		front.answer(status)
		b.reload()
		b.shows("#page", "Ticket unavailable")
		b.saved("alice-token", shuttleToken)
		front.answer(0)
		b.click("#page button", "Retry")
		b.signedIn()
	}

	// Shuttle refuses the token to a page that already has its jobs, then to
	// one that is loading.
	shuttle.answer(http.StatusUnauthorized)
	b.visit("Books")
	b.shows("#notice", "Shuttle refused its token")
	b.saved("alice-token")
	b.click("#refresh", "")
	b.shows("#results", "Shuttle refused")
	shuttle.answer(0)
	b.connectShuttle(shuttleToken)
	b.shows("#results", "The plan")
	b.saved("alice-token", shuttleToken)
	shuttle.answer(http.StatusUnauthorized)
	b.reload()
	b.shows("#results", "Shuttle refused")
	b.saved("alice-token")
	b.reload()
	b.shows("#results", "Shuttle disconnected")
	shuttle.answer(0)
	b.connectShuttle(shuttleToken)
	b.signedIn()

	// Disconnect removes both, with the server down too.
	front.answer(http.StatusBadGateway)
	b.reload()
	b.shows("#page", "Ticket unavailable")
	b.disconnect()
	b.saved()
	front.answer(0)
	b.reload()
	b.shows("#connect", "Connect to Ticket")
	b.connect(front.URL, "alice-token")
	b.visit("Runs")
	b.shows("#results", "Shuttle disconnected")
	b.connectShuttle(shuttleToken)
	b.signedIn()

	// Another origin at the same server is never sent the token, by a page
	// already open or by a new one, and going back does not restore it.
	f.useShuttle(moved.URL)
	front.carried()
	b.click("#refresh", "")
	b.shows("#results", "Shuttle disconnected")
	b.saved("alice-token")
	f.useShuttle(shuttle.URL)
	b.reload()
	b.connectShuttle(shuttleToken)
	b.signedIn()
	b.saved("alice-token", shuttleToken)
	b.open("about:blank")
	f.useShuttle(moved.URL)
	if got := front.carried(); !slices.Contains(got, shuttleToken) {
		t.Fatal("the gate does not see the Shuttle token")
	}
	b.open(front.URL + "/#runs")
	b.shows("#results", "Shuttle disconnected")
	b.saved("alice-token")
	if got := front.carried(); len(got) != 0 {
		t.Errorf("%d requests carried a Shuttle token to a server naming another origin", len(got))
	}
	if got := moved.carried(); len(got) != 0 {
		t.Errorf("another Shuttle was sent %q", got)
	}
	f.useShuttle(shuttle.URL)
	b.reload()
	b.shows("#results", "Shuttle disconnected")
	b.connectShuttle(shuttleToken)
	b.signedIn()

	// A refused Ticket token is removed, and Shuttle's waits for the next.
	f.admit("bob")
	f.restart()
	b.reload()
	b.shows("#connect", "Check your token", "refused this token")
	b.saved(shuttleToken)
	b.reload()
	b.shows("#connect", "Connect to Ticket")
	b.fill("#access-token", "bob-token")
	b.click("#connect button[type=submit]", "Connect")
	b.signedIn()
	b.saved("bob-token", shuttleToken)

	// The other tab still holds the refused one. Its 401 leaves the newer.
	b.session = second
	b.click("#refresh", "")
	b.shows("#connect", "Check your token")
	b.saved("bob-token", shuttleToken)

	// Disconnect is there for what is saved, with no token in use, and the
	// editor's own field says where the next one goes.
	b.click("#settings", "")
	b.click("#disconnect", "")
	b.saved()
	b.fill("#access-token", "bob-token")
	b.click("#connect button[type=submit]", "Connect")
	b.connectShuttle(shuttleToken)
	b.signedIn()
	b.click("#new-ticket", "")
	b.fill("#editor [name=title]", "Written before the refusal")
	f.admit("alice")
	f.restart()
	b.click("#editor button", "Create ticket")
	b.shows("#editor", "refused this token", "saved in this browser", "Disconnect in Settings removes it")
	b.saved(shuttleToken)
	b.fill("#editor [aria-label='Reconnection token']", "alice-token")
	b.click("#editor button", "Create ticket")
	b.gone("#editor")
	b.saved("alice-token", shuttleToken)
	f.admit("bob")
	f.restart()
	b.reload()
	b.shows("#connect", "Check your token")
	b.disconnect()
	b.saved()

	log.SetOutput(os.Stderr)
	lines, err := os.ReadFile(logged)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) == 0 {
		t.Error("the server logged nothing")
	}
	wantNoText(t, "the server's log", string(lines), webTokens...)
	for _, g := range []*gate{front, shuttle, moved} {
		wantNoText(t, "the requested addresses", strings.Join(g.urls, "\n"), webTokens...)
	}
}

// watchPolicy keeps every violation of the page's policy, from before its
// first line runs.
const watchPolicy = `window.violations = []
document.addEventListener('securitypolicyviolation', e => violations.push(e.effectiveDirective + ' ' + e.blockedURI + ' ' + e.sample))`

func TestHostedWebPolicy(t *testing.T) {
	f := newHostedFixture(t)
	f.seed(project.RootNamespace, &ticket.Ticket{ID: "idea-e002", Title: "Root plan", Type: ticket.TypeEpic, Status: ticket.StatusBacklog})
	f.seed("alpha", &ticket.Ticket{ID: "plan-e001", Title: "The plan", Type: ticket.TypeEpic, Status: ticket.StatusBacklog})
	f.seed("alpha", &ticket.Ticket{ID: "done-c001", Title: "Finished member", Status: ticket.StatusDone, Parent: "plan-e001"})
	f.seed("alpha", &ticket.Ticket{ID: "test-c002", Title: "Waiting test", Status: ticket.StatusTesting, Parent: "plan-e001",
		Body: "\n## Acceptance Criteria\n\n- It shows.\n  test: Look at it.\n"})
	f.seed("alpha", &ticket.Ticket{ID: "work-c003", Title: "Open work", Status: ticket.StatusOpen, Parent: "plan-e001"})
	loom := filepath.Join(t.TempDir(), "loom")
	if err := os.WriteFile(loom, []byte(`#!/bin/sh
case "$1 $2" in
"knowledge list") echo '{"state":"empty","complete":true,"items":[]}' ;;
"cost-report "*) echo '{"runs":[]}' ;;
*) echo '{"state":"empty","sessions":[]}' ;;
esac
`), 0o700); err != nil {
		t.Fatal(err)
	}
	f.options = []server.Option{server.WithShuttle(newShuttle(t).URL), server.WithLoom(loom)}
	f.restart()
	b := newBrowser(t)
	b.call("Page.enable", nil, nil)
	b.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": watchPolicy}, nil)
	violations := func() (got []string) {
		b.eval("violations", &got)
		return got
	}

	b.connect(f.url, "alice-token")
	b.pin("alpha")
	b.connectShuttle(shuttleToken)
	b.visit("Runs")
	b.shows("#results", "alpha/plan-e001")
	for _, page := range [][2]string{
		{"Inbox", "Waiting test"}, {"Projects", "alpha"}, {"Activity", "Finished member"}, {"Scratch pad", ""}, {"Tickets", "Open work"},
		{"Epics", "The plan"}, {"Books", "The plan"}, {"Runs", "The plan"}, {"Sessions", "No matching sessions"}, {"Test", "Waiting test"},
		{"Observers", "No matching observers"}, {"Knowledge", "No matching knowledge"}, {"Metrics", ""},
	} {
		b.visit(page[0])
		b.shows("#page", page[1])
		if got := violations(); len(got) != 0 {
			t.Errorf("%s breaks the policy: %q", page[0], got)
		}
	}
	var pages int
	b.eval("document.querySelectorAll('#rail nav a').length", &pages)
	if pages != 13 {
		t.Errorf("the rail has %d pages, and this test visits 13", pages)
	}
	b.visit("Tickets")
	b.click("#page button", "Kanban")
	b.shows(".board", "Open work")
	b.click("#new-ticket", "")
	b.shows("dialog", "New ticket")
	b.click("dialog [data-action=close]", "Cancel")
	b.click("#settings", "")
	b.shows("#shuttle-connection", "studio", "Saved in this browser", "Disconnect Shuttle")
	b.shows("#credential", "saved in this browser", "Disconnect removes it")
	b.click("#preferences button", "Dark")
	b.click("#preferences button", "Cancel")
	b.visit("Epics")
	var width float64
	b.eval("find('.track i').reduce((most, bar) => Math.max(most, bar.getBoundingClientRect().width), 0)", &width)
	if width == 0 {
		t.Error("the policy leaves the progress bars without their inline width")
	}
	if got := violations(); len(got) != 0 {
		t.Fatalf("the dashboard breaks its policy: %q", got)
	}

	// Markup that got past an escape would arrive in these two forms.
	var ran []string
	b.eval(`(async () => {
		window.ran = []
		const script = document.createElement('script')
		script.textContent = "ran.push('inline script')"
		document.querySelector('#page').append(script)
		await new Promise(resolve => {
			document.querySelector('#page').insertAdjacentHTML('beforeend', '<img src="/web/missing.png" onerror="ran.push(\'inline handler\')">')
			document.querySelector('#page img').addEventListener('error', resolve)
		})
		return ran
	})()`, &ran)
	if len(ran) != 0 {
		t.Errorf("injected markup ran: %q", ran)
	}
	if got := violations(); len(got) != 2 {
		t.Errorf("the browser reported %q, want a refusal of each", got)
	}
}

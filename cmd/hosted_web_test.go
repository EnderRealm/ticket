package cmd

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/internal/server"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
)

// The hosted web tests open the dashboard the fixture's tk server serves in a
// real browser and use it as an operator does, beside the CLI and MCP clients
// of the same server.

// connect opens the dashboard and gives it token, in place of any it saved.
func (b *browser) connect(url, token string) {
	b.t.Helper()
	b.open(url + "/")
	b.until("the dashboard to load", func() bool { return b.text("#connect")+b.text("#stamp") != "" })
	if b.text("#connect") == "" {
		b.disconnect()
	}
	b.fill("#access-token", token)
	b.click("#connect button[type=submit]", "Connect")
	b.shows("#stamp", "Tickets read")
}

func (b *browser) disconnect() {
	b.t.Helper()
	b.click("#settings", "")
	b.click("#disconnect", "")
	b.shows("#connect", "Connect to Ticket")
}

// visit follows the navigation link to a page and waits for the page to be
// drawn: the address changes after the click has been handled.
func (b *browser) visit(page string) {
	b.t.Helper()
	b.click("#rail nav a", page)
	b.shows("#page h1", page)
}

// pin adds projects to the workspace, which starts with Root and the projects
// this repository's operator has.
func (b *browser) pin(projects ...string) {
	b.t.Helper()
	b.visit("Projects")
	for _, p := range projects {
		b.click(`.project-card button[aria-label="Pin `+p+`"]`, "")
		b.shows("#rail .rail-projects", p)
	}
}

// search types query into the Tickets page's search.
func (b *browser) search(query string) {
	b.t.Helper()
	b.visit("Tickets")
	b.fill("#query", query)
}

// lists waits until the list holds exactly the tickets ids, in any order.
func (b *browser) lists(ids ...string) {
	b.t.Helper()
	slices.Sort(ids)
	b.until("the list to hold "+strings.Join(ids, ", "), func() bool {
		var got []string
		b.eval("find('.ticket-list .record').map(e => e.querySelector('.ticket-id').innerText).sort()", &got)
		return slices.Equal(got, ids)
	})
}

func (b *browser) openRow(id string) {
	b.t.Helper()
	b.click(`.ticket-list .record[data-id="`+id+`"] .row-hit`, "")
	b.reads(id)
}

// reads waits for the detail view to have loaded the ticket id, selected in
// the address too, and returns what it shows.
func (b *browser) reads(id string) string {
	b.t.Helper()
	b.until("the detail of "+id, func() bool {
		var open bool
		b.eval("!reading() && location.hash === "+js("#tickets/"+id)+" && find('#detail .reader-top .ticket-id')[0]?.innerText === "+js(id)+" && find('#detail .history').length === 1", &open)
		return open
	})
	return b.text("#detail")
}

// related is the detail view's related tickets, by the heading they are under.
func (b *browser) related() map[string][]string {
	b.t.Helper()
	var out map[string][]string
	b.eval(`Object.fromEntries(find('#detail aside section').map(s => [
		s.querySelector('h3').firstChild.textContent.trim(),
		[...s.querySelectorAll('.related')].map(r => r.querySelector(':scope > .ticket-id').innerText + ' ' + r.querySelector('.badge').innerText).sort()]))`, &out)
	return out
}

func (b *browser) wantRelated(want map[string][]string) {
	b.t.Helper()
	if got := b.related(); js(got) != js(want) {
		b.t.Errorf("related tickets are %s, want %s", js(got), js(want))
	}
}

func wantText(t *testing.T, where, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("%s lacks %q:\n%s", where, want, text)
		}
	}
}

func wantNoText(t *testing.T, where, text string, unwanted ...string) {
	t.Helper()
	for _, s := range unwanted {
		if strings.Contains(text, s) {
			t.Errorf("%s has %q:\n%s", where, s, text)
		}
	}
}

func TestHostedWebTicketDetail(t *testing.T) {
	f := newHostedFixture(t)
	b := newBrowser(t)
	// Every bare ID here is in two namespaces, so one resolved in the wrong
	// project shows.
	f.seed(project.RootNamespace, &ticket.Ticket{ID: "plan-e001", Title: "Root plan", Type: ticket.TypeEpic, Status: ticket.StatusBacklog, Body: "\nSpans both projects.\n"})
	f.seed("alpha", &ticket.Ticket{ID: "plan-e001", Title: "Alpha plan", Type: ticket.TypeEpic, Status: ticket.StatusBacklog})
	f.seed("alpha", &ticket.Ticket{ID: "gate-d001", Title: "Alpha gate", Status: ticket.StatusDone, Parent: "plan-e001"})
	f.seed("beta", &ticket.Ticket{ID: "gate-d001", Title: "Beta gate", Status: ticket.StatusOpen})
	f.seed("alpha", &ticket.Ticket{
		ID: "same-c001", Title: "Alpha namesake", Parent: "_root/plan-e001", Deps: []string{"gate-d001", "beta/gate-d001"},
		Body:  "\nAlpha's own text.\n\n## Acceptance Criteria\n\n- Alpha's criterion.\n",
		Notes: []ticket.Note{{Timestamp: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC), Text: "Alpha's older note"}},
	})
	f.seed("beta", &ticket.Ticket{ID: "same-c001", Title: "Beta namesake", Status: ticket.StatusOpen, Parent: "_root/plan-e001", Body: "\nBeta's own text.\n"})
	ok(t, f.client("bob-token", nil, project.Config{}), t.TempDir(), "--project", "alpha", "add-note", "same-c001", "Alpha's newer note")
	store := treeDigest(t, filepath.Join(f.root, "tickets"))
	secrets := []string{"plan-e001", "same-c001", "gate-d001", "namesake", "own text", "alpha", "beta"}

	// Reaching the page is not access: it offers the connect form alone, and
	// the API behind it answers neither a read nor an edit.
	b.open(f.url + "/#tickets/alpha/same-c001")
	b.shows("#connect", "Connect to Ticket")
	wantNoText(t, "the page before a token", b.text("body"), secrets...)
	for _, call := range []string{
		"fetch('/api/dashboard')",
		"fetch('/api/ticket_show', {method: 'POST', body: JSON.stringify({id: 'alpha/same-c001'})})",
		"fetch('/api/ticket_edit', {method: 'POST', body: JSON.stringify({id: 'alpha/same-c001', title: 'Taken'})})",
	} {
		var reply struct {
			Status int
			Body   string
		}
		b.eval(call+".then(async r => ({status: r.status, body: await r.text()}))", &reply)
		if reply.Status != 401 {
			t.Errorf("%s with no token answered %d", call, reply.Status)
		}
		wantNoText(t, call, reply.Body, secrets...)
	}
	b.fill("#access-token", "mallory-token")
	b.click("#connect button[type=submit]", "Connect")
	b.shows("#connect", "Check your token", "refused this token")
	wantNoText(t, "the page after a refused token", b.text("body"), secrets...)
	if got := treeDigest(t, filepath.Join(f.root, "tickets")); got != store {
		t.Errorf("a caller with no token changed the store:\nbefore:\n%s\nafter:\n%s", store, got)
	}

	// The owner, given the token the page asked for.
	b.connect(f.url, "alice-token")
	b.pin("alpha", "beta")

	// Both tickets under the bare ID are listed, each opening its own.
	b.search("same-c001")
	b.lists("alpha/same-c001", "beta/same-c001")
	b.openRow("beta/same-c001")
	detail := b.reads("beta/same-c001")
	wantText(t, "beta's detail", detail, "Beta namesake", "Beta's own text.", "Open")
	wantNoText(t, "beta's detail", detail, "Alpha")
	b.wantRelated(map[string][]string{"Parent epic": {"_root/plan-e001 Open"}})

	b.openRow("alpha/same-c001")
	detail = b.reads("alpha/same-c001")
	wantText(t, "alpha's detail", detail, "Alpha namesake", "Alpha's own text.", "Alpha's criterion.", "Ready", "Blocked")
	wantNoText(t, "alpha's detail", detail, "Beta namesake", "Beta's own text")
	b.wantRelated(map[string][]string{
		"Parent epic":            {"_root/plan-e001 Open"},
		"Blocking dependencies":  {"beta/gate-d001 Open"},
		"Satisfied dependencies": {"alpha/gate-d001 Done"},
	})
	history := b.text("#detail .history")
	newer, older, created := strings.Index(history, "Alpha's newer note"), strings.Index(history, "Alpha's older note"), strings.Index(history, "Created")
	if newer < 0 || older < newer || created < older {
		t.Errorf("history is not the notes and the creation, newest first:\n%s", history)
	}

	// The Root epic lists its members in both projects, and only its own. Its
	// status is the one they give it, not the backlog it was filed in.
	b.click("#detail aside .record-title a", "Root plan")
	detail = b.reads("_root/plan-e001")
	wantText(t, "the Root epic's detail", detail, "Root plan", "Spans both projects.", "Open")
	b.wantRelated(map[string][]string{"Members": {"alpha/same-c001 Ready", "beta/same-c001 Open"}})
	b.click("#detail aside .record-title a", "Beta namesake")
	wantText(t, "the member's detail", b.reads("beta/same-c001"), "Beta's own text.")

	// The workspace search tells the same two apart.
	b.click("#search", "")
	b.fill("#workspace-search", "same-c001")
	b.shows("#ticket-results", "alpha/same-c001", "beta/same-c001")
	b.click("#ticket-results .record-title a", "Alpha namesake")
	wantText(t, "the search result's detail", b.reads("alpha/same-c001"), "Alpha's own text.")

	// A configured client that is not the owner reads and edits alike.
	b.connect(f.url, "bob-token")
	b.search("alpha/same-c001")
	b.lists("alpha/same-c001")
	b.openRow("alpha/same-c001")
	b.click(`#detail button[aria-label="Edit ticket"]`, "")
	b.fill("#editor [name=title]", "Alpha retitled")
	b.click("#editor button", "Save changes")
	b.shows("#detail h2", "Alpha retitled")
	for ns, want := range map[string]string{"alpha": "Alpha retitled", "beta": "Beta namesake"} {
		if tk, err := f.store(ns).Get("same-c001"); err != nil || tk.Title != want {
			t.Errorf("%s/same-c001 is %+v, %v, want title %q", ns, tk, err, want)
		}
	}
}

// shownTicket is what the MCP client reads of a ticket.
type shownTicket struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Status       string    `json:"status"`
	Priority     int       `json:"priority"`
	Parent       string    `json:"parent"`
	Deps         []string  `json:"deps"`
	Description  string    `json:"description"`
	Acceptance   string    `json:"acceptance_criteria"`
	Updated      time.Time `json:"updated"`
	Precondition string    `json:"precondition"`
}

func TestHostedWebGrooming(t *testing.T) {
	f := newHostedFixture(t)
	b := newBrowser(t)
	f.seed(project.RootNamespace, &ticket.Ticket{ID: "plan-e001", Title: "Root plan", Type: ticket.TypeEpic, Status: ticket.StatusBacklog})
	f.seed("beta", &ticket.Ticket{ID: "plan-e001", Title: "Beta plan", Type: ticket.TypeEpic, Status: ticket.StatusBacklog})
	for _, ns := range []string{"alpha", "beta"} {
		f.seed(ns, &ticket.Ticket{ID: "gate-d001", Title: "The gate in " + ns})
	}
	dir := checkout(t, "bob alpha")
	bob := f.client("bob-token", map[string]string{"alpha": dir}, project.Config{})
	agent, _ := adapterSession(t, bob, dir)
	mcpShow := func(id string) (shown shownTicket) {
		t.Helper()
		toolObject(t, agent, "ticket_show", map[string]any{"id": id}, &shown)
		return shown
	}

	b.connect(f.url, "alice-token")
	b.pin("alpha", "beta")
	b.visit("Tickets")
	b.click("#new-ticket", "")
	b.fill("#editor [name=title]", "Filed in the browser")
	b.choose("#editor [name=project]", "beta")
	b.fill("#editor [name=description]", "Why it is wanted.")
	b.click("#editor button", "Create ticket")
	b.shows("#detail h2", "Filed in the browser")
	var id string
	b.eval("location.hash.replace('#tickets/', '')", &id)
	if !strings.HasPrefix(id, "beta/") {
		t.Fatalf("the ticket created in beta opened as %q", id)
	}
	wantText(t, "the new ticket's detail", b.reads(id), "Backlog", "P2", "Why it is wanted.")

	b.click(`#detail button[aria-label="Edit ticket"]`, "")
	b.fill("#editor [name=acceptance]", "- It works.\n  test: Try it.\n- It is quick.")
	b.choose("#editor [name=priority]", "1")
	b.choose("#editor [name=parent]", "_root/plan-e001")
	b.fill("#dependency", "alpha/gate-d001")
	b.click("#editor [data-pick]", "Add")
	b.shows("#editor .dep-list", "alpha/gate-d001")
	b.click("#editor button", "Save changes")
	b.shows("#detail [data-section=Acceptance]", "It works.", "Try it.", "It is quick.")
	wantText(t, "the edited ticket's detail", b.reads(id), "Backlog", "P1")
	relations := map[string][]string{"Parent epic": {"_root/plan-e001 Backlog"}, "Blocking dependencies": {"alpha/gate-d001 Ready"}}
	b.wantRelated(relations)
	// The page names the revision it shows in the marks it keeps of what the
	// operator has reviewed.
	var shown string
	b.eval("find('#detail [data-action=groom]')[0].dataset.value", &shown)
	if want := "grooming|" + id + "|" + mcpShow(id).Precondition; shown != want {
		t.Errorf("the page shows revision %q, want MCP's %q", shown, want)
	}

	b.click("#detail button", "Mark ready")
	b.shows("#detail .metadata", "Ready")
	b.reads(id)
	b.wantRelated(relations)
	fromMCP := mcpShow(id)
	var reviewed []string
	b.eval("JSON.parse(localStorage.getItem('weaver.' + location.origin + '.groomed'))", &reviewed)
	if want := "grooming|" + id + "|" + fromMCP.Precondition; !slices.Contains(reviewed, want) {
		t.Errorf("the page marked %q ready, want MCP's revision %q", reviewed, want)
	}
	if fromMCP.ID != id || fromMCP.Title != "Filed in the browser" || fromMCP.Status != "ready" || fromMCP.Priority != 1 ||
		fromMCP.Parent != "_root/plan-e001" || !slices.Equal(fromMCP.Deps, []string{"alpha/gate-d001"}) ||
		fromMCP.Description != "Why it is wanted." || fromMCP.Acceptance != "- It works.\n  test: Try it.\n- It is quick." {
		t.Errorf("ticket_show has %+v", fromMCP)
	}
	bare := strings.TrimPrefix(id, "beta/")
	cliShow := func() (row shownTicket) {
		t.Helper()
		out := ok(t, bob, dir, "--project", "beta", "query", `.id == "`+bare+`"`)
		if err := json.Unmarshal([]byte(out), &row); err != nil {
			t.Fatalf("tk query: %v\n%s", err, out)
		}
		return row
	}
	if row := cliShow(); row.Title != fromMCP.Title || row.Status != fromMCP.Status || row.Priority != fromMCP.Priority || row.Parent != fromMCP.Parent ||
		!slices.Equal(row.Deps, fromMCP.Deps) || !row.Updated.Equal(fromMCP.Updated) {
		t.Errorf("tk query has %+v, ticket_show %+v", row, fromMCP)
	}
	wantText(t, "tk show", ok(t, bob, dir, "show", id), "Filed in the browser", "Why it is wanted.", "- It works.", "alpha/gate-d001")

	// An agent edits the ticket while the operator has it open: the save is
	// refused, both values are on screen, and the store keeps the agent's.
	b.click(`#detail button[aria-label="Edit ticket"]`, "")
	b.fill("#editor [name=title]", "Titled by the operator")
	b.choose("#editor [name=priority]", "0")
	toolResultOK(t, agent, "ticket_edit", map[string]any{"id": id, "precondition": fromMCP.Precondition, "title": "Titled by the agent", "description": "The agent's reason."})
	agents := mcpShow(id)
	b.click("#editor button", "Save changes")
	b.shows("#reconcile", "Another editor changed this ticket", "Your draft", "Titled by the operator", "Latest", "Titled by the agent")
	if got := mcpShow(id); got.Precondition != agents.Precondition || got.Title != "Titled by the agent" || got.Priority != 1 {
		t.Errorf("the refused save left %+v, want the agent's %+v", got, agents)
	}
	// Nothing is merged until the operator has chosen.
	b.click("#reconcile button", "Review merged draft")
	b.shows("#editor .form-error", "Choose a value for Title.")
	b.click("#reconcile input[value=current]", "")
	b.click("#reconcile button", "Review merged draft")
	b.gone("#reconcile h3")
	if title, description := b.value("#editor [name=title]"), b.value("#editor [name=description]"); title != "Titled by the agent" || description != "The agent's reason." {
		t.Errorf("the merged draft has title %q and description %q, want the agent's", title, description)
	}
	if got := mcpShow(id); got.Precondition != agents.Precondition {
		t.Errorf("reviewing the merge wrote %+v", got)
	}
	b.click("#editor button", "Save changes")
	b.shows("#detail .metadata", "P0")
	wantText(t, "the merged ticket's detail", b.reads(id), "Titled by the agent", "The agent's reason.", "Ready")
	b.wantRelated(relations)
	if got := mcpShow(id); got.Title != "Titled by the agent" || got.Description != "The agent's reason." || got.Priority != 0 || got.Status != "ready" ||
		got.Parent != "_root/plan-e001" || !slices.Equal(got.Deps, []string{"alpha/gate-d001"}) {
		t.Errorf("the merge left %+v", got)
	}
}

func TestHostedWebUnavailable(t *testing.T) {
	f := newHostedFixture(t)
	b := newBrowser(t)
	f.seed("alpha", &ticket.Ticket{ID: "saved-c001", Title: "First title", Status: ticket.StatusOpen})
	dir := t.TempDir()
	bob := f.client("bob-token", nil, project.Config{})
	address := strings.TrimPrefix(f.url, "http://")
	disconnect := func() {
		f.stop()
		f.stop = func() {}
	}
	const (
		partial = "Partial data"
		lost    = "Could not reach"
		noMatch = "No matching tickets"
	)

	// The page came, and the service went before it could read anything.
	b.open(f.url + "/")
	b.shows("#connect", "Connect to Ticket")
	disconnect()
	b.fill("#access-token", "alice-token")
	b.click("#connect button[type=submit]", "Connect")
	wantNoText(t, "a first read with no service", b.shows("#page", "Ticket unavailable", lost), "No tickets", "No matching", "Inbox clear")
	f.start(address)
	b.click("#page button", "Retry")
	b.shows("#stamp", "Tickets read")
	b.pin("alpha")

	// Read in full, with nothing to show.
	b.search("absent")
	b.shows("#results", noMatch)
	if notice := b.text("#notice"); notice != "" {
		t.Errorf("a full read shows the notice %q", notice)
	}

	// Read in part: nothing matches, which is not known to be nothing.
	broken := filepath.Join(f.root, "tickets", "alpha", "broken-c002.md")
	if err := os.WriteFile(broken, []byte("---\nid: [broken-c002\n---\n# Absent\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b.click("#refresh", "")
	b.shows("#notice", partial)
	wantNoText(t, "the notice of a partial read", b.text("#notice"), lost)
	wantNoText(t, "an empty partial view", b.shows("#results", "No matches in this partial view"), noMatch)
	b.click("#notice summary", partial)
	b.shows("#notice", "broken-c002")
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	b.click("#refresh", "")
	b.gone("#notice")
	b.shows("#results", noMatch)

	// Not read at all: the page says so and keeps the last reading.
	b.search("saved-c001")
	b.lists("alpha/saved-c001")
	b.openRow("alpha/saved-c001")
	b.click(`#detail button[aria-label="Edit ticket"]`, "")
	b.fill("#editor [name=title]", "Typed while away")
	disconnect()
	before := treeDigest(t, filepath.Join(f.root, "tickets"))
	b.click("#editor button", "Save changes")
	b.shows("#editor .form-error", lost)
	if got := b.value("#editor [name=title]"); got != "Typed while away" {
		t.Errorf("the failed save left %q in the form", got)
	}
	if got := treeDigest(t, filepath.Join(f.root, "tickets")); got != before {
		t.Errorf("a save with no service changed the store:\nbefore:\n%s\nafter:\n%s", before, got)
	}

	// Another client commits a change before the page reconnects. The save is
	// tried again, and refused for the version now in the store.
	f.start(address)
	ok(t, bob, dir, "--project", "alpha", "edit", "saved-c001", "--title", "Second title")
	b.click("#editor button", "Save changes")
	b.shows("#reconcile", "Another editor changed this ticket", "Typed while away", "Second title")
	b.click("#editor button", "Cancel")

	disconnect()
	b.click("#refresh", "")
	notice := b.shows("#notice", lost, "Showing the last successful read.")
	wantNoText(t, "the notice of a lost connection", notice, partial)
	wantNoText(t, "the page behind a lost connection", b.text("#page"), "No matching", "No matches")
	f.start(address)
	ok(t, bob, dir, "--project", "alpha", "edit", "saved-c001", "--title", "Third title")
	b.click("#notice button", "Retry")
	b.gone("#notice")
	b.shows("#detail h2", "Third title")
	wantNoText(t, "the detail after reconnecting", b.reads("alpha/saved-c001"), "First title", "Second title", "Typed while away")
}

// A refresh that finishes redraws the page behind an open dialog and leaves the
// dialog and what was typed in it alone.
func TestHostedWebRefreshKeepsDialog(t *testing.T) {
	f := newHostedFixture(t)
	f.seed("alpha", &ticket.Ticket{ID: "plan-e001", Title: "First title", Type: ticket.TypeEpic, Status: ticket.StatusBacklog})
	f.seed("alpha", &ticket.Ticket{ID: "idea-c002", Title: "An idea", Status: ticket.StatusBacklog, Body: "\n## Acceptance Criteria\n\n- It works.\n"})
	loom := filepath.Join(t.TempDir(), "loom")
	if err := os.WriteFile(loom, []byte(`#!/bin/sh
case "$1 $2" in
"knowledge list") echo '{"state":"empty","complete":true,"items":[]}' ;;
*) echo '{"state":"ok","sessions":[{"agent":"claude","session_id":"s-1","project":"alpha","title":"Session of the plan"}]}' ;;
esac
`), 0o700); err != nil {
		t.Fatal(err)
	}
	shuttle := newShuttle(t, map[string]string{
		"/v2/observers":                     `"observers":[{"id":"ops/nightly","domain":"ops","observer":"nightly"}]`,
		"/v2/observers/ops/nightly/entries": `"observer":"ops/nightly","revision":1,"entries":[{"kind":"question","id":"ops/nightly/quiet","question":"Is it quiet?","state":"open"}]`,
	})
	f.options = []server.Option{server.WithShuttle(shuttle.URL), server.WithLoom(loom)}
	f.restart()
	front := newFront(t, f)
	b := newBrowser(t)
	dir, bob := t.TempDir(), f.client("bob-token", nil, project.Config{})
	const (
		id        = "alpha/plan-e001"
		dashboard = "/api/dashboard"
		edit      = `#detail button[aria-label="Edit ticket"]`
		title     = "#editor [name=title]"
	)
	retitle := func(to string) {
		t.Helper()
		ok(t, bob, dir, "--project", "alpha", "edit", "plan-e001", "--title", to)
	}
	keeps := func(field, want string) {
		t.Helper()
		if got := b.value(field); got != want {
			t.Fatalf("the refresh left %q in %s, want %q", got, field, want)
		}
	}
	// closed waits for the dialog to go, and for the event that says so, which
	// comes with the next frame and would reach the next dialog's listeners.
	closed := func() {
		t.Helper()
		b.gone("dialog")
		var framed bool
		b.eval("new Promise(resolve => requestAnimationFrame(() => resolve(true)))", &framed)
	}
	// settled waits for Shuttle's answer to the last refresh. The notice it
	// brings moves the list down, from under a click.
	settled := func() {
		t.Helper()
		b.shows("#notice", "Shuttle partial")
	}
	// during opens a dialog and types in it with a refresh in flight, then lets
	// the refresh finish.
	during := func(act func()) {
		t.Helper()
		release := front.hold(dashboard)
		b.click("#refresh", "")
		b.refreshing = true
		act()
		b.refreshing = false
		release()
	}

	b.connect(front.URL, "alice-token")
	b.pin("alpha")
	b.connectShuttle(shuttleToken)
	settled()
	b.visit("Tickets")
	b.openRow(id)

	// The editor outlives a refresh that brings in another client's edit, and
	// saving is still held to the revision it was opened with.
	release := shuttle.hold("/v2/service")
	during(func() {
		b.click(edit, "")
		b.fill(title, "Titled by the operator")
		retitle("Titled by the agent")
	})
	b.shows("#detail h2", "Titled by the agent")
	keeps(title, "Titled by the operator")
	b.click("#editor button", "Save changes")
	b.shows("#reconcile", "Another editor changed this ticket", "Titled by the operator", "Titled by the agent")
	if tk, err := f.store("alpha").Get("plan-e001"); err != nil || tk.Title != "Titled by the agent" {
		t.Errorf("the refused save left %+v, %v", tk, err)
	}
	// Shuttle answers after the tickets are read, and the page behind the
	// editor shows it.
	b.reads(id)
	release()
	b.shows("#detail", "Run history")
	keeps(title, "Titled by the operator")
	b.click("#editor button", "Cancel")
	closed()

	// Settings says so when the refresh cuts short its read of the notebooks.
	release = shuttle.hold("/v2/observers")
	during(func() {
		b.click("#settings", "")
		b.shows("#notebook-projects", "Reading notebooks")
		b.fill("#token", "typed")
		retitle("Retitled for #token")
	})
	b.shows("#detail h2", "Retitled for #token")
	b.shows("#notebook-projects", "Shuttle was refreshed")
	keeps("#token", "typed")
	release()
	b.click("#preferences button", "Cancel")
	closed()
	b.shows("#detail", "Run history")

	// Notebooks assigned to projects are saved for the host they were read
	// from, which the page does not know again until Shuttle answers.
	const notebook = "#notebook-projects select"
	release = shuttle.hold("/v2/service")
	during(func() {
		b.click("#settings", "")
		b.choose(notebook, "alpha")
		retitle("Retitled for notebooks")
	})
	b.shows("#detail h2", "Retitled for notebooks")
	keeps(notebook, "alpha")
	b.click("#preferences button[type=submit]", "Save settings")
	closed()
	var assigned map[string]string
	b.eval("JSON.parse(localStorage.getItem('weaver.' + location.origin + '.notebookProjects.h-studio')) ?? {}", &assigned)
	if assigned["ops/nightly"] != "alpha" {
		t.Errorf("the assignments saved are %v, want ops/nightly in alpha", assigned)
	}
	release()
	b.shows("#detail", "Run history")
	b.click("#settings", "")
	b.shows("#notebook-projects", "ops/nightly")
	keeps(notebook, "alpha")
	b.click("#preferences button", "Cancel")
	closed()

	for _, d := range []struct{ open, name, field string }{
		{"#detail [data-action=pad-edit]", "", "#pad-editor [name=comment]"},
		{"#rail button", "New group", "#group-form [name=name]"},
		{"#search", "", "#workspace-search"},
	} {
		now := "Retitled for " + d.field
		during(func() {
			b.click(d.open, d.name)
			b.fill(d.field, "plan")
			retitle(now)
		})
		b.shows("#detail h2", now)
		keeps(d.field, "plan")
		if d.field == "#workspace-search" {
			// What it has found is from the new read too.
			b.shows("#ticket-results", now)
			b.shows("#session-results", "Session of the plan")
		}
		b.click("dialog [data-action=close][aria-label=Close]", "")
		closed()
		settled()
	}

	// New ticket waits for a refresh to finish, and can be open when an edit
	// made from the page starts one.
	b.visit("Tickets")
	b.openRow("alpha/idea-c002")
	release = front.hold("/api/ticket_edit")
	b.click("#detail button", "Mark ready")
	b.click("#new-ticket", "")
	b.fill(title, "Typed in a new ticket")
	release()
	b.shows("#detail .metadata", "Ready")
	keeps(title, "Typed in a new ticket")

	// Leaving the page closes the dialog, and so does a link to the same page.
	var left bool
	b.eval("(history.back(), true)", &left)
	closed()
	settled()
	b.visit("Tickets")
	b.openRow(id)
	b.click("#search", "")
	b.fill("#workspace-search", id)
	b.click("#ticket-results .record-title a", "")
	closed()
	b.reads(id)

	// The address of Manage projects opens it once the tickets are read, unless
	// Settings is already in use.
	release = front.hold(dashboard)
	b.open(front.URL + "/#projects/manage")
	b.shows("#page", "Loading Weaver")
	b.refreshing = true
	b.click("#settings", "")
	b.fill("#token", "typed")
	b.refreshing = false
	release()
	b.shows("#page h1", "Projects")
	keeps("#token", "typed")
	b.click("#preferences button", "Cancel")
	b.click("#page button", "Manage projects")
	b.shows("dialog", "Manage projects")
	b.click("dialog button", "Done")
	closed()
	settled()

	// A refused token still closes the editor.
	b.visit("Tickets")
	b.openRow(id)
	during(func() {
		b.click(edit, "")
		b.fill(title, "Typed before the refusal")
		front.answer(http.StatusUnauthorized)
	})
	b.shows("#connect", "Check your token")
	closed()
}

// The header names the running release and how long ago it went live, apart from
// when the tickets were read, and keeps every control in reach at each width the
// layout changes at.
func TestHostedWebRelease(t *testing.T) {
	f := newHostedFixture(t)
	b := newBrowser(t)
	b.connect(f.url, "alice-token")
	wantNoText(t, "a local build's header", b.shows("#stamp", "Not a release", "Tickets read"), "updated", "test")

	reads := func(tag string, liveAt *time.Time, wants ...string) string {
		t.Helper()
		f.stop()
		f.options = []server.Option{server.WithRelease(func() *server.Release { return &server.Release{Tag: tag, LiveAt: liveAt} })}
		f.start(strings.TrimPrefix(f.url, "http://"))
		b.click("#refresh", "")
		return b.shows("#stamp", append(wants, "Tickets read")...)
	}
	ago := func(d time.Duration) *time.Time {
		at := time.Now().Add(-d)
		return &at
	}
	wantNoText(t, "the header of a release with no known age", reads("v8.17.0", nil, "v8.17.0"), "updated")
	reads("v8.18.0", ago(0), "v8.18.0 · updated just now")
	reads("v8.18.0", ago(3*24*time.Hour), "v8.18.0 · updated 3 days ago")
	reads("v10.20.30", ago(365*24*time.Hour), "v10.20.30 · updated 365 days ago")

	for _, width := range []int{390, 430, 431, 600, 601, 720, 721, 1000, 1001, 1110, 1111, 1260, 1261} {
		b.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 800, "deviceScaleFactor": 1, "mobile": false}, nil)
		var faults []string
		// The default sans of a Linux runner can be far wider than any font the
		// page gets on a phone or a Mac; Liberation Sans is close to theirs.
		b.eval(`(() => {
			document.documentElement.style.setProperty('--font-sans', '-apple-system, "Liberation Sans", sans-serif')
			const read = document.querySelector('#stamp > span')
			read.lastChild.textContent = ' Dec 28, 12:28 PM'
			const faults = []
			const header = document.querySelector('header').getBoundingClientRect()
			const release = document.querySelector('#stamp b')
			const parts = ['.brand', '#toggle', '#search', '#stamp b', '#stamp > span', '#refresh', '#new-ticket', '#settings']
				.map(name => ({name, e: document.querySelector(name), box: document.querySelector(name).getBoundingClientRect()}))
			for (const {name, e, box} of parts) {
				if (box.left < 0 || box.right > innerWidth || box.top < header.top || box.bottom > header.bottom) faults.push(name + ' is outside the header')
				if (!e.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2))) faults.push(name + ' is covered')
			}
			parts.forEach((a, i) => parts.slice(i + 1).forEach(b => {
				if (a.box.left < b.box.right && b.box.left < a.box.right && a.box.top < b.box.bottom && b.box.top < a.box.bottom) faults.push(a.name + ' overlaps ' + b.name)
			}))
			if (release.scrollWidth > release.clientWidth) faults.push('the release is cut short')
			if (!read.innerText.includes('Tickets read')) faults.push('the read time is not named')
			if (innerWidth <= 600 && Math.abs(release.getBoundingClientRect().top - read.getBoundingClientRect().top) > 2) faults.push('the status takes two lines')
			if (document.documentElement.scrollWidth > innerWidth) faults.push('the page scrolls sideways')
			return faults
		})()`, &faults)
		if len(faults) > 0 {
			t.Errorf("header at %dpx: %s", width, strings.Join(faults, "; "))
		}
	}
}

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	ticketmcp "github.com/EnderRealm/ticket/v8/internal/mcp"
	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The kind an /api error body carries, so a client branches on a word rather
// than on the message.
const (
	kindUnauthenticated      = "unauthenticated"
	kindBadRequest           = "bad_request"
	kindUnknownOperation     = "unknown_operation"
	kindNotServed            = "not_served"
	kindNotFound             = "not_found"
	kindUnreadable           = "unreadable"
	kindSnapshotChanged      = "snapshot_changed"
	kindPreconditionConflict = "precondition_conflict"
	kindActionConflict       = "action_conflict"
	kindClaimConflict        = "claim_conflict"
	kindConflict             = "conflict"
	kindCriteriaChanged      = "criteria_changed"
	kindTransitionRefused    = "transition_not_permitted"
	kindRefused              = "refused"
	kindUnavailable          = "unavailable"
	kindInternal             = "internal"
)

// notServed names the tools /api does not dispatch, with why. Each runs
// verification commands on the server host, in a checkout there: a client
// runs tk verify where its code is and posts the result to
// /api/verification_reports instead.
var notServed = map[string]string{
	"ticket_verify":        "ticket_verify runs commands on the server host; run tk verify where the code is and POST the report to /api/verification_reports",
	"ticket_verify_status": "ticket_verify_status reads jobs ticket_verify started on the server host, which /api does not serve",
	"ticket_verify_cancel": "ticket_verify_cancel stops jobs ticket_verify started on the server host, which /api does not serve",
}

// eventPoll is how often an event stream rechecks the graph for a write made
// outside the service. A write through /api wakes every stream at once.
var eventPoll = time.Second

type errorJSON struct {
	Error string `json:"error"`
	Kind  string `json:"kind"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		log.Printf("server: encode response: %v", err)
		status, data = http.StatusInternalServerError, []byte(`{"error":"encode response","kind":"`+kindInternal+`"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(append(data, '\n'))
}

func writeError(w http.ResponseWriter, status int, kind, msg string) {
	writeJSON(w, status, errorJSON{Error: msg, Kind: kind})
}

// notFound matches the store's own wording for an ID that names no ticket, at
// the end of the message, so a refusal that merely mentions a missing ticket
// on the way to something else — a parent that does not resolve — is not read
// as the ticket asked for being absent.
var notFound = regexp.MustCompile(`ticket \S+ not found( in any project)?$`)

// classify maps a tool's refusal onto an HTTP status and kind by the stable
// texts the tools and the store already use.
func classify(text string) (int, string) {
	switch {
	case strings.HasPrefix(text, ticketmcp.SnapshotChangedPrefix):
		return http.StatusConflict, kindSnapshotChanged
	case strings.HasPrefix(text, ticketmcp.PreconditionConflictPrefix):
		return http.StatusConflict, kindPreconditionConflict
	case strings.HasPrefix(text, ticketmcp.ActionConflictPrefix):
		return http.StatusConflict, kindActionConflict
	case strings.HasPrefix(text, ticket.ClaimConflictPrefix):
		return http.StatusConflict, kindClaimConflict
	case strings.Contains(text, ticket.ErrConflict.Error()):
		return http.StatusConflict, kindConflict
	case strings.HasPrefix(text, ticketmcp.TransitionRefusedPrefix):
		return http.StatusUnprocessableEntity, kindTransitionRefused
	case strings.HasPrefix(text, ticketmcp.UnreadablePrefix), strings.Contains(text, ticket.UnreadableTicketText):
		return http.StatusUnprocessableEntity, kindUnreadable
	case notFound.MatchString(text):
		return http.StatusNotFound, kindNotFound
	}
	return http.StatusUnprocessableEntity, kindRefused
}

// hub wakes every event stream after a write through /api, so a subscriber
// hears of it without waiting for the next poll.
type hub struct {
	mu sync.Mutex
	ch chan struct{}
}

func (h *hub) wait() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ch == nil {
		h.ch = make(chan struct{})
	}
	return h.ch
}

func (h *hub) wake() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ch != nil {
		close(h.ch)
		h.ch = nil
	}
}

// api is the /api surface. The ticket operations are the MCP tools, reached
// in-process through one client session per caller, named after the caller,
// so a response is the tool's own and a write is attributed to the caller the
// way every MCP write is attributed to its client.
type api struct {
	shuttleOrigin string
	loomBin       string
	loomSlots     chan struct{}
	version       string
	liveRelease   func() *Release
	release       *Release
	live          *ticket.Live
	root          string
	server        *ticketmcp.Server
	tools         map[string]bool
	hub           hub
	// maintenance reports the machine's sync and journal loops; nil reports
	// none.
	maintenance func() MaintenanceStatus
	// mcpIdleTimeout is mcpSessionTimeout, but for a test's shorter one.
	mcpIdleTimeout time.Duration

	ctx    context.Context
	cancel context.CancelFunc
	// streams ends every event stream; a graceful stop cancels it first, since
	// a stream never finishes on its own and would hold the stop open.
	streams     context.Context
	stopStreams context.CancelFunc

	mu       sync.Mutex
	sessions map[string]*mcp.ClientSession
}

func newAPI(live *ticket.Live, root string) (*api, error) {
	ctx, cancel := context.WithCancel(context.Background())
	a := &api{
		live:           live,
		root:           root,
		server:         ticketmcp.NewServer(live.Store(), "", root),
		tools:          map[string]bool{},
		mcpIdleTimeout: mcpSessionTimeout,
		ctx:            ctx,
		cancel:         cancel,
		sessions:       map[string]*mcp.ClientSession{},
	}
	a.streams, a.stopStreams = context.WithCancel(context.Background())
	st, ct := mcp.NewInMemoryTransports()
	if _, err := a.server.Connect(ctx, st, nil); err != nil {
		a.close()
		return nil, err
	}
	s, err := mcp.NewClient(&mcp.Implementation{Name: "tk-server", Version: "api"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		a.close()
		return nil, err
	}
	defer s.Close()
	list, err := s.ListTools(ctx, nil)
	if err != nil {
		a.close()
		return nil, err
	}
	for _, t := range list.Tools {
		if _, skip := notServed[t.Name]; !skip {
			a.tools[t.Name] = true
		}
	}
	return a, nil
}

func (a *api) close() {
	a.mu.Lock()
	for _, s := range a.sessions {
		s.Close()
	}
	a.sessions = nil
	a.mu.Unlock()
	a.stopStreams()
	a.cancel()
	a.server.Shutdown()
}

// session is the caller's MCP client session, opened on first use. Its
// client name is the caller's, which is the source every tool attributes a
// write to when no source argument is passed. Only a delegate may pass one,
// which admitArgs prefixes with the caller's name.
func (a *api) session(name string) (*mcp.ClientSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessions == nil {
		return nil, errors.New("server stopping")
	}
	if s, ok := a.sessions[name]; ok {
		return s, nil
	}
	st, ct := mcp.NewInMemoryTransports()
	if _, err := a.server.Connect(a.ctx, st, nil); err != nil {
		return nil, err
	}
	s, err := mcp.NewClient(&mcp.Implementation{Name: name, Version: "api"}, nil).Connect(a.ctx, ct, nil)
	if err != nil {
		return nil, err
	}
	a.sessions[name] = s
	return s, nil
}

func (a *api) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/dashboard", a.dashboard)
	mux.HandleFunc("POST /api/loom/{resource}", a.loom)
	mux.HandleFunc("POST /api/loom/knowledge/{operation}", a.loom)
	mux.HandleFunc("GET /api/shuttle/{resource...}", a.shuttle)
	mux.HandleFunc("POST /api/shuttle/{resource...}", a.shuttle)
	mux.HandleFunc("GET /api/status", a.status)
	mux.HandleFunc("GET /api/graph", a.graph)
	mux.HandleFunc("GET /api/audit", a.audit)
	mux.HandleFunc("GET /api/events", a.events)
	mux.HandleFunc("POST /api/verification_reports", a.verificationReport)
	mux.HandleFunc("POST /api/{tool}", a.call)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, kindUnknownOperation, fmt.Sprintf("no operation %s %s", r.Method, r.URL.Path))
	})
}

// admitArgs is why a call through /api or /mcp may not carry one of args, or
// "": `source` is refused, since the caller is the source, unless the caller is
// a delegate, whose `source` is rewritten in args to the sub-source it is
// recorded as; `repo` is refused, since it names a checkout on the server host.
func admitArgs(caller Caller, args map[string]json.RawMessage) string {
	if raw, ok := args["source"]; ok {
		source, refusal := caller.source(raw)
		if refusal != "" {
			return refusal
		}
		args["source"], _ = json.Marshal(source)
	}
	if _, ok := args["repo"]; ok {
		return "repo names a checkout on the server host; name the destination with project"
	}
	return ""
}

// call dispatches POST /api/<tool> to the MCP tool of that name, the body
// being its arguments, as admitArgs admits them.
func (a *api) call(w http.ResponseWriter, r *http.Request) {
	caller, _ := CallerFrom(r.Context())
	name := r.PathValue("tool")
	if why, ok := notServed[name]; ok {
		writeError(w, http.StatusNotFound, kindNotServed, why)
		return
	}
	if !a.tools[name] {
		writeError(w, http.StatusNotFound, kindUnknownOperation, fmt.Sprintf("no operation %s", name))
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, kindBadRequest, fmt.Sprintf("read body: %v", err))
		return
	}
	args := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &args); err != nil {
			writeError(w, http.StatusBadRequest, kindBadRequest, fmt.Sprintf("the body is the tool's arguments as one JSON object: %v", err))
			return
		}
		if args == nil {
			args = map[string]json.RawMessage{}
		}
	}
	if why := admitArgs(caller, args); why != "" {
		writeError(w, http.StatusBadRequest, kindBadRequest, why)
		return
	}
	// The graph is read first so an unreadable store answers 503 here rather
	// than reaching the caller as the tool's own refusal; the tools then read
	// the same held graph.
	if _, ok := a.snapshot(w); !ok {
		return
	}
	s, err := a.session(caller.Name)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, kindUnavailable, err.Error())
		return
	}
	res, err := s.CallTool(r.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	// A refused or read-only call leaves the revision as it was, and a stream
	// sends nothing for an unchanged revision.
	a.hub.wake()
	if err != nil {
		// A call that never reached its tool because the request or the
		// server went away is an outage; anything else is the arguments.
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, mcp.ErrConnectionClosed) || a.ctx.Err() != nil {
			writeError(w, http.StatusServiceUnavailable, kindUnavailable, err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, kindBadRequest, err.Error())
		return
	}
	text := ""
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			text = tc.Text
		}
	}
	if res.IsError {
		status, kind := classify(text)
		log.Printf("server: %s %s: %d %s", caller.Name, name, status, kind)
		writeError(w, status, kind, text)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(text + "\n"))
}

// snapshot is the live graph, or a 503 written for the caller when the store
// cannot be read.
func (a *api) snapshot(w http.ResponseWriter) (*ticket.Snapshot, bool) {
	snap, err := a.live.Snapshot()
	if err != nil {
		log.Printf("server: read graph: %v", err)
		writeError(w, http.StatusServiceUnavailable, kindUnavailable, fmt.Sprintf("read the ticket graph: %v", err))
		return nil, false
	}
	return snap, true
}

type statusJSON struct {
	Snapshot    string             `json:"snapshot"`
	Complete    bool               `json:"complete"`
	Namespaces  []string           `json:"namespaces"`
	Diagnostics []string           `json:"diagnostics,omitempty"`
	Caller      string             `json:"caller"`
	Owner       bool               `json:"owner"`
	Maintenance *MaintenanceStatus `json:"maintenance,omitempty"`
}

func (a *api) status(w http.ResponseWriter, r *http.Request) {
	caller, _ := CallerFrom(r.Context())
	snap, ok := a.snapshot(w)
	if !ok {
		return
	}
	out := statusJSON{
		Snapshot:    snap.Revision(),
		Complete:    snap.Complete,
		Namespaces:  nonNil(snap.Namespaces()),
		Diagnostics: snap.Diagnostics(),
		Caller:      caller.Name,
		Owner:       caller.Owner,
	}
	if a.maintenance != nil {
		m := a.maintenance()
		out.Maintenance = &m
	}
	writeJSON(w, http.StatusOK, out)
}

// graphJSON is the whole graph off one reading. snapshot is the revision
// token ticket_list carries under the same name, and each row is a
// ticket_list row: the qualified ID, the derived status, parent, deps, links
// and claim among them. With ?full=true each row is the ticket as ticket_show
// returns it with every note instead, off the same reading, plus the ticket's
// file. Parent is the qualified ID ?parent resolved to on that reading, when
// one was asked for. CrossProjectParents and Skips are what the reading was
// built under and what it could not read, which with the full rows is what
// ticket.SnapshotFromGraph rebuilds the snapshot from; its decoder holds the
// same keys.
type graphJSON struct {
	Snapshot            string            `json:"snapshot"`
	Complete            bool              `json:"complete"`
	Namespaces          []string          `json:"namespaces"`
	Diagnostics         []string          `json:"diagnostics,omitempty"`
	CrossProjectParents bool              `json:"cross_project_parents"`
	Skips               []ticket.FileSkip `json:"skips"`
	Parent              string            `json:"parent,omitempty"`
	Tickets             []json.Marshaler  `json:"tickets"`
}

func (a *api) graph(w http.ResponseWriter, r *http.Request) {
	full := false
	if v := r.URL.Query().Get("full"); v != "" {
		var err error
		if full, err = strconv.ParseBool(v); err != nil {
			writeError(w, http.StatusBadRequest, kindBadRequest, fmt.Sprintf("full %q is not true or false", v))
			return
		}
	}
	snap, ok := a.snapshot(w)
	if !ok {
		return
	}
	out := graphJSON{
		Snapshot:            snap.Revision(),
		Complete:            snap.Complete,
		Namespaces:          nonNil(snap.Namespaces()),
		Diagnostics:         snap.Diagnostics(),
		CrossProjectParents: snap.CrossProjectParents(),
		Skips:               snap.Skips,
		Tickets:             make([]json.Marshaler, 0, len(snap.Tickets)),
	}
	if out.Skips == nil {
		out.Skips = []ticket.FileSkip{}
	}
	// The parent is resolved on the reading the rows come from, by the rules a
	// local --parent uses, so a fragment, an ambiguous ID, a duplicate and a
	// namespace that could not be read are answered as they are locally.
	if parent := r.URL.Query().Get("parent"); parent != "" {
		id, err := snap.Resolve(r.URL.Query().Get("project"), parent)
		if err != nil {
			status, kind := classify(err.Error())
			writeError(w, status, kind, err.Error())
			return
		}
		out.Parent = id
	}
	if full {
		rows, err := ticketmcp.FullRows(a.live.Store(), snap)
		if err != nil {
			log.Printf("server: full graph: %v", err)
			writeError(w, http.StatusInternalServerError, kindInternal, fmt.Sprintf("audit the ticket graph: %v", err))
			return
		}
		out.Tickets = rows
	} else {
		for _, t := range snap.Tickets {
			out.Tickets = append(out.Tickets, ticketmcp.Summary(t))
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// audit is `tk audit --json`'s report, off the live graph. Like the CLI it
// fails rather than answer without the config's project names, which would
// read as a clean section.
func (a *api) audit(w http.ResponseWriter, r *http.Request) {
	snap, ok := a.snapshot(w)
	if !ok {
		return
	}
	report := ticket.AuditorOver(a.live.Store(), snap).Report()
	cfg, err := project.Load()
	if err != nil {
		// The config's yaml error can quote a value from it, so it goes to the
		// log alone.
		log.Printf("server: audit: load ticket config: %v", err)
		writeError(w, http.StatusServiceUnavailable, kindUnavailable, "the ticket config could not be read, so project names cannot be audited")
		return
	}
	report.ProjectNames = ticket.ProjectNameIssues(cfg)
	report.EmptyAsArrays()
	writeJSON(w, http.StatusOK, report)
}

type revisionJSON struct {
	Snapshot string `json:"snapshot"`
	Complete bool   `json:"complete"`
}

// events is a Server-Sent Events stream of the graph's revision: one
// `revision` event, whose id is the snapshot token, at connect unless
// Last-Event-ID already names the current revision, and one each time the
// revision changes after that. Events carry no diff: a subscriber re-reads.
// A failed write changes no file, so it moves no revision and sends nothing.
func (a *api) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, kindInternal, "streaming unsupported")
		return
	}
	// Taken before the read, so a write landing between the two still wakes
	// the first wait.
	woken := a.hub.wait()
	snap, ok := a.snapshot(w)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	last := r.Header.Get("Last-Event-ID")
	ticker := time.NewTicker(eventPoll)
	defer ticker.Stop()
	for {
		if rev := snap.Revision(); rev != last {
			data, _ := json.Marshal(revisionJSON{Snapshot: rev, Complete: snap.Complete})
			if _, err := fmt.Fprintf(w, "id: %s\nevent: revision\ndata: %s\n\n", rev, data); err != nil {
				return
			}
			flusher.Flush()
			last = rev
		}
		select {
		case <-r.Context().Done():
			return
		case <-a.streams.Done():
			return
		case <-woken:
		case <-ticker.C:
		}
		woken = a.hub.wait()
		var err error
		if snap, err = a.live.Snapshot(); err != nil {
			// The stream ends; the subscriber reconnects and is answered 503
			// until the store reads again.
			log.Printf("server: event stream: read graph: %v", err)
			return
		}
	}
}

// verificationReport records a caller's verify run as the ticket's Test
// Results, the record tk verify writes. The body is the verify report as `tk
// verify --json` prints it, so the CLI's output posts as it stands: the
// ticket, the acceptance_id of the criteria that ran, the candidate, the
// directory the commands ran in, and one result per criterion in
// ticket_criteria's order. Its summary, ok, context and record_error are
// derived or local to the run and are not recorded. Nothing is run here: the
// criteria are read from the ticket only to check the report is against them.
//
// The CLI prints its ticket's ID bare, and one bare ID can name a ticket in
// several projects, so the caller names its project in the `project` query
// parameter: a bare id is qualified with it, and a qualified id in another
// namespace is refused. Without it a bare id is resolved across every project,
// and one that names tickets in several is refused as ambiguous.
//
// A run of one criterion (tk verify --criterion) names it, 1-based in
// ticket_criteria's order, in the `criterion` query parameter and carries that
// one result; it is recorded alone, as tk verify records it locally, under the
// whole contract's acceptance_id.
//
// A delegate may add its sub-source as `source`, under the rule admitArgs
// applies to a tool call.
func (a *api) verificationReport(w http.ResponseWriter, r *http.Request) {
	caller, _ := CallerFrom(r.Context())
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var req struct {
		ticket.VerifyReport
		Source json.RawMessage `json:"source"`
	}
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, kindBadRequest, fmt.Sprintf("verification report: %v", err))
		return
	}
	source := caller.Name
	if req.Source != nil {
		var refusal string
		if source, refusal = caller.source(req.Source); refusal != "" {
			writeError(w, http.StatusBadRequest, kindBadRequest, refusal)
			return
		}
	}
	if req.ID == "" || req.AcceptanceID == "" || req.Dir == "" {
		writeError(w, http.StatusBadRequest, kindBadRequest, "id, acceptance_id and dir are required")
		return
	}
	id := req.ID
	if ns := r.URL.Query().Get("project"); ns != "" {
		if !project.ValidName(ns) {
			writeError(w, http.StatusBadRequest, kindBadRequest, fmt.Sprintf("project %q is not a bare project name", ns))
			return
		}
		switch idNS, bare := ticket.ParseNamespacedID(id); {
		case idNS == "":
			id = ticket.FormatNamespacedID(ns, bare)
		case idNS != ns:
			writeError(w, http.StatusBadRequest, kindBadRequest, fmt.Sprintf("id %s is in project %s, not the project %s the report names", id, idNS, ns))
			return
		}
	}
	single := 0
	if v := r.URL.Query().Get("criterion"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, kindBadRequest, fmt.Sprintf("criterion %q is not a 1-based criterion index", v))
			return
		}
		single = n
	}
	if _, ok := a.snapshot(w); !ok {
		return
	}
	store := a.live.Store()
	t, err := store.Get(id)
	var unreadable *ticket.UnreadableTicketError
	switch {
	case errors.As(err, &unreadable):
		writeError(w, http.StatusUnprocessableEntity, kindUnreadable, err.Error())
		return
	case err != nil:
		status, kind := classify(err.Error())
		writeError(w, status, kind, err.Error())
		return
	}
	criteria := ticket.ParseCriteria(ticket.AcceptanceCriteria(t.Body))
	if now := ticket.CriteriaIdentity(criteria); now != req.AcceptanceID {
		writeError(w, http.StatusConflict, kindCriteriaChanged, (&ticket.CriteriaChangedError{ID: t.ID, Ran: req.AcceptanceID, Now: now}).Error())
		return
	}
	// ran is the criteria the report's results are for, in order.
	ran := criteria
	if single > 0 {
		if single > len(criteria) {
			writeError(w, http.StatusUnprocessableEntity, kindRefused, fmt.Sprintf("criterion %d is out of range: %s has %d criteria", single, t.ID, len(criteria)))
			return
		}
		ran = criteria[single-1 : single]
	}
	if len(req.Results) != len(ran) {
		if single > 0 {
			writeError(w, http.StatusUnprocessableEntity, kindRefused, fmt.Sprintf("%d results for criterion %d: report its one result", len(req.Results), single))
		} else {
			writeError(w, http.StatusUnprocessableEntity, kindRefused, fmt.Sprintf("%d results for %d criteria: report one result per criterion, in ticket_criteria's order", len(req.Results), len(criteria)))
		}
		return
	}
	results := make([]ticket.VerifyResult, len(ran))
	for i, res := range req.Results {
		status := ticket.VerifyStatus(res.Status)
		switch status {
		case ticket.VerifyPass, ticket.VerifyFail, ticket.VerifyRefused, ticket.VerifyUnverified, ticket.VerifyWaiting:
		default:
			writeError(w, http.StatusBadRequest, kindBadRequest, fmt.Sprintf("result %d: status %q is not pass, fail, refused, unverified or waiting", i+1, res.Status))
			return
		}
		results[i] = ticket.VerifyResult{Criterion: ran[i], Status: status, ExitCode: res.ExitCode, Output: res.Output}
	}
	prov := ticket.VerifyProvenance{Dir: req.Dir, Implementation: req.Implementation, AcceptanceID: req.AcceptanceID, Candidate: req.Candidate}
	record := ticket.FormatVerifyRecord(results, prov, time.Now())
	err = ticket.RecordVerify(ticket.WithSource(store, source), t.ID, record, req.AcceptanceID)
	a.hub.wake()
	var changed *ticket.CriteriaChangedError
	switch {
	case errors.As(err, &changed):
		writeError(w, http.StatusConflict, kindCriteriaChanged, err.Error())
		return
	case err != nil:
		status, kind := classify(err.Error())
		writeError(w, status, kind, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ticket.NewVerifyReport(t.ID, prov, results))
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

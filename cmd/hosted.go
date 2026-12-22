package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	ticketmcp "github.com/EnderRealm/ticket/v8/internal/mcp"
	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/spf13/cobra"
)

// Hosted mode: a machine whose ~/.ticket/config.yaml names a `server` reads
// and writes production tickets through that tk server's /api, and keeps only
// what the checkout machine alone knows — its project paths, its worktrees and
// its verify policy. Each command that runs there is routed by hand onto the
// server's operations and renders the output it renders locally; every other
// command is refused rather than run against whatever local store the machine
// still has, which would be a stale clone.

// hosted is the server client of a hosted-mode run, set by the root pre-run;
// nil on a machine in local mode and whenever TK_STORE_ROOT is set.
var hosted *apiClient

// hostedCommands is every command that runs in hosted mode. The rest are
// store administration (sync, move, activate, recompute, audit, watch, ...)
// or commands not yet routed, and are refused.
func hostedCommands() map[*cobra.Command]bool {
	return map[*cobra.Command]bool{
		statusCmd: true, queryCmd: true, showCmd: true, lsCmd: true, frontierCmd: true,
		criteriaCmd: true, verifyCmd: true, landCmd: true, passCmd: true, failCmd: true,
		retestCmd: true, createCmd: true, editCmd: true, addNoteCmd: true, depCmd: true,
		attachCmd: true, initCmd: true, serveCmd: true,
	}
}

// startHosted sets hosted when the local config names a server. A command
// hosted mode does not run is refused here, before it opens any store.
func startHosted(cmd *cobra.Command) error {
	h, err := project.HostedConfig()
	if err != nil || h.Server == "" {
		return err
	}
	if !hostedCommands()[cmd] {
		return fmt.Errorf("tk %s does not run in hosted mode: this machine's tickets are served by %s (server in ~/.ticket/config.yaml), and no local store stands in for it", strings.TrimPrefix(cmd.CommandPath(), rootCmd.Name()+" "), h.Server)
	}
	token, err := h.Token()
	if err != nil {
		return err
	}
	hosted = &apiClient{server: h.Server, token: token, http: &http.Client{Timeout: apiTimeout}}
	return nil
}

// apiTimeout bounds one request, so a server that accepts and never answers
// fails the command instead of hanging it.
const apiTimeout = 60 * time.Second

// apiClient calls a tk server's /api with this machine's bearer token. The
// token goes in the Authorization header alone: never in a URL, an argument
// or an error.
type apiClient struct {
	server string
	token  string
	http   *http.Client
}

// bearer sends a token on every request of an MCP session to a tk server, in
// the Authorization header alone, as apiClient does.
type bearer struct {
	token string
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// apiError is a refusal the server answered. Kind is the error body's kind
// (docs/api.md), or "" when the answer carried none, as a proxy's 502 does.
type apiError struct {
	server  string
	Status  int
	Kind    string
	Message string
}

func (e *apiError) Error() string {
	if e.Status >= http.StatusInternalServerError {
		return fmt.Sprintf("tk server %s is unavailable: %s", e.server, e.Message)
	}
	return e.Message
}

func (c *apiClient) call(tool string, args map[string]any, out any) error {
	return c.do(context.Background(), http.MethodPost, "/api/"+tool, args, out)
}

func (c *apiClient) get(path string, out any) error {
	return c.do(context.Background(), http.MethodGet, path, nil, out)
}

func (c *apiClient) do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.server+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("tk server %s is unreachable: %w", c.server, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("tk server %s: read the answer to %s %s: %w", c.server, method, path, err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
			Kind  string `json:"kind"`
		}
		if json.Unmarshal(data, &e) != nil || e.Error == "" {
			e.Error, e.Kind = fmt.Sprintf("%s %s answered %s", method, path, resp.Status), ""
		}
		return &apiError{server: c.server, Status: resp.StatusCode, Kind: e.Kind, Message: e.Error}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("tk server %s: decode the answer to %s %s: %w", c.server, method, path, err)
	}
	return nil
}

// namespaces is every namespace the server's graph holds.
func (c *apiClient) namespaces() ([]string, error) {
	var status struct {
		Namespaces []string `json:"namespaces"`
	}
	if err := c.get("/api/status", &status); err != nil {
		return nil, err
	}
	return status.Namespaces, nil
}

// show is ticket_show of id with every note.
func (c *apiClient) show(id string) (remoteTicket, error) {
	return c.showContext(context.Background(), id)
}

func (c *apiClient) showContext(ctx context.Context, id string) (remoteTicket, error) {
	var r remoteTicket
	err := c.do(ctx, http.MethodPost, "/api/ticket_show", map[string]any{"id": id, "notes_limit": 0}, &r)
	return r, err
}

// graph is every ticket on the server as a ticket_list row, in the graph's
// order, which is the order a local listing has.
func (c *apiClient) graph() ([]remoteTicket, error) {
	var g struct {
		Tickets []remoteTicket `json:"tickets"`
	}
	if err := c.get("/api/graph", &g); err != nil {
		return nil, err
	}
	return g.Tickets, nil
}

// hostedScope is the namespace a hosted command works in, chosen as the local
// CLI chooses it: --project names one, and otherwise the repo (--repo, or the
// working directory) resolves to a project through this machine's config, its
// git remote or its directory name. The server has to hold that namespace;
// Root is always selectable.
func hostedScope() (string, error) {
	if projectFlag != "" && repoFlag != "" {
		return "", fmt.Errorf("--project and --repo are both selectors; pass one")
	}
	namespaces, err := hosted.namespaces()
	if err != nil {
		return "", err
	}
	if projectFlag != "" {
		if !project.IsRoot(projectFlag) && !slices.Contains(namespaces, projectFlag) {
			return "", fmt.Errorf("namespace %q is not in the central store (registered projects, catalogued namespaces and %s are selectable)", projectFlag, project.RootNamespace)
		}
		return projectFlag, nil
	}
	repo, err := repoDir()
	if err != nil {
		return "", err
	}
	cfg, err := project.Load()
	if err != nil {
		return "", fmt.Errorf("load ticket config: %w", err)
	}
	name, _ := project.ResolveName(cfg, repo, "")
	if !project.ValidName(name) || !slices.Contains(namespaces, name) {
		return "", fmt.Errorf("no ticket store found for %s — run `tk init` there to register the project", repo)
	}
	return name, nil
}

// hostedRef qualifies a ticket ID argument with the scope it is read in: a
// bare ID names a ticket in ns, as it does to a project store locally.
func hostedRef(ns, id string) string {
	if p, _ := ticket.ParseNamespacedID(id); p != "" {
		return id
	}
	return ticket.FormatNamespacedID(ns, id)
}

// localID is a server ID as a project store spells it: bare in its own
// namespace. A project store prints every ticket it reads bare, including one
// read through a qualified argument from another namespace.
func localID(id string) string {
	_, bare := ticket.ParseNamespacedID(id)
	return bare
}

// remoteTicket is a ticket as the server's tools return it — ticket_show, a
// ticket_list or graph row, a write's result — with what ticket_show reports
// about it beyond its file.
type remoteTicket struct {
	ID           string                 `json:"id"`
	Status       string                 `json:"status"`
	Abandoned    bool                   `json:"abandoned"`
	Deps         []string               `json:"deps"`
	Links        []string               `json:"links"`
	Created      string                 `json:"created"`
	Updated      string                 `json:"updated"`
	Closed       string                 `json:"closed"`
	Type         string                 `json:"type"`
	Priority     int                    `json:"priority"`
	ExternalRef  string                 `json:"external_ref"`
	Branch       string                 `json:"branch"`
	Parent       string                 `json:"parent"`
	Tags         []string               `json:"tags"`
	Title        string                 `json:"title"`
	Description  string                 `json:"description"`
	Design       string                 `json:"design"`
	Acceptance   string                 `json:"acceptance_criteria"`
	TestResults  string                 `json:"test_results"`
	Notes        []noteJSON             `json:"notes"`
	Outputs      map[string]string      `json:"outputs"`
	DepCargo     map[string]string      `json:"dep_cargo"`
	WorkflowKind string                 `json:"workflow_kind"`
	How          []string               `json:"how"`
	Commands     []string               `json:"commands"`
	Machine      string                 `json:"machine"`
	LastTest     *ticket.TestRow        `json:"last_test"`
	LastMark     *ticket.MarkRow        `json:"last_mark"`
	Verdicts     []ticket.VerdictRow    `json:"verdicts"`
	Actions      []ticket.ActionReceipt `json:"actions"`
	Attachments  []ticket.Attachment    `json:"attachments"`
	Claim        *ticket.ClaimReport    `json:"claim"`
	Extra        map[string]string      `json:"-"`

	Children          []remoteTicket      `json:"children"`
	ChildrenTotal     int                 `json:"children_total"`
	Counts            ticket.EpicProgress `json:"counts"`
	Complete          bool                `json:"complete"`
	Diagnostics       []string            `json:"diagnostics"`
	RelationshipIssue string              `json:"relationship_issue"`
	Audit             *ticket.Findings    `json:"audit"`

	ClosedChildren            []string `json:"closed_children"`
	UnparsedAcceptanceWarning string   `json:"unparsed_acceptance_warning"`
	ShellSyntaxWarning        string   `json:"shell_syntax_warning"`
	TwoMarkersWarning         string   `json:"two_markers_warning"`
	SimilarTicketsWarning     string   `json:"similar_tickets_warning"`
}

// responseKeys are the keys a tool response puts beside a ticket's extra
// fields, which it flattens in among them.
var responseKeys = ticketmcp.ResponseKeys()

// UnmarshalJSON decodes a ticket and gathers its extra fields: every
// string-valued key that is not one of the response's own.
func (r *remoteTicket) UnmarshalJSON(data []byte) error {
	type plain remoteTicket
	if err := json.Unmarshal(data, (*plain)(r)); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for k, v := range raw {
		var s string
		if responseKeys[k] || json.Unmarshal(v, &s) != nil {
			continue
		}
		if r.Extra == nil {
			r.Extra = map[string]string{}
		}
		r.Extra[k] = s
	}
	return nil
}

// ticket rebuilds the ticket under id — bare or qualified, as the command
// prints it — so the local renderers serve it. The body is rebuilt from its
// sections, so prose a section does not hold is not shown, and the test and
// mark ledgers hold only their last rows, which is all a response carries.
func (r remoteTicket) ticket(id string) *ticket.Ticket {
	t := &ticket.Ticket{
		ID:          id,
		Status:      ticket.Status(r.Status),
		Abandoned:   r.Abandoned,
		Type:        ticket.TicketType(r.Type),
		Priority:    r.Priority,
		Parent:      r.Parent,
		Deps:        r.Deps,
		Links:       r.Links,
		Tags:        r.Tags,
		ExternalRef: r.ExternalRef,
		Branch:      r.Branch,
		How:         r.How,
		Commands:    r.Commands,
		Machine:     r.Machine,
		Outputs:     r.Outputs,
		DepCargo:    r.DepCargo,
		Title:       r.Title,
		Extra:       maps.Clone(r.Extra),
		Verdicts:    r.Verdicts,
		Actions:     r.Actions,
	}
	if t.Extra == nil {
		t.Extra = map[string]string{}
	}
	// The response carries the effective kind; only generic was stored.
	if ticket.WorkflowKind(r.WorkflowKind) == ticket.WorkflowGeneric {
		t.WorkflowKind = ticket.WorkflowGeneric
	}
	t.Created, _ = time.Parse(time.RFC3339, r.Created)
	t.Updated, _ = time.Parse(time.RFC3339, r.Updated)
	t.Completed, _ = time.Parse(time.RFC3339, r.Closed)
	if r.LastTest != nil {
		t.Tests = []ticket.TestRow{*r.LastTest}
	}
	if r.LastMark != nil {
		t.Marks = []ticket.MarkRow{*r.LastMark}
	}
	for _, a := range r.Attachments {
		ticket.SetAttachment(t, a)
	}
	if c := r.Claim; c != nil {
		// The stored form ClaimOf reads: owner, machine, claimed-at, expires.
		t.Extra[ticket.ClaimField] = fmt.Sprintf("%s %s %s %s", c.Owner, c.Machine, c.ClaimedAt.UTC().Format(time.RFC3339), c.Expires.UTC().Format(time.RFC3339))
	}
	if r.Description != "" {
		t.Body = ticket.UpdateSection(t.Body, "", r.Description)
	}
	for _, s := range []struct{ heading, text string }{
		{"Design", r.Design}, {"Acceptance Criteria", r.Acceptance}, {"Test Results", r.TestResults},
	} {
		if s.text != "" {
			t.Body = ticket.UpdateSection(t.Body, s.heading, s.text)
		}
	}
	// A parsed body starts below the blank line Serialize writes after the
	// title.
	t.Body = strings.TrimPrefix(t.Body, "\n")
	for _, n := range r.Notes {
		ts, _ := time.Parse(time.RFC3339, n.Timestamp)
		t.Notes = append(t.Notes, ticket.Note{Timestamp: ts, Text: n.Text})
	}
	return t
}

// hostedReads bounds the ticket_show calls a listing has in flight at once.
const hostedReads = 8

// hostedListing is the tickets a hosted listing covers, in full, under the IDs
// a local listing prints: one namespace's bare, or every namespace's
// qualified, in the graph's order. Each is read with ticket_show, since a
// graph row is metadata only; the reads overlap, up to hostedReads at once.
func hostedListing(ns string, all bool) ([]*ticket.Ticket, error) {
	rows, err := hosted.graph()
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, row := range rows {
		if rowNS, _ := ticket.ParseNamespacedID(row.ID); all || rowNS == ns {
			ids = append(ids, row.ID)
		}
	}
	// The first failed read fails the listing: no read starts after it, and
	// the ones in flight are cancelled rather than each waiting out
	// apiTimeout against a server that has stopped answering.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var (
		mu       sync.Mutex
		firstErr error
		wg       sync.WaitGroup
	)
	tickets := make([]*ticket.Ticket, len(ids))
	slots := make(chan struct{}, hostedReads)
	for i, id := range ids {
		slots <- struct{}{}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			r, err := hosted.showContext(ctx, id)
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				mu.Unlock()
				return
			}
			if !all {
				id = localID(id)
			}
			tickets[i] = r.ticket(id)
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return tickets, nil
}

// hostedListingFor is listingFor in hosted mode: every namespace with
// --all-projects, else the selected project's.
func hostedListingFor(cmd *cobra.Command) ([]*ticket.Ticket, error) {
	if allProjects, _ := cmd.Flags().GetBool("all-projects"); allProjects {
		if projectFlag != "" {
			return nil, fmt.Errorf("--all-projects and --project conflict; pass one")
		}
		return hostedListing("", true)
	}
	ns, err := hostedScope()
	if err != nil {
		return nil, err
	}
	return hostedListing(ns, false)
}

// postVerification records a verify report made here as the ticket's Test
// Results on the server. The report's ID is qualified with ns so the server
// records it against the ticket that ran, never a same-named one elsewhere.
// criterion is the 1-based index of the one criterion a --criterion run
// covers, or 0 for a run of every criterion.
func (c *apiClient) postVerification(ns string, report ticket.VerifyReport, criterion int) error {
	report.ID = ticket.FormatNamespacedID(ns, localID(report.ID))
	report.RecordError = ""
	query := url.Values{"project": {ns}}
	if criterion > 0 {
		query.Set("criterion", strconv.Itoa(criterion))
	}
	return c.do(context.Background(), http.MethodPost, "/api/verification_reports?"+query.Encode(), report, nil)
}

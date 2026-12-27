package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Recorder records a verify run made on this machine as the ticket's Test
// Results on a tk server: ns is the ticket's project, report.ID its qualified
// ID, and criterion the 1-based index of a single-criterion run, or 0.
type Recorder func(ns string, report ticket.VerifyReport, criterion int) error

// Remote is an adapter's MCP session on a tk server's /mcp. The server holds
// its sessions in memory and closes idle ones, so one is lost when the server
// restarts or the session expires; Remote then opens another at the same
// endpoint.
type Remote struct {
	client    *mcp.Client
	transport *mcp.StreamableClientTransport

	mu      sync.Mutex // held while a session is opened
	session *mcp.ClientSession
}

// OpenRemote opens a session at endpoint, as tk at version, sending every
// request through rt.
func OpenRemote(ctx context.Context, endpoint string, rt http.RoundTripper, version string) (*Remote, error) {
	r := &Remote{
		client: mcp.NewClient(&mcp.Implementation{Name: "tk", Version: version}, nil),
		transport: &mcp.StreamableClientTransport{
			Endpoint:   endpoint,
			HTTPClient: &http.Client{Transport: deliveryRecorder{next: rt}},
			// The adapter forwards no server-initiated message.
			DisableStandaloneSSE: true,
		},
	}
	session, err := r.client.Connect(ctx, r.transport, nil)
	if err != nil {
		return nil, err
	}
	r.session = session
	return r, nil
}

// Close ends the current session.
func (r *Remote) Close() error {
	return r.current().Close()
}

func (r *Remote) current() *mcp.ClientSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.session
}

// callTool calls a tool on the current session. When the session turns out to
// be lost before the server could run the call, the call is sent once more on
// a new one. A call the server may have run is never sent again: its error is
// returned, and the next call finds the session lost if it is.
func (r *Remote) callTool(ctx context.Context, params *mcp.CallToolParams) (*mcp.CallToolResult, error) {
	session := r.current()
	var d delivery
	res, err := session.CallTool(context.WithValue(ctx, deliveryKey{}, &d), params)
	if err == nil || ctx.Err() != nil || (d.sent && !d.sessionMissing) {
		return res, err
	}
	session, err = r.replace(ctx, session)
	if err != nil {
		return nil, fmt.Errorf("the MCP session was lost; open another: %w", err)
	}
	return session.CallTool(ctx, params)
}

// replace opens a session in place of lost, or returns the one a concurrent
// call already opened. After a failure lost stays current, and the next call
// tries again.
func (r *Remote) replace(ctx context.Context, lost *mcp.ClientSession) (*mcp.ClientSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session != lost {
		return r.session, nil
	}
	// The session outlives ctx, which bounds only its opening.
	session, err := r.client.Connect(ctx, r.transport, nil)
	if err != nil {
		return nil, err
	}
	r.session = session
	// Not waited for: closing can send a DELETE.
	go lost.Close()
	return session, nil
}

// delivery is how far one call's request got. The SDK's error does not say: a
// lost session fails every call in flight on it with the same error, those
// the server ran included.
type delivery struct {
	sent           bool // the request was handed to the network
	sessionMissing bool // the server answered it 404, before any tool ran
}

type deliveryKey struct{}

// deliveryRecorder records each request in the delivery its context carries.
type deliveryRecorder struct {
	next http.RoundTripper
}

func (t deliveryRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	d, ok := req.Context().Value(deliveryKey{}).(*delivery)
	if !ok {
		return t.next.RoundTrip(req)
	}
	d.sent = true
	resp, err := t.next.RoundTrip(req)
	d.sessionMissing = err == nil && resp.StatusCode == http.StatusNotFound
	return resp, err
}

// NewAdapter is `tk serve` on a machine whose tickets a tk server holds. Every
// tool remote offers is offered here under the same name and schema, and each
// call is forwarded and answered with the server's result as it stands.
// ticket_verify, ticket_verify_status and
// ticket_verify_cancel, which the server does not offer, run here: the ticket
// is read through remote, the commands run in this machine's checkout under
// its verify_allow and verify_timeout, and the report is recorded through
// record. ticket_store_info's verify_policy is this machine's, the policy
// those runs enforce. The adapter holds no store.
func NewAdapter(ctx context.Context, remote *Remote, record Recorder) (*Server, error) {
	server := mcp.NewServer(&mcp.Implementation{Name: "tk", Version: "0.1.0"}, nil)
	for tool, err := range remote.current().Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("list the server's tools: %w", err)
		}
		handler := forward(remote)
		if tool.Name == "ticket_store_info" {
			handler = localVerifyPolicy(handler)
		}
		server.AddTool(tool, handler)
	}
	jobs := registerVerify(server, verifySource{
		get: func(ctx context.Context, id string) (verifyTicket, error) {
			return remoteVerifyTicket(ctx, remote, id)
		},
		record: func(_ *mcp.CallToolRequest, report ticket.VerifyReport, _ string) error {
			ns, _ := ticket.ParseNamespacedID(report.ID)
			return record(ns, report, 0)
		},
	}, "")
	return &Server{Server: server, verify: jobs}, nil
}

// forward calls the tool of the same name on remote with the caller's
// arguments as they arrived.
func forward(remote *Remote) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		params := &mcp.CallToolParams{Name: req.Params.Name}
		if len(req.Params.Arguments) > 0 {
			params.Arguments = req.Params.Arguments
		}
		return remote.callTool(ctx, params)
	}
}

// localVerifyPolicy replaces the server's verify_policy in a ticket_store_info
// result with this machine's, for the same projects.
func localVerifyPolicy(next mcp.ToolHandler) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		res, err := next(ctx, req)
		if err != nil || res.IsError || len(res.Content) == 0 {
			return res, err
		}
		text, ok := res.Content[0].(*mcp.TextContent)
		var info map[string]json.RawMessage
		if !ok || json.Unmarshal([]byte(text.Text), &info) != nil {
			return res, nil
		}
		var projects map[string]string
		json.Unmarshal(info["projects"], &projects)
		cfg, cfgErr := project.Load()
		policy, err := json.Marshal(verifyPolicy(projects, cfg, cfgErr))
		if err != nil {
			return nil, err
		}
		info["verify_policy"] = policy
		return jsonResult(info)
	}
}

// remoteVerifyTicket reads id through remote's ticket_show: its qualified ID,
// the criteria as the server parses them and its implementation field.
func remoteVerifyTicket(ctx context.Context, remote *Remote, id string) (verifyTicket, error) {
	res, err := remote.callTool(ctx, &mcp.CallToolParams{Name: "ticket_show", Arguments: map[string]any{"id": id, "omit_notes": true}})
	if err != nil {
		return verifyTicket{}, err
	}
	text := ""
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			text = tc.Text
		}
	}
	if res.IsError {
		return verifyTicket{}, errors.New(text)
	}
	var shown map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &shown); err != nil {
		return verifyTicket{}, fmt.Errorf("decode ticket_show: %w", err)
	}
	var t verifyTicket
	var acceptance string
	json.Unmarshal(shown["id"], &t.ID)
	json.Unmarshal(shown["acceptance_criteria"], &acceptance)
	json.Unmarshal(shown[ticket.ImplementationField], &t.Implementation)
	t.Criteria = ticket.ParseCriteria(acceptance)
	return t, nil
}

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Recorder records a verify run made on this machine as the ticket's Test
// Results on a tk server: ns is the ticket's project, report.ID its qualified
// ID, and criterion the 1-based index of a single-criterion run, or 0.
type Recorder func(ns string, report ticket.VerifyReport, criterion int) error

// NewAdapter is `tk serve` on a machine whose tickets a tk server holds. Every
// tool remote (a session on the server's /mcp) offers is offered here under
// the same name and schema, and each call is forwarded and answered with the
// server's result as it stands. ticket_verify, ticket_verify_status and
// ticket_verify_cancel, which the server does not offer, run here: the ticket
// is read through remote, the commands run in this machine's checkout under
// its verify_allow and verify_timeout, and the report is recorded through
// record. ticket_store_info's verify_policy is this machine's, the policy
// those runs enforce. The adapter holds no store.
func NewAdapter(ctx context.Context, remote *mcp.ClientSession, record Recorder) (*Server, error) {
	server := mcp.NewServer(&mcp.Implementation{Name: "tk", Version: "0.1.0"}, nil)
	for tool, err := range remote.Tools(ctx, nil) {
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
func forward(remote *mcp.ClientSession) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		params := &mcp.CallToolParams{Name: req.Params.Name}
		if len(req.Params.Arguments) > 0 {
			params.Arguments = req.Params.Arguments
		}
		return remote.CallTool(ctx, params)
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
func remoteVerifyTicket(ctx context.Context, remote *mcp.ClientSession, id string) (verifyTicket, error) {
	res, err := remote.CallTool(ctx, &mcp.CallToolParams{Name: "ticket_show", Arguments: map[string]any{"id": id, "omit_notes": true}})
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

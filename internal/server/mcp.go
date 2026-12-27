package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"time"

	ticketmcp "github.com/EnderRealm/ticket/v8/internal/mcp"
	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpSessionHeader names the MCP session a streamable HTTP request belongs
// to; a request without one opens a session.
const mcpSessionHeader = "Mcp-Session-Id"

// mcpSessionTimeout is how long a session may go without a request before it
// is closed, so one whose client crashed or lost its network does not stay in
// memory while the service runs. A day keeps a client left idle overnight
// connected. Only a POST counts as activity, for as long as it is being
// answered: a standing GET stream does not keep a session open.
const mcpSessionTimeout = 24 * time.Hour

// idArgs are the tool arguments that name a ticket by ID.
var idArgs = []string{"id", "dep_id", "target_id"}

// mcpHandler serves /mcp: the ticket tools over MCP's streamable HTTP
// transport, one session per client, each over the shared live graph. A
// session's project is the `project` query parameter of the request that
// opens it, fixed for its lifetime; without one the session has no default
// project, whatever directory the server runs in. A session answers only the
// caller that opened it, and the tools that run commands are not offered. One
// idle for mcpSessionTimeout is closed.
func (a *api) mcpHandler() http.Handler {
	// Results go out as application/json, not as an event stream: the SDK's
	// client gives up on an event stream line over 1 MiB, and a result is one
	// line.
	opts := &mcp.StreamableHTTPOptions{JSONResponse: true, SessionTimeout: a.mcpIdleTimeout}
	sessions := auth.RequireBearerToken(sessionOwner, nil)(mcp.NewStreamableHTTPHandler(a.mcpSession, opts))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(mcpSessionHeader) == "" {
			if ns := r.URL.Query().Get("project"); ns != "" && !a.selectable(w, ns) {
				return
			}
		}
		// A client's standing GET stream never ends on its own and would hold
		// a graceful stop open; it ends with the event streams. A POST keeps
		// its own context, so the stop waits for the call it carries.
		if r.Method == http.MethodGet {
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			defer context.AfterFunc(a.streams, cancel)()
			r = r.WithContext(ctx)
		}
		sessions.ServeHTTP(w, r)
	})
}

// selectable reports whether ns can be a session's project, as the hosted
// CLI's --project is checked: a project name the graph holds, or Root. A
// refusal is written for the caller.
func (a *api) selectable(w http.ResponseWriter, ns string) bool {
	if !project.ValidName(ns) && !project.IsRoot(ns) {
		writeError(w, http.StatusBadRequest, kindBadRequest, fmt.Sprintf("project %q is not a bare project name", ns))
		return false
	}
	snap, ok := a.snapshot(w)
	if !ok {
		return false
	}
	if !project.IsRoot(ns) && !slices.Contains(snap.Namespaces(), ns) {
		writeError(w, http.StatusBadRequest, kindBadRequest, fmt.Sprintf("namespace %q is not in the central store (registered projects, catalogued namespaces and %s are selectable)", ns, project.RootNamespace))
		return false
	}
	return true
}

// sessionOwner hands the MCP SDK the caller Require admitted as the bearer
// token's user. The SDK refuses a session's requests from any other user, and
// the tools attribute writes to it.
func sessionOwner(_ context.Context, _ string, r *http.Request) (*auth.TokenInfo, error) {
	caller, ok := CallerFrom(r.Context())
	if !ok {
		return nil, auth.ErrInvalidToken
	}
	// The SDK refuses token info without an expiry. The token is checked on
	// every request, so this answer is needed for the request alone.
	return &auth.TokenInfo{UserID: caller.Name, Expiration: time.Now().Add(time.Minute)}, nil
}

// mcpSession is the server for one new session: the ticket tools over the
// live graph with the session's project as their default, less the ones /api
// does not serve.
func (a *api) mcpSession(r *http.Request) *mcp.Server {
	caller, _ := CallerFrom(r.Context())
	ns := r.URL.Query().Get("project")
	s := ticketmcp.NewServer(a.live.Store(), ns, a.root)
	s.RemoveTools(slices.Collect(maps.Keys(notServed))...)
	s.AddReceivingMiddleware(scopeCalls(caller, ns))
	log.Printf("server: %s opened an MCP session, project %q", caller.Name, ns)
	return s.Server
}

// scopeCalls admits arguments as /api does, a delegate's source rewritten to
// the sub-source it is recorded as, and qualifies a bare ticket ID with the
// session's project, so a bare ID names a ticket there as it does in the CLI
// run from that project. A qualified ID is left as it is, and a session with
// no project leaves bare IDs to resolve across every project.
func scopeCalls(caller Caller, ns string) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			call, ok := req.(*mcp.CallToolRequest)
			if !ok || call.Params == nil {
				return next(ctx, method, req)
			}
			args := map[string]json.RawMessage{}
			if len(call.Params.Arguments) > 0 && json.Unmarshal(call.Params.Arguments, &args) != nil {
				// The tool refuses arguments that do not decode.
				return next(ctx, method, req)
			}
			if why := admitArgs(caller, args); why != "" {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: why}}, IsError: true}, nil
			}
			// An admitted source is always a rewritten one.
			_, changed := args["source"]
			if ns != "" {
				for _, k := range idArgs {
					var id string
					if json.Unmarshal(args[k], &id) != nil || id == "" {
						continue
					}
					if p, _ := ticket.ParseNamespacedID(id); p == "" {
						args[k], _ = json.Marshal(ticket.FormatNamespacedID(ns, id))
						changed = true
					}
				}
			}
			if changed {
				data, err := json.Marshal(args)
				if err != nil {
					return nil, err
				}
				call.Params.Arguments = data
			}
			return next(ctx, method, req)
		}
	}
}

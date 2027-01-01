package cmd

import (
	"context"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/EnderRealm/ticket/v8/internal/server"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/spf13/cobra"
)

var serverCmd = &cobra.Command{
	Use:   "server",
	Short: "Run the ticket graph service on a loopback address",
	Long: "Run the ticket graph service: one live graph of the central store, shared by\n" +
		"every client, served over HTTP until SIGINT or SIGTERM. The graph is built at\n" +
		"start, and a store that cannot be read fails the start. Each read checks the\n" +
		"store's files and rebuilds the graph only when they changed, so writes by tk\n" +
		"serve, the CLI or a hand edit are seen on the next read.\n\n" +
		"--listen must be a loopback IP and port (127.0.0.1 or ::1). --clients names\n" +
		"the clients file: a YAML list of callers, each a name and the sha256 (hex) of\n" +
		"its bearer token, exactly one marked owner. The file must be mode 0600, and a\n" +
		"missing or malformed one fails the start. Every /api and /mcp request, the\n" +
		"event stream included, needs Authorization: Bearer <token>; the caller's name\n" +
		"is the source of its writes, so TK_SOURCE in the environment fails the start.\n" +
		"A client marked delegate: true may pass a source on a write, recorded as\n" +
		"<name>/<source>; any other caller's source is refused.\n\n" +
		"GET / opens Weaver. The static app and GET /healthz carry no ticket data.\n" +
		"Authenticated endpoints include GET /api/dashboard, /api/status,\n" +
		"/api/graph, /api/audit and /api/events (Server-Sent Events, one event per\n" +
		"revision); POST /api/<tool> with an MCP tool's arguments as the JSON body,\n" +
		"answering with that tool's result (ticket_verify and its status and cancel\n" +
		"are not served); POST /api/verification_reports to record a verify run made\n" +
		"elsewhere. Errors are {\"error\", \"kind\"} with an HTTP status.\n\n" +
		"/mcp serves the same tools over MCP's streamable HTTP transport, one session\n" +
		"per client. A session's default project is the project query parameter of the\n" +
		"URL that opens it (/mcp?project=warp), a project the store holds or _root;\n" +
		"without one it has none, whatever directory the server runs in. A bare ticket\n" +
		"ID names a ticket in that project. A session answers only the caller that\n" +
		"opened it, source and repo are held to /api's rules, and ticket_verify and its\n" +
		"status and cancel are not offered: tk serve in hosted mode runs them where the\n" +
		"code is. docs/api.md has the contract.\n\n" +
		"Store resolution is serve's, TK_STORE_ROOT included. For as long as it runs,\n" +
		"connected clients or none, it syncs the central store with its git remote and\n" +
		"runs the journal watch on the sync interval, while it holds the machine's\n" +
		"maintenance lock: one tk server, tk serve or tk watch run holds it at a time,\n" +
		"and the others take it over when the holder exits. GET /api/status reports it\n" +
		"as maintenance: whether this process holds it (and the holder's pid), the last\n" +
		"sync attempt, error and success, and the last journal cycle per project. Under\n" +
		"TK_STORE_ROOT it runs neither and says so on stderr. A release records when it\n" +
		"first started in ~/.ticket/state/server-release.json, for the age Weaver shows;\n" +
		"under TK_STORE_ROOT it does not. Start, stop, every graph rebuild and every\n" +
		"request's caller are logged to stderr; tokens never are.",
	Example: `  printf %s "$TOKEN" | shasum -a 256    # the token_sha256 for the clients file
  tk server --listen 127.0.0.1:7600 --clients ~/.ticket/server-clients.yaml
  printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- 127.0.0.1:7600/api/status | jq .snapshot
  # printf is a shell builtin and curl reads the header from stdin, so the
  # token never appears in a process's arguments.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		addr, _ := cmd.Flags().GetString("listen")
		clientsPath, _ := cmd.Flags().GetString("clients")
		shuttleURL, _ := cmd.Flags().GetString("shuttle-url")
		loomBin, _ := cmd.Flags().GetString("loom-bin")
		clients, err := server.LoadClients(clientsPath)
		if err != nil {
			return err
		}
		store, root, err := serveStore()
		if err != nil {
			return err
		}
		ln, err := server.Listen(addr)
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runServer(ctx, store, root, clients, ln, server.WithShuttle(shuttleURL), server.WithLoom(loomBin))
	},
}

func init() {
	serverCmd.Flags().String("listen", "", "loopback address to serve on, e.g. 127.0.0.1:7600 (required)")
	serverCmd.Flags().String("clients", "", "clients file naming every caller by token hash, mode 0600 (required)")
	serverCmd.Flags().String("shuttle-url", "", "enable Weaver Shuttle v2 at this HTTP(S) origin, using a separate token from Settings")
	serverCmd.Flags().String("loom-bin", "", "enable Loom reports and knowledge review using this absolute path to the Loom executable")
	serverCmd.MarkFlagRequired("listen")
	serverCmd.MarkFlagRequired("clients")
	rootCmd.AddCommand(serverCmd)
}

// runServer serves ln until ctx is done, running the machine's maintenance
// loop beside it for the server's lifetime rather than any client's, and
// returns once both have stopped, or maintenanceStopTimeout after the server
// has, so the lock is free for another process. A start that server.Serve
// refuses never starts the loop, and so leaves the store and its tickets as
// they were, nor does it record a release as live.
func runServer(ctx context.Context, store *ticket.MultiStore, root string, clients *server.Clients, ln net.Listener, options ...server.Option) error {
	var m *maintenance
	start := func() (func() server.MaintenanceStatus, error) {
		var err error
		if m, err = startMaintenance(ctx, "server", syncInterval()); m == nil {
			return nil, err
		}
		return m.Status, nil
	}
	options = append(options, server.WithRelease(func() *server.Release { return liveRelease(version(), time.Now()) }))
	err := server.Serve(ctx, ticket.NewLive(store), root, clients, ln, start, version(), options...)
	if m != nil {
		m.stop()
	}
	return err
}

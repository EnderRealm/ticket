package cmd

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/EnderRealm/ticket/v8/internal/mcp"
	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
)

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Start MCP server on stdio",
	Long: "Start MCP server on stdio. Serves all projects from the central ticket store.\n" +
		"It syncs the store and runs the journal watch while it holds the machine's\n" +
		"maintenance lock, which one tk server, tk serve or tk watch run holds at a time;\n" +
		"the others take it over when its holder exits.\n\n" +
		"Set TK_STORE_ROOT to an absolute path to serve a throwaway store instead: tk\n" +
		"resolves every store and config path under that root, needs no ~/.ticket/config.yaml,\n" +
		"and runs no sync or journal watch (tk sync, tk watch and tk recompute refuse to run at\n" +
		"all while it is set). It does not move verify_allow, always read from\n" +
		"~/.ticket/config.yaml, and it does not cover a ticket_create `repo` argument (a\n" +
		"caller-supplied path resolves outside the root by construction) or code a verify command\n" +
		"runs.\n\n" +
		"In hosted mode (server in ~/.ticket/config.yaml) it is a stdio adapter onto the\n" +
		"server's /mcp instead: it opens a session for the project the working directory\n" +
		"resolves to when the server holds it, and for none otherwise, forwards every\n" +
		"tool unchanged, and runs ticket_verify, ticket_verify_status and\n" +
		"ticket_verify_cancel here, in this machine's checkout or a linked worktree under\n" +
		"its verify_allow and verify_timeout, recording through the server. It holds no\n" +
		"store and runs no sync or journal watch. docs/api.md has the details.",
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		// Handle shutdown signals
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		go func() {
			<-sigCh
			cancel()
		}()

		if hosted != nil {
			return serveHosted(ctx)
		}

		m, err := startMaintenance(ctx, "serve", syncInterval())
		if err != nil {
			return err
		}
		if m != nil {
			defer m.stop()
		}

		store, centralRoot, err := serveStore()
		if err != nil {
			return err
		}

		// Resolve default project from CWD — scopes tools when
		// no explicit project param is provided. Empty string
		// (not in a known repo) means all projects.
		cfg, _ := project.Load()
		cwd, _ := os.Getwd()
		defaultProject, _ := project.ResolveName(cfg, cwd, "")

		server := mcp.NewServer(store, defaultProject, centralRoot)
		return server.Run(ctx, &gomcp.StdioTransport{})
	},
}

func init() {
	rootCmd.AddCommand(serveCmd)
}

// serveHosted is tk serve in hosted mode: a stdio adapter onto a session on
// the server's /mcp, opened for the project the working directory resolves to
// when the server holds it, and for no project otherwise. ticket_verify runs
// here, in this machine's checkout. It holds no store and starts no sync or
// journal watch.
func serveHosted(ctx context.Context) error {
	namespaces, err := hosted.namespaces()
	if err != nil {
		return err
	}
	cfg, _ := project.Load()
	cwd, _ := os.Getwd()
	endpoint := hosted.server + "/mcp"
	if name, _ := project.ResolveName(cfg, cwd, ""); slices.Contains(namespaces, name) {
		endpoint += "?" + url.Values{"project": {name}}.Encode()
	}
	transport := &gomcp.StreamableClientTransport{
		Endpoint:   endpoint,
		HTTPClient: &http.Client{Transport: bearer{token: hosted.token}},
		// The adapter forwards no server-initiated message.
		DisableStandaloneSSE: true,
	}
	remote, err := gomcp.NewClient(&gomcp.Implementation{Name: "tk", Version: version()}, nil).Connect(ctx, transport, nil)
	if err != nil {
		return fmt.Errorf("tk server %s: open an MCP session: %w", hosted.server, err)
	}
	defer remote.Close()
	server, err := mcp.NewAdapter(ctx, remote, hosted.postVerification)
	if err != nil {
		return fmt.Errorf("tk server %s: %w", hosted.server, err)
	}
	return server.Run(ctx, &gomcp.StdioTransport{})
}

// serveStore returns the store serve exposes over MCP and the root it lives
// under — the central store, or the TK_STORE_ROOT override.
func serveStore() (*ticket.MultiStore, string, error) {
	// One resolution, above the store: consulting the override again on the
	// error path would read the same source twice with two dispositions for its
	// error. Only whether it is set is needed — a set-but-unusable one is
	// already the error CentralStoreRoot returns below.
	_, isolated, _ := project.StoreRootOverride()

	root, err := project.CentralStoreRoot()
	if err != nil {
		// An override that failed is not a missing configuration: wrapping it
		// would point the reader at `tk init` when the fix is the variable.
		if isolated {
			return nil, "", err
		}
		return nil, "", fmt.Errorf("serve requires a configured central store: %w", err)
	}
	return ticket.NewMultiStore(filepath.Join(root, "tickets")), root, nil
}

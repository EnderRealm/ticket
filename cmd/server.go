package cmd

import (
	"context"
	"os"
	"os/signal"
	"syscall"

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
		"--listen must be a loopback IP and port (127.0.0.1 or ::1): the service has no\n" +
		"authentication. Endpoints: GET /healthz, and GET /graph, which returns the\n" +
		"snapshot token, complete, namespaces, diagnostics and every ticket as a\n" +
		"ticket_list row. Store resolution is serve's, TK_STORE_ROOT included. It runs\n" +
		"no sync and no journal watch. Start, stop and every graph rebuild are logged\n" +
		"to stderr.",
	Example: `  tk server --listen 127.0.0.1:7600
  curl -s 127.0.0.1:7600/graph | jq .snapshot`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		addr, _ := cmd.Flags().GetString("listen")
		store, _, err := serveStore()
		if err != nil {
			return err
		}
		ln, err := server.Listen(addr)
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return server.Serve(ctx, ticket.NewLive(store), ln)
	},
}

func init() {
	serverCmd.Flags().String("listen", "", "loopback address to serve on, e.g. 127.0.0.1:7600 (required)")
	serverCmd.MarkFlagRequired("listen")
	rootCmd.AddCommand(serverCmd)
}

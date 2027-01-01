// Package server is the long-running ticket service: one live graph of the
// central store shared by every client, served over HTTP on a loopback address
// to the callers a clients file names. Reads come off ticket.Live; writes go
// through its store, under the exclusive store lock, by the same entry points
// the CLI and `tk serve` use.
package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/EnderRealm/ticket/v8/pkg/ticket"
)

// shutdownTimeout bounds how long a stop waits for in-flight requests.
const shutdownTimeout = 10 * time.Second

// versionHeader carries the running version on GET /healthz, where a caller
// with no token, such as the updater in deploy/launchd, can read it.
const versionHeader = "Tk-Version"

// Listen opens addr, which must be a loopback IP and port: the service is
// reached through a proxy on the same host and is never bound where another
// machine can reach it directly.
func Listen(addr string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("listen address %q: %w", addr, err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("listen address %q is not a loopback IP: the server binds 127.0.0.1 or ::1 only", addr)
	}
	return net.Listen("tcp", addr)
}

// Serve builds the graph, then serves ln to the callers clients names until
// ctx is done, and shuts down gracefully: event streams end, and in-flight
// requests finish, up to shutdownTimeout. root is the central store root
// ticket_store_info reports. A store that cannot be read fails the start
// rather than serving nothing, and so does TK_SOURCE in the environment: the
// store would attribute every write to it ahead of the authenticated caller.
//
// startMaintenance, when not nil, starts the machine's sync and journal loops
// and returns what GET /api/status reports of them, or nil where they do not
// run. They write to the store, so it is called only once nothing else can
// refuse the start; its own error refuses it too. Stopping the loops is the
// caller's, after Serve returns.
func Serve(ctx context.Context, live *ticket.Live, root string, clients *Clients, ln net.Listener, startMaintenance func() (func() MaintenanceStatus, error), version string, options ...Option) error {
	if v := strings.TrimSpace(os.Getenv(ticket.SourceEnv)); v != "" {
		ln.Close()
		return fmt.Errorf("server: %s is set to %q, which would attribute every write to it instead of the authenticated caller; unset it", ticket.SourceEnv, v)
	}
	live.OnBuild = func(snap *ticket.Snapshot) {
		log.Printf("server: graph built: snapshot %s, %d tickets, complete=%t", snap.Revision(), len(snap.Tickets), snap.Complete)
	}
	if _, err := live.Snapshot(); err != nil {
		ln.Close()
		return fmt.Errorf("server: build the ticket graph: %w", err)
	}
	a, err := newAPI(live, root)
	if err != nil {
		ln.Close()
		return fmt.Errorf("server: start the API: %w", err)
	}
	defer a.close()
	for _, option := range options {
		if err := option(a); err != nil {
			ln.Close()
			return err
		}
	}
	a.version = version
	if startMaintenance != nil {
		if a.maintenance, err = startMaintenance(); err != nil {
			ln.Close()
			return err
		}
	}
	if a.liveRelease != nil {
		a.release = a.liveRelease()
	}
	srv := &http.Server{Handler: handler(a, clients)}
	srv.RegisterOnShutdown(a.stopStreams)
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	log.Printf("server: listening on %s", ln.Addr())

	select {
	case err := <-errc:
		return fmt.Errorf("server: %w", err)
	case <-ctx.Done():
	}
	log.Printf("server: stopping")
	shutdown, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		return fmt.Errorf("server: shutdown: %w", err)
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("server: %w", err)
	}
	log.Printf("server: stopped")
	return nil
}

// Release is the release the server runs and when it went live on this host,
// which is nil when that is not known.
type Release struct {
	Tag    string     `json:"tag"`
	LiveAt *time.Time `json:"live_at,omitempty"`
}

// WithRelease has GET /api/dashboard report the release live returns, or none
// for nil. live may record the release as live, so it is called only once
// nothing can refuse the start, the maintenance loops included.
func WithRelease(live func() *Release) Option {
	return func(a *api) error {
		a.liveRelease = live
		return nil
	}
}

// Option configures an optional provider before the service accepts requests.
type Option func(*api) error

// Only health and the static Weaver assets are public. Every request under
// /api and /mcp goes through the caller check.
func handler(a *api, clients *Clients) http.Handler {
	mux := http.NewServeMux()
	registerWeb(mux)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(versionHeader, a.version)
		w.Write([]byte("ok\n"))
	})
	apiMux := http.NewServeMux()
	a.routes(apiMux)
	mux.Handle("/api/", clients.Require(apiMux))
	mux.Handle("/mcp", clients.Require(a.mcpHandler()))
	return mux
}

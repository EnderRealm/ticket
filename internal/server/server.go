// Package server is the long-running ticket service: one live graph of the
// central store shared by every client, served over HTTP on a loopback address.
// Reads come off ticket.Live; writes go through its store, under the
// exclusive store lock, by the same entry points the CLI and `tk serve` use.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/EnderRealm/ticket/v8/internal/mcp"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
)

// shutdownTimeout bounds how long a stop waits for in-flight requests.
const shutdownTimeout = 10 * time.Second

// Listen opens addr, which must be a loopback IP and port. The service has no
// authentication of its own, so it is never bound where another machine can
// reach it.
func Listen(addr string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("listen address %q: %w", addr, err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("listen address %q is not a loopback IP: the server has no authentication, so it binds 127.0.0.1 or ::1 only", addr)
	}
	return net.Listen("tcp", addr)
}

// Serve builds the graph, then serves ln until ctx is done, and shuts down
// gracefully: in-flight requests finish, up to shutdownTimeout. A store that
// cannot be read fails the start rather than serving nothing.
func Serve(ctx context.Context, live *ticket.Live, ln net.Listener) error {
	live.OnBuild = func(snap *ticket.Snapshot) {
		log.Printf("server: graph built: snapshot %s, %d tickets, complete=%t", snap.Revision(), len(snap.Tickets), snap.Complete)
	}
	if _, err := live.Snapshot(); err != nil {
		ln.Close()
		return fmt.Errorf("server: build the ticket graph: %w", err)
	}
	srv := &http.Server{Handler: Handler(live)}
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

// graphJSON is the whole graph off one reading. snapshot is the revision
// token ticket_list carries under the same name, and each row is a
// ticket_list row: the qualified ID, the derived status, parent, deps, links
// and claim among them.
type graphJSON struct {
	Snapshot    string           `json:"snapshot"`
	Complete    bool             `json:"complete"`
	Namespaces  []string         `json:"namespaces"`
	Diagnostics []string         `json:"diagnostics,omitempty"`
	Tickets     []json.Marshaler `json:"tickets"`
}

// Handler is the service's HTTP surface: GET /healthz and GET /graph.
func Handler(live *ticket.Live) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /graph", func(w http.ResponseWriter, r *http.Request) {
		snap, err := live.Snapshot()
		if err != nil {
			log.Printf("server: read graph: %v", err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		out := graphJSON{
			Snapshot:    snap.Revision(),
			Complete:    snap.Complete,
			Namespaces:  snap.Namespaces(),
			Diagnostics: snap.Diagnostics(),
			Tickets:     make([]json.Marshaler, 0, len(snap.Tickets)),
		}
		if out.Namespaces == nil {
			out.Namespaces = []string{}
		}
		for _, t := range snap.Tickets {
			out.Tickets = append(out.Tickets, mcp.Summary(t))
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(out); err != nil {
			log.Printf("server: write graph: %v", err)
		}
	})
	return mux
}

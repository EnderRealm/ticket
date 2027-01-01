package cmd

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/internal/server"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
)

// servedRelease runs a tk server of the given version to its first answer, as
// a start or restart of the service does, and returns the release that
// GET /api/dashboard reports.
func servedRelease(t *testing.T, version string) *server.Release {
	t.Helper()
	built := Version
	Version = version
	defer func() { Version = built }()
	store, root, err := serveStore()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	clients := maintenanceClients(t)
	go func() { served <- runServer(ctx, store, root, clients, ln) }()
	defer func() {
		stop()
		if err := <-served; err != nil {
			t.Errorf("runServer: %v", err)
		}
	}()
	var dashboard struct {
		Version string          `json:"version"`
		Release *server.Release `json:"release"`
	}
	apiCall(t, http.MethodGet, "http://"+ln.Addr().String()+"/api/dashboard", nil, &dashboard)
	if dashboard.Version != version {
		t.Errorf("dashboard version = %q, want %q", dashboard.Version, version)
	}
	return dashboard.Release
}

// releaseRecord is the record as it stands, or "" for none.
func releaseRecord(t *testing.T) string {
	t.Helper()
	path, err := releaseRecordPath()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

func wantLive(t *testing.T, got *server.Release, tag string, from, to time.Time) {
	t.Helper()
	if got == nil || got.Tag != tag || got.LiveAt == nil || got.LiveAt.Before(from) || got.LiveAt.After(to) {
		t.Fatalf("release = %+v, want %s live between %s and %s", got, tag, from, to)
	}
}

// A release's age runs from its first start on the machine. Restarts of it, a
// local build and a release that fails to start leave that time alone; the next
// release to start replaces it.
func TestServerRecordsReleaseGoLive(t *testing.T) {
	storeRoot, _ := syncedStore(t)
	maintainedStudio(t, storeRoot, checkout(t, "proj"), "1h")
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	const local = "dev (abc1234, dirty)"
	if got := servedRelease(t, local); got != nil || releaseRecord(t) != "" {
		t.Fatalf("a local build reports release %+v and records %q, want neither", got, releaseRecord(t))
	}

	before := time.Now()
	first := servedRelease(t, "8.19.0")
	wantLive(t, first, "v8.19.0", before, time.Now())
	recorded := releaseRecord(t)
	wantLive(t, servedRelease(t, "8.19.0"), "v8.19.0", *first.LiveAt, *first.LiveAt)

	if got := servedRelease(t, local); got != nil {
		t.Errorf("a local build reports release %+v, want none", got)
	}
	t.Run("refused start", func(t *testing.T) {
		t.Setenv(ticket.SourceEnv, "someone")
		store, root, err := serveStore()
		if err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		built := Version
		Version = "8.20.0"
		defer func() { Version = built }()
		if err := runServer(context.Background(), store, root, maintenanceClients(t), ln); err == nil {
			t.Fatal("the server started with " + ticket.SourceEnv + " set")
		}
	})
	if got := releaseRecord(t); got != recorded {
		t.Fatalf("record = %s, want it kept as %s", got, recorded)
	}

	before = time.Now()
	wantLive(t, servedRelease(t, "8.20.0"), "v8.20.0", before, time.Now())
}

// An unreadable record costs the age, not the start or the tag, and a server
// on an isolated store leaves the machine's record alone.
func TestServerReleaseWithoutRecord(t *testing.T) {
	storeRoot, _ := syncedStore(t)
	maintainedStudio(t, storeRoot, checkout(t, "proj"), "1h")
	var logged strings.Builder
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	servedRelease(t, "8.19.0")
	path, err := releaseRecordPath()
	if err != nil {
		t.Fatal(err)
	}
	const broken = "{"
	if err := os.WriteFile(path, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := servedRelease(t, "8.19.0"); got == nil || got.Tag != "v8.19.0" || got.LiveAt != nil {
		t.Errorf("release with a broken record = %+v, want the tag alone", got)
	}
	if !strings.Contains(logged.String(), path) {
		t.Errorf("the log does not name the broken record %s:\n%s", path, logged.String())
	}

	t.Setenv(project.StoreRootEnv, storeRoot)
	if got := servedRelease(t, "8.20.0"); got == nil || got.Tag != "v8.20.0" || got.LiveAt != nil {
		t.Errorf("release on an isolated store = %+v, want the tag alone", got)
	}
	if got := releaseRecord(t); got != broken {
		t.Errorf("record = %q, want it left as %q", got, broken)
	}
}

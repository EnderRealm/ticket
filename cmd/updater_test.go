package cmd

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The updater tests run deploy/launchd/tk-server-updater.sh against a local
// stand-in for GitHub's releases. Here launchctl is a fake that starts a fake
// tk; TestServerLaunchdJobs updates a real one under the real launchd.

// releaseHost serves releases the way GitHub does: latest redirects to the
// newest tag's page, and each tag's files are under download.
type releaseHost struct {
	*httptest.Server
	mu     sync.Mutex
	latest string
	files  map[string][]byte
}

func newReleaseHost(t *testing.T) *releaseHost {
	t.Helper()
	h := &releaseHost{files: map[string][]byte{}}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if r.URL.Path == "/latest" {
			http.Redirect(w, r, h.URL+"/tag/"+h.latest, http.StatusFound)
			return
		}
		data, ok := h.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	}))
	t.Cleanup(h.Close)
	return h
}

// publish makes tag the latest release, its tk the program given, and returns
// the path of its checksums.
func (h *releaseHost) publish(t *testing.T, tag string, program []byte) string {
	t.Helper()
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	for name, data := range map[string][]byte{"README.md": []byte("tk\n"), "tk": program} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
	name := fmt.Sprintf("ticket_%s_darwin_%s.tar.gz", strings.TrimPrefix(tag, "v"), runtime.GOARCH)
	sums := "/download/" + tag + "/checksums.txt"
	h.mu.Lock()
	defer h.mu.Unlock()
	h.latest = tag
	h.files["/download/"+tag+"/"+name] = archive.Bytes()
	h.files[sums] = []byte(fmt.Sprintf("%x  ticket_other.tar.gz\n%x  %s\n", sha256.Sum256(nil), sha256.Sum256(archive.Bytes()), name))
	return sums
}

// fakeTk is a tk that calls itself version, and whose server does what serves
// says: a version reported, noVersion, or noServer.
func fakeTk(version, serves string) []byte {
	return []byte("#!/bin/sh\ncase $1 in\n--version) echo 'tk version " + version + "' ;;\nserver) echo '" + serves + "' ;;\nesac\n")
}

const (
	noVersion = "no version"
	noServer  = "no server"
)

// updaterHost is a service HOME whose launchctl runs the server's job as the
// real one does, as far as the updater can tell: bootstrap starts $SVC/bin/tk,
// whose answer stands in running, and bootout stops it. A file die-<verb> has
// the next such call kill the updater and everything it started.
type updaterHost struct {
	t        *testing.T
	svc, bin string
	env      []string
	releases *releaseHost
}

func newUpdaterHost(t *testing.T, installed []byte) *updaterHost {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("the updater runs under launchd and locks with macOS's lockf")
	}
	u := &updaterHost{t: t, svc: t.TempDir(), bin: t.TempDir(), releases: newReleaseHost(t)}
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch serves := u.read("running"); serves {
		case "", noServer:
			w.WriteHeader(http.StatusServiceUnavailable)
		case noVersion:
		default:
			w.Header().Set("Tk-Version", serves)
		}
	}))
	t.Cleanup(health.Close)
	u.write("bin/tk", installed)
	launchctl := `#!/bin/sh
cd '` + u.svc + `' || exit 1
echo "$1" >> calls
if [ -e "die-$1" ]; then rm "die-$1"; kill -9 0; fi
case $1 in
print) [ -e loaded ] ;;
bootout) rm -f loaded running ;;
bootstrap)
  if [ -e loaded ]; then echo "Bootstrap failed: 5: Input/output error" >&2; exit 5; fi
  touch loaded
  bin/tk server > running ;;
esac
`
	if err := os.WriteFile(filepath.Join(u.bin, "launchctl"), []byte(launchctl), 0o755); err != nil {
		t.Fatal(err)
	}
	u.env = append(os.Environ(), "PATH="+u.bin+":"+os.Getenv("PATH"), "HOME="+t.TempDir(), "SVC="+u.svc, "LABEL="+launchdLabel,
		"LISTEN="+strings.TrimPrefix(health.URL, "http://"), "RELEASES="+u.releases.URL, "CONFIRM=1", "POLL=0.1")
	if out, err := exec.Command("sh", "-c", "cd '"+u.svc+"' && touch loaded && bin/tk server > running").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return u
}

func (u *updaterHost) write(name string, data []byte) {
	u.t.Helper()
	path := filepath.Join(u.svc, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		u.t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o755); err != nil {
		u.t.Fatal(err)
	}
}

func (u *updaterHost) read(name string) string {
	data, _ := os.ReadFile(filepath.Join(u.svc, name))
	return strings.TrimSpace(string(data))
}

func (u *updaterHost) script(name string, args ...string) {
	u.t.Helper()
	cmd := exec.Command("/bin/bash", append([]string{"../deploy/launchd/" + name}, args...)...)
	cmd.Env = u.env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err := cmd.Run()
	u.t.Logf("%s %s: %v\n%s", name, strings.Join(args, " "), err, &out)
}

// run is one run of the updater. It returns the lines the run logged and how
// often it stopped the server.
func (u *updaterHost) run() (logged string, stops int) {
	u.t.Helper()
	before, calls := u.read("updater.log"), u.read("calls")
	u.script("tk-server-updater.sh")
	if exists(filepath.Join(u.svc, "bin", ".updating")) && u.read("updater-updating") == "" {
		u.t.Error("the run left its staging directory behind")
	}
	return strings.TrimPrefix(u.read("updater.log"), before), strings.Count(strings.TrimPrefix(u.read("calls"), calls), "bootout")
}

// serving requires the server to be up on version, with no update under way.
func (u *updaterHost) serving(when, version string) {
	u.t.Helper()
	installed, _ := exec.Command(filepath.Join(u.svc, "bin", "tk"), "--version").Output()
	if got := trimNL(string(installed)); got != "tk version "+version || u.read("running") == "" || !exists(filepath.Join(u.svc, "loaded")) {
		u.t.Errorf("%s: bin/tk is %q and the server says %q, want %s running\n%s", when, got, u.read("running"), version, u.read("updater.log"))
	}
	if exists(filepath.Join(u.svc, "updater-updating")) {
		u.t.Errorf("%s: the update marker is still there", when)
	}
}

func logs(t *testing.T, logged string, want ...string) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(logged), "\n")
	if len(want) == 0 && logged == "" {
		return
	}
	if len(lines) != len(want) {
		t.Fatalf("logged %d lines, want %d with %q:\n%s", len(lines), len(want), want, logged)
	}
	for i := range want {
		if !strings.Contains(lines[i], want[i]) {
			t.Errorf("log line %q, want %q", lines[i], want[i])
		}
	}
}

func TestUpdaterInstalls(t *testing.T) {
	t.Parallel()
	// A tk from before the server reported its version.
	u := newUpdaterHost(t, fakeTk("8.9.0", noVersion))
	u.releases.publish(t, "v8.9.0", fakeTk("8.9.0", "8.9.0"))
	if logged, stops := u.run(); logged != "" || stops != 0 {
		t.Errorf("a run with nothing new stopped the server %d times and logged %q", stops, logged)
	}

	u.releases.publish(t, "v8.10.0", fakeTk("8.10.0", "8.10.0"))
	logged, stops := u.run()
	logs(t, logged, "updating tk 8.9.0 to 8.10.0", "installed 8.10.0")
	if stops != 1 {
		t.Errorf("the update stopped the server %d times", stops)
	}
	u.serving("after the update", "8.10.0")
	if got := u.read("bin/tk.previous"); got != strings.TrimSpace(string(fakeTk("8.9.0", noVersion))) {
		t.Errorf("tk.previous is %q", got)
	}

	u.releases.publish(t, "v8.9.1", fakeTk("8.9.1", "8.9.1"))
	if logged, stops := u.run(); logged != "" || stops != 0 {
		t.Errorf("an older release stopped the server %d times and logged %q", stops, logged)
	}
	u.serving("after an older release", "8.10.0")
}

// What is refused before the install leaves the server alone, is logged once
// however often it is met, and is installed once it is put right.
func TestUpdaterRefusals(t *testing.T) {
	t.Parallel()
	u := newUpdaterHost(t, fakeTk("1.0.0", "1.0.0"))
	refused := func(what string, want ...string) {
		t.Helper()
		logged, stops := u.run()
		logs(t, logged, want...)
		again, more := u.run()
		if again != "" || stops+more != 0 {
			t.Errorf("%s: the server was stopped %d times, and the next run logged %q", what, stops+more, again)
		}
		u.serving(what, "1.0.0")
	}

	sums := u.releases.publish(t, "v1.1.0", fakeTk("1.1.0", "1.1.0"))
	good := u.releases.files[sums]
	set := func(data []byte) {
		u.releases.mu.Lock()
		defer u.releases.mu.Unlock()
		if u.releases.files[sums] = data; data == nil {
			delete(u.releases.files, sums)
		}
	}
	set(bytes.Replace(good, good[bytes.IndexByte(good, '\n')+1:][:8], []byte("00000000"), 1))
	refused("a bad checksum", "v1.1.0 is not installed: the sha256 of ticket_1.1.0_darwin_")
	set(good[:bytes.IndexByte(good, '\n')+1])
	refused("no checksum", "checksums.txt has no line for it")
	set(nil)
	refused("a missing file", "v1.1.0 is not installed: download ")

	set(good)
	os.Remove(filepath.Join(u.svc, "loaded"))
	logged, _ := u.run()
	logs(t, logged, launchdLabel+" is not loaded")
	if exists(filepath.Join(u.svc, "loaded")) {
		t.Error("the updater started a server that was stopped on purpose")
	}
	u.write("loaded", nil)

	u.releases.publish(t, "v1.2.0", fakeTk("1.1.9", "1.1.9"))
	refused("a tk that is not its tag's", "v1.2.0 is not installed and will not be tried again: its tk reports version 1.1.9")

	u.releases.publish(t, "v1.1.0", fakeTk("1.1.0", "1.1.0"))
	logged, _ = u.run()
	logs(t, logged, "updating tk 1.0.0 to 1.1.0", "installed 1.1.0")
	u.serving("put right", "1.1.0")
}

func TestUpdaterFallsBack(t *testing.T) {
	for _, c := range []struct{ name, previous, serves, why string }{
		{"a release that does not come up", "1.0.0", noServer, "nothing answers"},
		{"a release that reports another version", "1.0.0", "1.0.9", "reports version 1.0.9, not 1.1.0"},
		{"to a tk that reports no version", noVersion, noVersion, "reports version none, not 1.1.0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			u := newUpdaterHost(t, fakeTk("1.0.0", c.previous))
			u.releases.publish(t, "v1.1.0", fakeTk("1.1.0", c.serves))
			logged, _ := u.run()
			logs(t, logged, "updating tk 1.0.0 to 1.1.0", "v1.1.0 did not come up and will not be tried again: ", "tk 1.0.0 is back and answers")
			if !strings.Contains(logged, c.why) {
				t.Errorf("the log does not say %q:\n%s", c.why, logged)
			}
			u.serving("after the release failed", "1.0.0")

			if logged, stops := u.run(); logged != "" || stops != 0 {
				t.Errorf("the failed release was tried again: %d stops, logged %q", stops, logged)
			}
			u.releases.publish(t, "v1.1.1", fakeTk("1.1.1", "1.1.1"))
			logged, _ = u.run()
			logs(t, logged, "updating tk 1.0.0 to 1.1.1", "installed 1.1.1")
			u.serving("after the next release", "1.1.1")
		})
	}

	t.Run("and the previous tk does not come up either", func(t *testing.T) {
		t.Parallel()
		u := newUpdaterHost(t, fakeTk("1.0.0", noServer))
		u.releases.publish(t, "v1.1.0", fakeTk("1.1.0", noServer))
		logged, _ := u.run()
		logs(t, logged, "updating", "did not come up", "needs a person")
		if exists(filepath.Join(u.svc, "updater-updating")) || !exists(filepath.Join(u.svc, "loaded")) {
			t.Error("the watchdog is not left a loaded job and no marker")
		}
	})
}

// A run that is killed is ended by the next one, which then does its own work.
func TestUpdaterInterrupted(t *testing.T) {
	for _, c := range []struct {
		name, die string
		want      []string
	}{
		{"before the server was stopped", "bootout", []string{"was interrupted", "tk 1.0.0 is back", "updating tk 1.0.0 to 1.1.0", "installed 1.1.0"}},
		{"with the server stopped", "bootstrap", []string{"was interrupted", "tk 1.0.0 is back", "updating tk 1.0.0 to 1.1.0", "installed 1.1.0"}},
		{"before the new server was confirmed", "kickstart", []string{"installed 1.1.0: its update was interrupted"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			u := newUpdaterHost(t, fakeTk("1.0.0", "1.0.0"))
			u.releases.publish(t, "v1.1.0", fakeTk("1.1.0", "1.1.0"))
			u.write("die-"+c.die, nil)
			logged, _ := u.run()
			logs(t, logged, "updating tk 1.0.0 to 1.1.0")
			if got := u.read("updater-updating"); got != "v1.1.0" {
				t.Fatalf("the killed run left marker %q", got)
			}
			// Recovery comes before the pause check.
			u.write("updater-paused", nil)
			paused, _ := u.run()
			os.Remove(filepath.Join(u.svc, "updater-paused"))
			resumed, _ := u.run()
			logs(t, paused+resumed, c.want...)
			u.serving("after the next run", "1.1.0")
		})
	}
}

func TestUpdaterPause(t *testing.T) {
	t.Parallel()
	u := newUpdaterHost(t, fakeTk("1.0.0", "1.0.0"))
	u.releases.publish(t, "v1.1.0", fakeTk("1.1.0", "1.1.0"))
	u.script("tk-server-job.sh", "pause")
	if logged, stops := u.run(); logged != "" || stops != 0 {
		t.Errorf("a paused run stopped the server %d times and logged %q", stops, logged)
	}
	u.serving("while paused", "1.0.0")
	u.script("tk-server-job.sh", "resume")

	// A run beside one that holds the lock does nothing.
	holder := exec.Command("/usr/bin/lockf", "-k", filepath.Join(u.svc, "updater.lock"), "sh", "-c", "touch '"+u.svc+"/held'; read _")
	stdin, err := holder.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the lock to be held", func() bool { return exists(filepath.Join(u.svc, "held")) })
	if logged, stops := u.run(); logged != "" || stops != 0 {
		t.Errorf("a run beside another stopped the server %d times and logged %q", stops, logged)
	}
	stdin.Close()
	holder.Wait()

	u.run()
	u.serving("after resuming", "1.1.0")
	logs(t, u.read("updater.log"), "updates are paused", "updates are resumed", "updating tk 1.0.0 to 1.1.0", "installed 1.1.0")
}

// updated waits for the updater's log to say what, as launchd runs it.
func updated(t *testing.T, log func() string, what string, within time.Duration) {
	t.Helper()
	for began := time.Now(); !strings.Contains(log(), what); time.Sleep(time.Second) {
		if time.Since(began) > within {
			t.Fatalf("the updater did not log %q within %s:\n%s", what, within, log())
		}
	}
}

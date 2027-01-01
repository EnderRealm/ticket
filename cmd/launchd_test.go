package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/EnderRealm/ticket/v8/pkg/ticket"
)

// The launchd tests run the scripts in deploy/launchd: the watchdog against a
// launchctl that answers as the real one was seen to, and, where it is asked
// for, every job under the real launchd. updater_test.go has the updater's.

const launchdLabel = "com.enderrealm.tk-rehearsal"

// jobPrint is launchctl print's description of a loaded job: its own fields,
// then blocks that repeat some of their names with values that mislead.
func jobPrint(own string) string {
	return "gui/501/" + launchdLabel + " = {\n\tactive count = 0\n\ttype = LaunchAgent\n" + own +
		"\n\tenvironment = {\n\t\tpid = 4242\n\t\tstate = running\n\t}\n" +
		"\n\tresource coalition = {\n\t\tID = 254666\n\t\tstate = active\n\t}\n\n\tjob state = exited\n}\n"
}

func TestServerWatchdog(t *testing.T) {
	const (
		grace   = 2 * time.Second
		stopped = "\tstate = not running\n\truns = 1\n\tpended nondemand spawn = inefficient\n\tlast terminating signal = Killed: 9\n"
		running = "\tstate = running\n\truns = 1\n\tpid = 70259\n\tlast exit code = (never exited)\n"
	)
	target := fmt.Sprintf("gui/%d/%s", os.Getuid(), launchdLabel)
	for _, c := range []struct {
		name string
		// print and kickstart are what the fake launchctl does. started is a
		// file the case may leave for its next print, and n the number of
		// prints so far.
		print, kickstart string
		// marker is how old the update marker is, if there is one.
		marker time.Duration
		kicks  bool
		log    []string
	}{
		{
			name:      "a loaded job with no process is started, once",
			print:     `if [ -e started ]; then cat running; else cat stopped; fi`,
			kickstart: `touch started`,
			kicks:     true,
			log:       []string{"state = not running, runs = 1, last terminating signal = Killed: 9, pended nondemand spawn = inefficient"},
		},
		{
			name:      "a job booted out as it is started",
			print:     `if [ -e started ]; then echo "Could not find service" >&2; exit 113; else cat stopped; fi`,
			kickstart: `touch started; echo "Could not find service" >&2; exit 113`,
			kicks:     true,
			log:       []string{"state = not running", "kickstart failed: Could not find service"},
		},
		{name: "a running job", print: `cat running`},
		{name: "a job that is not loaded", print: `echo "Could not find service" >&2; exit 113`},
		{name: "a job without a process only briefly", print: `if [ $((n % 3)) = 0 ]; then cat running; else cat stopped; fi`},
		{name: "a job launchd keeps restarting itself", print: `sed "s/runs = 1/runs = $n/" stopped`},
		{name: "a job stopped by an update", print: `cat stopped`, marker: time.Minute},
		{
			name:      "a job left stopped once its update ends",
			print:     `if [ $n = 30 ]; then rm marker; fi; if [ -e started ]; then cat running; else cat stopped; fi`,
			kickstart: `[ -e marker ] || touch started`,
			marker:    time.Minute,
			kicks:     true,
			log:       []string{"state = not running"},
		},
		{
			name:      "a job stopped by an update that died",
			print:     `if [ -e started ]; then cat running; else cat stopped; fi`,
			kickstart: `touch started`,
			marker:    20 * time.Minute,
			kicks:     true,
			log:       []string{"state = not running"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for name, content := range map[string]string{
				"running": jobPrint(running),
				"stopped": jobPrint(stopped),
				"launchctl": "#!/bin/bash\ncd '" + dir + "' || exit 1\necho \"$*\" >> calls\nn=$(grep -c ^print calls)\n" +
					"case $1 in\nprint) " + c.print + " ;;\nkickstart) " + c.kickstart + "\n;;\nesac\n",
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			marker := filepath.Join(dir, "marker")
			if c.marker > 0 {
				if err := os.WriteFile(marker, []byte("v1.0.0\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				began := time.Now().Add(-c.marker)
				if err := os.Chtimes(marker, began, began); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("bash", "../deploy/launchd/tk-server-watchdog.sh", launchdLabel, marker)
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "POLL=0.1", fmt.Sprintf("GRACE=%d", int(grace.Seconds())))
			var log strings.Builder
			cmd.Stdout, cmd.Stderr = &log, &log
			// Its sleep is a child that would hold the output open.
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			calls := func(verb string) []string {
				b, _ := os.ReadFile(filepath.Join(dir, "calls"))
				var got []string
				for _, line := range strings.Split(string(b), "\n") {
					if strings.HasPrefix(line, verb+" ") {
						got = append(got, line)
					}
				}
				return got
			}
			stop := func() {
				syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				cmd.Wait()
			}
			t.Cleanup(stop)
			if c.kicks {
				eventually(t, "a kickstart", func() bool { return len(calls("kickstart")) > 0 })
			}
			// Long enough for one more than there should be.
			time.Sleep(2 * grace)
			looks := len(calls("print"))
			eventually(t, "the watchdog to look again", func() bool { return len(calls("print")) > looks })
			stop()

			var want []string
			if c.kicks {
				want = []string{"kickstart " + target}
			}
			if got := calls("kickstart"); strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("kickstarts = %q, want %q\n%s", got, want, &log)
			}
			lines := strings.Split(trimNL(log.String()), "\n")
			if lines = lines[1:]; len(lines) != len(c.log) {
				t.Fatalf("the log has %d lines after its first, want %d:\n%s", len(lines), len(c.log), &log)
			}
			for i, line := range lines {
				if !regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d[+-]\d{4} kickstart`).MatchString(line) || !strings.Contains(line, c.log[i]) {
					t.Errorf("log line %q, want a time and %q", line, c.log[i])
				}
			}
		})
	}
}

// releaseTk builds tk as a release of version is built.
func releaseTk(t *testing.T, version string) []byte {
	t.Helper()
	// The tests move HOME, where go keeps its caches.
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "tk")
	cmd := exec.Command("go", "build", "-o", out, "-ldflags", "-X github.com/EnderRealm/ticket/v8/cmd.Version="+version, "..")
	cmd.Env = append(os.Environ(), "HOME="+u.HomeDir, "CGO_ENABLED=0")
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build tk %s: %v\n%s", version, err, msg)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// noteWriter adds numbered notes to one ticket through the server, without
// pause, until stop.
type noteWriter struct {
	id     string
	acked  map[string]bool
	failed int
	quit   chan struct{}
	done   chan struct{}
}

func writeNotes(url, id string) *noteWriter {
	w := &noteWriter{id: id, acked: map[string]bool{}, quit: make(chan struct{}), done: make(chan struct{})}
	client := &http.Client{Timeout: apiTimeout}
	go func() {
		defer close(w.done)
		for i := 0; ; i++ {
			select {
			case <-w.quit:
				return
			case <-time.After(50 * time.Millisecond):
			}
			text := fmt.Sprintf("note %d of %s", i, id)
			body, _ := json.Marshal(map[string]string{"id": id, "text": text})
			req, _ := http.NewRequest(http.MethodPost, url+"/api/ticket_add_note", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+maintenanceToken)
			resp, err := client.Do(req)
			if err != nil {
				w.failed++
				continue
			}
			_, err = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if err == nil && resp.StatusCode == http.StatusOK {
				w.acked[text] = true
			} else {
				w.failed++
			}
		}
	}()
	return w
}

// TestServerLaunchdJobs installs the jobs under the real launchd, with a label,
// a HOME, a store, a port and releases of its own. It needs a login session on a
// Mac, and up to fifteen minutes:
//
//	TK_LAUNCHD_TEST=1 go test ./cmd/ -run TestServerLaunchdJobs -v -timeout 30m
func TestServerLaunchdJobs(t *testing.T) {
	if os.Getenv("TK_LAUNCHD_TEST") == "" || runtime.GOOS != "darwin" {
		t.Skip("set TK_LAUNCHD_TEST=1 on a Mac to run it")
	}
	s := newCutoverStudio(t)
	label := fmt.Sprintf("%s.%d", launchdLabel, os.Getpid())
	watchdog, updater := label+"-watchdog", label+"-updater"
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	listen := strings.TrimPrefix(s.url, "http://")
	plist := filepath.Join(s.op, "Library", "LaunchAgents", label+".plist")
	if err := os.Rename(s.clients, filepath.Join(s.service, ".ticket", "server-clients.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(s.service, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.service, "bin", "loom"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	releases := newReleaseHost(t)
	first := releaseTk(t, "1.0.0")
	releases.publish(t, "v1.0.0", first)
	seed := filepath.Join(t.TempDir(), "tk")
	if err := os.WriteFile(seed, first, 0o755); err != nil {
		t.Fatal(err)
	}

	job := func(verb string) string {
		t.Helper()
		cmd := exec.Command("../deploy/launchd/tk-server-job.sh", verb)
		cmd.Env = append(os.Environ(), "SVC="+s.service, "LISTEN="+listen, "TK="+seed, "LABEL="+label, "RELEASES="+releases.URL)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("tk-server-job.sh %s: %v\n%s", verb, err, out)
		}
		t.Logf("%s: %s", verb, trimNL(string(out)))
		return string(out)
	}
	launchctl := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("launchctl", args...).CombinedOutput(); err != nil {
			t.Fatalf("launchctl %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	t.Cleanup(func() {
		for _, l := range []string{updater, watchdog, label} {
			exec.Command("launchctl", "bootout", domain+"/"+l).Run()
		}
	})
	// pid is the process launchd runs for a job, or 0.
	loaded := func(l string) (pid int, ok bool) {
		out, err := exec.Command("launchctl", "print", domain+"/"+l).Output()
		if m := regexp.MustCompile(`(?m)^\tpid = (\d+)$`).FindSubmatch(out); m != nil {
			pid, _ = strconv.Atoi(string(m[1]))
		}
		return pid, err == nil
	}
	pid := func(l string) int {
		p, _ := loaded(l)
		return p
	}
	servers := func() []string {
		out, _ := exec.Command("pgrep", "-f", "server --listen "+listen).Output()
		return strings.Fields(string(out))
	}
	healthy := func() bool {
		resp, err := http.Get(s.url + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}
	watchdogLog := func() string {
		b, _ := os.ReadFile(filepath.Join(s.service, "watchdog.log"))
		return string(b)
	}
	// back waits, for the minute it may take, for a server that is not the
	// process old, and requires it to be the only one and the maintenance owner.
	back := func(what string, old int) int {
		t.Helper()
		began := time.Now()
		for pid(label) == old || pid(label) == 0 || !healthy() {
			if time.Since(began) > time.Minute {
				t.Fatalf("%s: not answering after a minute\n%s", what, watchdogLog())
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Logf("%s: answering after %s", what, time.Since(began).Round(time.Second))
		now := pid(label)
		eventually(t, what+": the server to own maintenance", func() bool {
			st := apiMaintenance(t, s.url)
			return st.Owner && st.HolderPID == now && st.Cycles >= 2
		})
		if got := servers(); len(got) != 1 || got[0] != strconv.Itoa(now) {
			t.Errorf("%s: server processes %q, want only %d", what, got, now)
		}
		return now
	}
	bootout := func() {
		t.Helper()
		launchctl("bootout", domain+"/"+label)
		eventually(t, "the job to be unloaded", func() bool { _, ok := loaded(label); return !ok })
		if got := servers(); len(got) != 0 {
			t.Errorf("server processes %q after bootout", got)
		}
	}
	kill := func(l string) int {
		t.Helper()
		p := pid(l)
		if p == 0 {
			t.Fatalf("%s has no process to kill", l)
		}
		if err := syscall.Kill(p, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		return p
	}

	job("install")
	server := back("install", 0)
	if out := job("install"); !strings.Contains(out, "not restarted") || pid(label) != server {
		t.Errorf("a second install did not leave pid %d alone, now %d:\n%s", server, pid(label), out)
	}

	// Whether launchd or the watchdog restarts this one depends on whether
	// launchd is deferring starts at the time.
	server = back("killed", kill(label))

	// Without KeepAlive and RunAtLoad launchd never starts the job itself.
	bootout()
	for _, key := range []string{"KeepAlive", "RunAtLoad"} {
		if out, err := exec.Command("plutil", "-remove", key, plist).CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	recoveries := strings.Count(watchdogLog(), " kickstarting ")
	launchctl("bootstrap", domain, plist)
	back("never started by launchd", 0)
	server = back("killed, and not restarted by launchd", kill(label))
	if got := strings.Count(watchdogLog(), " kickstarting ") - recoveries; got != 2 {
		t.Errorf("the watchdog logged %d recoveries, want 2", got)
	}
	if out := job("install"); !strings.Contains(out, "differs") {
		t.Errorf("install did not say the definition differs:\n%s", out)
	}
	server = back("replaced by install", server)

	// The watchdog comes back too, and does not start a server booted out.
	old := kill(watchdog)
	for began := time.Now(); pid(watchdog) == 0 || pid(watchdog) == old; time.Sleep(200 * time.Millisecond) {
		if time.Since(began) > 90*time.Second {
			t.Fatal("the watchdog did not come back")
		}
	}
	bootout()
	before := watchdogLog()
	for began := time.Now(); time.Since(began) < 45*time.Second; time.Sleep(time.Second) {
		if _, ok := loaded(label); ok || healthy() || len(servers()) != 0 {
			t.Fatalf("something started the server after bootout\n%s", watchdogLog())
		}
	}
	if pid(watchdog) == 0 || watchdogLog() != before {
		t.Errorf("the watchdog has pid %d and its log changed after bootout:\n%s", pid(watchdog), watchdogLog())
	}
	launchctl("bootstrap", domain, plist)
	back("bootstrapped again", server)
	t.Logf("watchdog.log:\n%s", watchdogLog())

	// Updates, with clients at work throughout: writers, an agent's session
	// opened before the first one, and the CLI.
	updaterLog := func() string {
		b, _ := os.ReadFile(filepath.Join(s.service, "updater.log"))
		return string(b)
	}
	if got := updaterLog(); got != "" {
		t.Errorf("the updater logged something with nothing to install:\n%s", got)
	}
	version := func() string {
		resp, err := http.Get(s.url + "/healthz")
		if err != nil {
			return err.Error()
		}
		resp.Body.Close()
		return resp.Header.Get("Tk-Version")
	}
	const clients = 4
	var writers []*noteWriter
	for i := range clients {
		id := fmt.Sprintf("noted-%d", i)
		s.file("alpha", &ticket.Ticket{ID: id, Title: id, Type: ticket.TypeFeature, Status: ticket.StatusReady})
		writers = append(writers, writeNotes(s.url, "alpha/"+id))
	}
	laptop := t.TempDir()
	s.switchClient(laptop, "", map[string]string{"alpha": s.repos["alpha"]})
	session, _ := adapterSession(t, laptop, s.repos["alpha"])
	clientsWork := func(when string) {
		t.Helper()
		toolResultOK(t, session, "ticket_show", map[string]any{"id": "seed-session", "notes_limit": 1})
		if out, err := s.command(laptop, s.repos["alpha"], "show", "seed-session").CombinedOutput(); err != nil {
			t.Errorf("%s: tk show: %v\n%s", when, err, out)
		}
	}
	s.file("alpha", &ticket.Ticket{ID: "seed-session", Title: "Read by the session", Type: ticket.TypeFeature, Status: ticket.StatusReady})
	clientsWork("before an update")

	// launchd's own schedule starts this one.
	server = pid(label)
	recoveries = strings.Count(watchdogLog(), " kickstarting ")
	releases.publish(t, "v1.1.0", releaseTk(t, "1.1.0"))
	updated(t, updaterLog, "installed 1.1.0", 8*time.Minute)
	server = back("updated", server)
	if got := version(); got != "1.1.0" {
		t.Errorf("the server reports %q after the update, want 1.1.0", got)
	}
	clientsWork("after an update")

	releases.publish(t, "v1.2.0", []byte("#!/bin/sh\n[ \"$1\" = --version ] && echo 'tk version 1.2.0' && exit\necho 'no such release'\nexit 1\n"))
	launchctl("kickstart", domain+"/"+updater)
	updated(t, updaterLog, "tk 1.1.0 is back and answers", 8*time.Minute)
	server = back("put back", server)
	if got := version(); got != "1.1.0" || !strings.Contains(updaterLog(), "v1.2.0 did not come up and will not be tried again") {
		t.Errorf("the server reports %q after the failed update, want 1.1.0", got)
	}
	clientsWork("after a failed update")
	if got := strings.Count(watchdogLog(), " kickstarting ") - recoveries; got != 0 {
		t.Errorf("the watchdog started the server %d times during the updates", got)
	}

	failures := 0
	for _, w := range writers {
		close(w.quit)
		<-w.done
		failures += w.failed
		tk, err := s.project("alpha").Get(strings.TrimPrefix(w.id, "alpha/"))
		if err != nil {
			t.Fatal(err)
		}
		stored := map[string]int{}
		for _, n := range tk.Notes {
			if stored[n.Text]++; stored[n.Text] > 1 {
				t.Errorf("%q is stored more than once", n.Text)
			}
		}
		lost := 0
		for text := range w.acked {
			if stored[text] == 0 {
				lost++
			}
		}
		t.Logf("%s: %d writes acknowledged, %d failed, %d stored", w.id, len(w.acked), w.failed, len(tk.Notes))
		if lost > 0 || len(w.acked) == 0 {
			t.Errorf("%s: %d of %d acknowledged writes are not in the store", w.id, lost, len(w.acked))
		}
	}
	if failures == 0 {
		t.Error("no write met a stopped server, so the updates were not written through")
	}

	back("killed after the updates", kill(label))
	log := updaterLog()
	launchctl("kickstart", "-k", domain+"/"+updater)
	time.Sleep(5 * time.Second)
	if got := updaterLog(); got != log || version() != "1.1.0" {
		t.Errorf("a run after a failed release logged:\n%s", strings.TrimPrefix(got, log))
	}
	t.Logf("updater.log:\n%s", log)

	job("uninstall")
	job("uninstall")
	for _, l := range []string{label, watchdog, updater} {
		if _, ok := loaded(l); ok || exists(filepath.Join(filepath.Dir(plist), l+".plist")) {
			t.Errorf("%s is still installed after uninstall", l)
		}
	}
	if got := servers(); len(got) != 0 || !exists(filepath.Join(s.service, ".ticket", "server-clients.yaml")) || !exists(filepath.Join(s.service, "server.log")) {
		t.Errorf("after uninstall: server processes %q, or the service HOME was changed", got)
	}
}

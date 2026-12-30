package cmd

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The launchd tests run the scripts in deploy/launchd: the watchdog against a
// launchctl that answers as the real one was seen to, and, where it is asked
// for, both jobs under the real launchd.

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
		kicks            bool
		log              []string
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
			cmd := exec.Command("bash", "../deploy/launchd/tk-server-watchdog.sh", launchdLabel)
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

// TestServerLaunchdJobs installs both jobs under the real launchd, with a label,
// a HOME, a store and a port of its own. It needs a login session on a Mac, and
// several minutes:
//
//	TK_LAUNCHD_TEST=1 go test ./cmd/ -run TestServerLaunchdJobs -v
func TestServerLaunchdJobs(t *testing.T) {
	if os.Getenv("TK_LAUNCHD_TEST") == "" || runtime.GOOS != "darwin" {
		t.Skip("set TK_LAUNCHD_TEST=1 on a Mac to run it")
	}
	s := newCutoverStudio(t)
	label := fmt.Sprintf("%s.%d", launchdLabel, os.Getpid())
	watchdog := label + "-watchdog"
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

	job := func(verb string) string {
		t.Helper()
		cmd := exec.Command("../deploy/launchd/tk-server-job.sh", verb)
		cmd.Env = append(os.Environ(), "SVC="+s.service, "LISTEN="+listen, "TK="+filepath.Join(s.bin, "tk"), "LABEL="+label)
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
		for _, l := range []string{watchdog, label} {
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

	job("uninstall")
	job("uninstall")
	for _, l := range []string{label, watchdog} {
		if _, ok := loaded(l); ok || exists(filepath.Join(filepath.Dir(plist), l+".plist")) {
			t.Errorf("%s is still installed after uninstall", l)
		}
	}
	if got := servers(); len(got) != 0 || !exists(filepath.Join(s.service, ".ticket", "server-clients.yaml")) || !exists(filepath.Join(s.service, "server.log")) {
		t.Errorf("after uninstall: server processes %q, or the service HOME was changed", got)
	}
}

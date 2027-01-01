package cmd

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// browserEnv names the browser executable the hosted web tests run, ahead of
// any they find.
const browserEnv = "TK_TEST_BROWSER"

// browserWait bounds one wait for the page or the browser.
const browserWait = 20 * time.Second

// browser is a headless Chromium-family browser with one page open, driven over
// its DevTools pipe. It acts on what the page has rendered, with the mouse and
// keyboard events a person's would raise, and waits for a control to be
// there and usable before it uses it.
type browser struct {
	t       *testing.T
	in      *os.File
	out     *bufio.Reader
	outFile *os.File
	stderr  string
	session string
	lastID  int
	// refreshing has click act while a refresh of the page is in flight, which
	// it otherwise waits out.
	refreshing bool
}

// browserPath finds a browser. Without one a local run skips; CI fails, so it
// cannot stop covering the dashboard unnoticed.
func browserPath(t *testing.T) string {
	t.Helper()
	if path := os.Getenv(browserEnv); path != "" {
		return path
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome", "brave-browser", "microsoft-edge"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	// Puppeteer's builds come before the installed apps, one of which may be
	// the browser the developer has open. TestMain moved HOME, so the cache is
	// found through the account.
	var globs []string
	if u, err := user.Current(); err == nil {
		cache := filepath.Join(u.HomeDir, ".cache", "puppeteer")
		globs = append(globs,
			filepath.Join(cache, "chrome-headless-shell", "*", "*", "chrome-headless-shell"),
			filepath.Join(cache, "chrome", "*", "*", "chrome"),
			filepath.Join(cache, "chrome", "*", "*", "*.app", "Contents", "MacOS", "Google Chrome for Testing"))
	}
	for _, app := range []string{"Google Chrome", "Chromium", "Brave Browser", "Microsoft Edge"} {
		globs = append(globs, filepath.Join("/Applications", app+".app", "Contents", "MacOS", app))
	}
	for _, glob := range globs {
		if found, _ := filepath.Glob(glob); len(found) > 0 {
			return slices.Max(found)
		}
	}
	const missing = "no Chromium-family browser found: install one, or name its executable in " + browserEnv
	if os.Getenv("CI") != "" {
		t.Fatal(missing)
	}
	t.Skip(missing)
	return ""
}

func newBrowser(t *testing.T) *browser {
	t.Helper()
	path := browserPath(t)
	dir := t.TempDir()
	args := []string{
		"--headless", "--remote-debugging-pipe", "--user-data-dir=" + filepath.Join(dir, "profile"),
		"--no-first-run", "--no-default-browser-check", "--disable-extensions", "--disable-sync",
		"--disable-background-networking", "--disable-component-update", "--disable-breakpad",
		"--password-store=basic", "--use-mock-keychain",
		// The page needs only the test's own server.
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
	}
	if runtime.GOOS == "linux" {
		// CI images commonly deny the user namespaces the sandbox needs, and
		// the only page loaded is this repository's.
		args = append(args, "--no-sandbox", "--disable-dev-shm-usage")
	}
	stderr, err := os.Create(filepath.Join(dir, "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	childIn, in, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer childIn.Close()
	out, childOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer childOut.Close()
	cmd := exec.Command(path, append(args, "about:blank")...)
	cmd.Stderr = stderr
	cmd.ExtraFiles = []*os.File{childIn, childOut} // fds 3 and 4, where the pipe is read and written
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", path, err)
	}
	t.Cleanup(func() {
		// Its helper processes write to the profile, so it is not removable
		// until the whole group has gone.
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		cmd.Wait()
		for deadline := time.Now().Add(browserWait); !errors.Is(syscall.Kill(-cmd.Process.Pid, 0), syscall.ESRCH) && time.Now().Before(deadline); {
			time.Sleep(5 * time.Millisecond)
		}
		in.Close()
		out.Close()
	})

	b := &browser{t: t, in: in, out: bufio.NewReader(out), outFile: out, stderr: stderr.Name()}
	b.tab()
	return b
}

// tab opens another tab of the same browser profile and drives it from now
// on. It returns what goes back to the tab in use before.
func (b *browser) tab() (back func()) {
	b.t.Helper()
	before := b.session
	b.session = ""
	var target struct {
		TargetID string `json:"targetId"`
	}
	b.call("Target.createTarget", map[string]any{"url": "about:blank"}, &target)
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	b.call("Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &attached)
	b.session = attached.SessionID
	b.call("Runtime.enable", nil, nil)
	b.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 1400, "height": 1000, "deviceScaleFactor": 1, "mobile": false}, nil)
	return func() { b.session = before }
}

// call sends one DevTools command and decodes its result into out. An error
// the page never caught, reported while it waits, fails the test.
func (b *browser) call(method string, params map[string]any, out any) {
	b.t.Helper()
	b.lastID++
	msg, err := json.Marshal(struct {
		ID      int            `json:"id"`
		Method  string         `json:"method"`
		Params  map[string]any `json:"params,omitempty"`
		Session string         `json:"sessionId,omitempty"`
	}{b.lastID, method, params, b.session})
	if err != nil {
		b.t.Fatal(err)
	}
	b.outFile.SetReadDeadline(time.Now().Add(browserWait))
	_, err = b.in.Write(append(msg, 0))
	for err == nil {
		var raw []byte
		if raw, err = b.out.ReadBytes(0); err != nil {
			break
		}
		var reply struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err = json.Unmarshal(raw[:len(raw)-1], &reply); err != nil {
			break
		}
		if reply.Method == "Runtime.exceptionThrown" {
			b.t.Errorf("uncaught error in the page: %s", reply.Params)
		}
		if reply.ID != b.lastID {
			continue
		}
		if reply.Error != nil {
			b.t.Fatalf("browser %s: %s", method, reply.Error.Message)
		}
		if out != nil {
			if err := json.Unmarshal(reply.Result, out); err != nil {
				b.t.Fatalf("browser %s: %v\n%s", method, err, reply.Result)
			}
		}
		return
	}
	log, _ := os.ReadFile(b.stderr)
	b.t.Fatalf("browser %s: %v\n%s", method, err, log)
}

// pageFind is the page side of the driver: the visible elements matching a
// selector whose text or label contains text, and whether the page is still
// drawing what a read will replace.
const pageFind = `
const find = (selector, text = '') => [...document.querySelectorAll(selector)].filter(e =>
  e.checkVisibility({visibilityProperty: true}) && (e.innerText + ' ' + (e.ariaLabel || '')).includes(text))
const refreshing = () => Boolean(document.querySelector('#refresh.loading'))
const reading = () => refreshing() ||
  find('#detail [role=status]', 'Loading ticket').length > 0
`

// eval decodes the value of a JavaScript expression, awaited, into out.
func (b *browser) eval(expression string, out any) {
	b.t.Helper()
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception json.RawMessage `json:"exceptionDetails"`
	}
	b.call("Runtime.evaluate", map[string]any{
		"expression": "(() => {" + pageFind + "return (" + expression + ")})()", "returnByValue": true, "awaitPromise": true,
	}, &r)
	if r.Exception != nil {
		b.t.Fatalf("evaluate %s: %s", expression, r.Exception)
	}
	if err := json.Unmarshal(r.Result.Value, out); err != nil {
		b.t.Fatalf("evaluate %s: %v: %s", expression, err, r.Result.Value)
	}
}

// js is v as a JavaScript literal.
func js(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(data)
}

// until waits for try to succeed, and fails the test with what the page shows
// when it does not.
func (b *browser) until(what string, try func() bool) {
	b.t.Helper()
	for deadline := time.Now().Add(browserWait); !try(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			var page string
			b.eval("location.href + '\\n' + (document.querySelector('dialog[open]') || document.body).innerText", &page)
			b.t.Fatalf("timed out waiting for %s; the page shows\n%s", what, page)
		}
	}
}

// open loads url as a new visit, with nothing the page held in memory.
func (b *browser) open(url string) {
	b.t.Helper()
	b.call("Page.navigate", map[string]any{"url": "about:blank"}, nil)
	b.call("Page.navigate", map[string]any{"url": url}, nil)
}

// reload loads the same address again, as the browser's own button does.
func (b *browser) reload() {
	b.t.Helper()
	var set bool
	b.eval("window.beforeReload = true", &set)
	b.call("Page.reload", nil, nil)
	b.until("the page to reload", func() bool {
		var loaded bool
		b.eval("!window.beforeReload && document.readyState === 'complete'", &loaded)
		return loaded
	})
}

// text is what the visible elements matching selector read, or "" for none.
func (b *browser) text(selector string) string {
	b.t.Helper()
	var text string
	b.eval("find("+js(selector)+").map(e => e.innerText).join('\\n')", &text)
	return text
}

// shows waits until the elements matching selector read every one of wants,
// and returns their text.
func (b *browser) shows(selector string, wants ...string) string {
	b.t.Helper()
	var text string
	b.until(selector+" to show "+strings.Join(wants, " | "), func() bool {
		text = b.text(selector)
		return text != "" && !slices.ContainsFunc(wants, func(want string) bool { return !strings.Contains(text, want) })
	})
	return text
}

// gone waits until nothing visible matches selector.
func (b *browser) gone(selector string) {
	b.t.Helper()
	b.until(selector+" to go", func() bool { return b.text(selector) == "" })
}

// click presses the one element matching selector and text, once the page has
// drawn it, enabled it and left nothing over it. With b.refreshing set, a
// refresh has to be in flight when it does.
func (b *browser) click(selector, text string) {
	b.t.Helper()
	wait := "reading()"
	if b.refreshing {
		wait = "!refreshing()"
	}
	var at []float64
	b.until("a clickable "+selector+" "+strconv.Quote(text), func() bool {
		b.eval(`(() => {
			const [e, ...others] = find(`+js(selector)+`, `+js(text)+`)
			if (!e || others.length || e.matches(':disabled') || `+wait+`) return []
			e.scrollIntoView({block: 'nearest'})
			const box = e.getBoundingClientRect()
			const at = [box.x + box.width / 2, box.y + box.height / 2]
			return e.contains(document.elementFromPoint(...at)) ? at : []
		})()`, &at)
		return len(at) == 2
	})
	for _, event := range []string{"mousePressed", "mouseReleased"} {
		b.call("Input.dispatchMouseEvent", map[string]any{"type": event, "x": at[0], "y": at[1], "button": "left", "clickCount": 1}, nil)
	}
}

// fill replaces what the field matching selector holds with text.
func (b *browser) fill(selector, text string) {
	b.t.Helper()
	b.click(selector, "")
	b.call("Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": "a", "commands": []string{"selectAll"}}, nil)
	b.call("Input.insertText", map[string]any{"text": text}, nil)
	if got := b.value(selector); got != text {
		b.t.Fatalf("%s holds %q after typing %q", selector, got, text)
	}
}

// value is what the field matching selector holds.
func (b *browser) value(selector string) string {
	b.t.Helper()
	var value string
	b.eval("find("+js(selector)+")[0]?.value ?? ''", &value)
	return value
}

// choose picks the option of a select by its value. The list a browser opens
// for one is outside the page, so this makes the choice and raises the events
// it would.
func (b *browser) choose(selector, value string) {
	b.t.Helper()
	b.until(selector+" to offer "+value, func() bool {
		var chosen bool
		b.eval(`(() => {
			const [e] = find(`+js(selector)+`)
			if (!e || e.matches(':disabled') || ![...e.options].some(o => o.value === `+js(value)+`)) return false
			e.value = `+js(value)+`
			for (const type of ['input', 'change']) e.dispatchEvent(new Event(type, {bubbles: true}))
			return true
		})()`, &chosen)
		return chosen
	})
}

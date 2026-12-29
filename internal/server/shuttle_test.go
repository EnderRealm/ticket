package server

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func shuttleCall(t *testing.T, base, origin, path, token, host string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+"/api/shuttle/"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+clientToken)
	req.Header.Set("X-Weaver-Shuttle-Origin", origin)
	req.Header.Set("X-Weaver-Shuttle-Token", token)
	req.Header.Set("X-Weaver-Shuttle-Host", host)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Error("Shuttle response must not be cached")
	}
	return resp.StatusCode, string(b)
}

func TestWeaverShuttle(t *testing.T) {
	const credential = "separate-shuttle-token"
	var calls atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+credential || r.Header.Get("X-Weaver-Shuttle-Token") != "" ||
			r.Header.Get("Cookie") != "" || strings.Contains(r.URL.String(), credential) {
			t.Error("unexpected credentials")
		}
		switch r.URL.RequestURI() {
		case "/v2/service":
			fmt.Fprint(w, `{"contract_version":"weft-service/v2","host_id":"h-studio-01234567","as_of":18,"service":{"host_name":"studio","service_versions":["weft-service/v2"],"capabilities":[{"id":"history","state":"served"}]}}`)
		case "/v2/runs?before=r-2":
			fmt.Fprint(w, `{"contract_version":"weft-service/v2","host_id":"h-studio-01234567","as_of":19,"runs":[],"page":{"next_before":null}}`)
		case "/v2/queue":
			w.WriteHeader(501)
			fmt.Fprintf(w, `{"contract_version":"weft-service/v2","error":{"code":"not_served","message":"queue unavailable %s"}}`, credential)
		case "/v2/questions":
			w.WriteHeader(403)
		case "/v2/runs":
			http.Redirect(w, r, "/v2/service", 302)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
		}
	}))
	defer host.Close()
	root, ms := fixture(t)
	disabled := start(t, root, ms)
	if status, _ := shuttleCall(t, disabled.url, host.URL, "service", credential, ""); status != 503 {
		t.Errorf("disabled status %d", status)
	}
	disabled.stop()
	srv := start(t, root, ms, WithShuttle(host.URL+"/"))
	if status, body := apiGet(t, srv.url, ownerToken, "/api/dashboard"); status != 200 || !strings.Contains(string(body), host.URL) {
		t.Fatal("missing configured origin")
	}
	if code, _ := request(t, http.MethodGet, srv.url+"/api/shuttle/service", "", nil); code != 401 {
		t.Errorf("anonymous discovery %d", code)
	}
	for _, tc := range []struct {
		origin, path, token, host string
		status                    int
		want                      string
	}{
		{host.URL, "service", "", "", 400, "shuttle_token"},
		{host.URL, "service", clientToken, "", 400, "shuttle_token"},
		{"http://other.invalid", "service", credential, "", 409, "shuttle_changed"},
		{host.URL, "report-token", credential, "", 404, "unknown_operation"},
		{host.URL, "runs?before=x&url=no", credential, "", 404, "unknown_operation"},
		{host.URL, "service", credential, "", 200, "history"},
		{host.URL, "runs?before=r-2", credential, "h-studio-01234567", 200, "next_before"},
		{host.URL, "service", credential, "h-previous", 409, "shuttle_changed"},
		{host.URL, "queue", credential, "", 501, "shuttle_not_served"},
		{host.URL, "questions", credential, "", 502, "shuttle_token"},
		{host.URL, "runs", credential, "", 502, "shuttle_incompatible"},
	} {
		code, body := shuttleCall(t, srv.url, tc.origin, tc.path, tc.token, tc.host)
		if code != tc.status || !strings.Contains(body, tc.want) || strings.Contains(body, credential) {
			t.Errorf("%s: %d %s", tc.path, code, body)
		}
	}
	if got := calls.Load(); got != 6 {
		t.Errorf("upstream calls = %d", got)
	}
	if code, _ := apiGet(t, srv.url, clientToken, "/api/dashboard"); code != 200 {
		t.Fatal("Shuttle failure affected Ticket")
	}
}

func TestWeaverShuttleOrigin(t *testing.T) {
	for _, origin := range []string{"//host", "ftp://host", "http://user@host", "http://host/path", "https://host?a", "https://host#secret"} {
		if err := WithShuttle(origin)(&api{}); err == nil {
			t.Errorf("accepted %s", origin)
		}
	}
}

func TestWeaverShuttleActions(t *testing.T) {
	var posts atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const base = `"contract_version":"weft-service/v2","host_id":"h-real","as_of":9`
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /v2/service":
			fmt.Fprint(w, "{"+base+"}")
		case "POST /v2/runs/r-1/resume":
			b, _ := io.ReadAll(r.Body)
			if r.Header.Get("Idempotency-Key") != "operation-1" || string(b) != `{"contract_version":"weft-service/v2","revision":8}` {
				t.Error("lost operation identity or command body")
			}
			if posts.Add(1) > 1 {
				w.Header().Set("Idempotent-Replayed", "true")
			}
			w.WriteHeader(202)
			fmt.Fprint(w, "{"+base+`,"entry":{"state":"waiting"}}`)
		case "GET /v2/runs/r-1/output?segment=1&stage=review&occurrence=2&attempt=3":
			fmt.Fprint(w, "{"+base+`,"output":{}}`)
		case "POST /v2/runs/r-1/stop":
			w.WriteHeader(409)
			fmt.Fprint(w, `{"contract_version":"weft-service/v2","error":{"code":"revision_conflict","message":"run changed"}}`)
		default:
			t.Errorf("unexpected dispatch %s %s", r.Method, r.URL)
		}
	}))
	defer host.Close()
	root, ms := fixture(t)
	srv := start(t, root, ms, WithShuttle(host.URL))
	post := func(action, expected string, want int, replay bool) {
		t.Helper()
		req, err := http.NewRequest("POST", srv.url+"/api/shuttle/runs/r-1/"+action, strings.NewReader(`{"contract_version":"weft-service/v2","revision":8}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+ownerToken)
		req.Header.Set("X-Weaver-Shuttle-Origin", host.URL)
		req.Header.Set("X-Weaver-Shuttle-Token", "shuttle-only")
		req.Header.Set("X-Weaver-Shuttle-Host", expected)
		req.Header.Set("Idempotency-Key", "operation-1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want || (resp.Header.Get("Idempotent-Replayed") == "true") != replay {
			t.Errorf("POST %s: %d %s", action, resp.StatusCode, b)
		}
	}
	post("resume", "h-other", 409, false)
	post("resume", "", 400, false)
	post("dismiss", "h-real", 404, false)
	post("stop", "h-real", 409, false)
	post("resume", "h-real", 202, false)
	post("resume", "h-real", 202, true)
	if posts.Load() != 2 {
		t.Error("host mismatch reached command")
	}
	if code, _ := shuttleCall(t, srv.url, host.URL, "runs/r-1/output?segment=1&stage=review&occurrence=2&attempt=3", "shuttle-only", "h-real"); code != 200 {
		t.Error("output status", code)
	}
}

func TestWeaverShuttleTickets(t *testing.T) {
	const base = `"contract_version":"weft-service/v2","host_id":"h-real","as_of":9`
	var seen []string
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/service" {
			body, _ := io.ReadAll(r.Body)
			seen = append(seen, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Idempotency-Key")+string(body)))
		}
		fmt.Fprint(w, "{"+base+"}")
	}))
	defer host.Close()
	root, ms := fixture(t)
	srv := start(t, root, ms, WithShuttle(host.URL))
	const body = `{"contract_version":"weft-service/v2","action":"keep","read_updated":"2026-12-28T10:00:00.000Z"}`
	for _, tc := range []struct {
		method, path string
		admitted     bool
	}{
		{"GET", "tickets?project=loom-2", true},
		{"GET", "tickets/loom/a-1.b_C", true},
		{"GET", "tickets/loom/a-1/rework-rounds", true},
		{"POST", "tickets/loom/a-1/report", true},
		{"POST", "tickets/loom/a-1/correct", true},

		{"GET", "tickets", false},
		{"GET", "tickets?project=", false},
		{"GET", "tickets?project=_root", false},
		{"GET", "tickets?project=Loom", false},
		{"GET", "tickets?project=loom&project=warp", false},
		{"GET", "tickets?project=loom&status=ready", false},
		{"GET", "tickets?project=loom%26x", false},
		{"POST", "tickets?project=loom", false},
		{"GET", "tickets/loom", false},
		{"GET", "tickets/_root/a-1", false},
		{"GET", "tickets/loom/a-1?full=1", false},
		{"GET", "tickets/loom/%2e%2e", false},
		{"GET", "tickets/loom/a%2Fb", false},
		{"GET", "tickets/loom/a-1/report", false},
		{"GET", "tickets/loom/a-1/correct", false},
		{"POST", "tickets/loom/a-1", false},
		{"POST", "tickets/loom/a-1/rework-rounds", false},
		{"POST", "tickets/loom/a-1/report?force=1", false},
		{"POST", "tickets/loom/a-1/test", false},
		{"POST", "tickets/loom/a-1/edit", false},
		{"PUT", "tickets/loom/a-1/report", false},
	} {
		var sent io.Reader
		if tc.method != http.MethodGet {
			sent = strings.NewReader(body)
		}
		req, err := http.NewRequest(tc.method, srv.url+"/api/shuttle/"+tc.path, sent)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+ownerToken)
		req.Header.Set("X-Weaver-Shuttle-Origin", host.URL)
		req.Header.Set("X-Weaver-Shuttle-Token", "shuttle-only")
		req.Header.Set("X-Weaver-Shuttle-Host", "h-real")
		req.Header.Set("Idempotency-Key", "operation-1")
		seen = nil
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if !tc.admitted {
			if resp.StatusCode < 400 || len(seen) != 0 {
				t.Errorf("%s %s: %d reached Shuttle as %q", tc.method, tc.path, resp.StatusCode, seen)
			}
			continue
		}
		want := tc.method + " /v2/" + tc.path
		if tc.method == http.MethodPost {
			want += " operation-1" + body
		}
		if resp.StatusCode != 200 || len(seen) != 1 || seen[0] != want {
			t.Errorf("%s %s: %d forwarded %q", tc.method, tc.path, resp.StatusCode, seen)
		}
	}
}

package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const shuttleContract = "weft-service/v2"

// WithShuttle pins the origin at startup. A browser supplies a distinct
// credential for this origin, never a destination or the tk bearer.
func WithShuttle(origin string) Option {
	return func(a *api) error {
		if origin == "" {
			return nil
		}
		u, err := url.Parse(origin)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
			u.User != nil || (u.Path != "" && u.Path != "/") || strings.ContainsAny(origin, "?#") {
			return fmt.Errorf("server: --shuttle-url must be an HTTP(S) origin without credentials, path, query or fragment")
		}
		a.shuttleOrigin = u.Scheme + "://" + u.Host
		return nil
	}
}

var shuttleID = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

var shuttleNotebook = regexp.MustCompile(`^observers/[a-zA-Z0-9_-]{1,64}/[a-zA-Z0-9_-]{1,64}/entries(/[a-zA-Z0-9_-]{1,64})?$`)
var shuttleBook = regexp.MustCompile(`^books/[a-zA-Z0-9_-]+/[a-zA-Z0-9_-]+$`)
var shuttleRun = regexp.MustCompile(`^runs/([A-Za-z0-9-]{1,64})(?:/(answer|resume|stop|fresh|output))?$`)

// The project half is the contract's grammar, which is the one tk registers
// names under (project.NamePattern). Shuttle serves no other name.
var shuttleTicket = regexp.MustCompile(`^tickets/[a-z0-9][a-z0-9-]*/[A-Za-z0-9_-][A-Za-z0-9._-]*(?:/(report|correct|rework-rounds))?$`)
var shuttleTickets = regexp.MustCompile(`^project=[a-z0-9][a-z0-9-]*$`)
var shuttleOutput = regexp.MustCompile(`^segment=[0-9]+&stage=[a-zA-Z0-9_-]+&occurrence=[0-9]+&attempt=[0-9]+$`)
var operationID = regexp.MustCompile(`^[A-Za-z0-9-]{1,128}$`)

func shuttlePath(r *http.Request) string {
	resource := r.PathValue("resource")
	if m := shuttleRun.FindStringSubmatch(resource); m != nil {
		switch m[2] {
		case "":
			if r.Method == http.MethodGet && r.URL.RawQuery == "" {
				return "/v2/" + resource
			}
		case "output":
			if r.Method == http.MethodGet && shuttleOutput.MatchString(r.URL.RawQuery) {
				return "/v2/" + resource + "?" + r.URL.RawQuery
			}
		default:
			if r.Method == http.MethodPost && r.URL.RawQuery == "" {
				return "/v2/" + resource
			}
		}
		return ""
	}
	if m := shuttleTicket.FindStringSubmatch(resource); m != nil {
		method := http.MethodGet
		if m[1] == "report" || m[1] == "correct" {
			method = http.MethodPost
		}
		if r.Method == method && r.URL.RawQuery == "" {
			return "/v2/" + resource
		}
		return ""
	}
	if r.Method != http.MethodGet {
		return ""
	}
	if resource == "tickets" && shuttleTickets.MatchString(r.URL.RawQuery) {
		return "/v2/tickets?" + r.URL.RawQuery
	}
	if r.URL.RawQuery != "" {
		if resource != "runs" {
			return ""
		}
		before := r.URL.Query().Get("before")
		if !shuttleID.MatchString(before) || r.URL.RawQuery != "before="+before {
			return ""
		}
		return "/v2/runs?before=" + before
	}
	switch resource {
	case "service", "runs", "queue", "questions", "books", "observers":
		return "/v2/" + resource
	}
	if shuttleBook.MatchString(resource) || shuttleNotebook.MatchString(resource) {
		return "/v2/" + resource
	}
	return ""
}

var shuttleHTTP = &http.Client{
	Timeout:       20 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (a *api) shuttle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if a.shuttleOrigin == "" {
		writeError(w, http.StatusServiceUnavailable, kindNotServed, "Shuttle is not configured on this Ticket server.")
		return
	}
	path := shuttlePath(r)
	if path == "" {
		writeError(w, http.StatusNotFound, kindUnknownOperation, "Unknown Shuttle operation.")
		return
	}
	token := strings.TrimSpace(r.Header.Get("X-Weaver-Shuttle-Token"))
	if token == "" || "Bearer "+token == r.Header.Get("Authorization") {
		writeError(w, http.StatusBadRequest, "shuttle_token", "Enter a separate Shuttle token in Settings.")
		return
	}
	if r.Header.Get("X-Weaver-Shuttle-Origin") != a.shuttleOrigin {
		writeError(w, http.StatusConflict, "shuttle_changed", "Shuttle’s address changed. Refresh and check Settings.")
		return
	}
	var payload io.Reader
	if r.Method == http.MethodPost {
		host, key := r.Header.Get("X-Weaver-Shuttle-Host"), r.Header.Get("Idempotency-Key")
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 512<<10))
		if !shuttleID.MatchString(host) || !operationID.MatchString(key) || err != nil || !json.Valid(body) {
			writeError(w, http.StatusBadRequest, kindBadRequest, "A Shuttle action needs a host, operation ID and JSON body.")
			return
		}
		// Resolve the host before addressing a run. The same run ID can exist
		// on a replacement host at the configured origin.
		if !a.relayShuttle(w, r, token, http.MethodGet, "/v2/service", nil, true) {
			return
		}
		payload = bytes.NewReader(body)
	}
	a.relayShuttle(w, r, token, r.Method, path, payload, false)
}

func (a *api) relayShuttle(w http.ResponseWriter, r *http.Request, token, method, path string, payload io.Reader, probe bool) bool {
	upstream, err := http.NewRequestWithContext(r.Context(), method, a.shuttleOrigin+path, payload)
	if err != nil {
		writeError(w, http.StatusBadRequest, kindBadRequest, "Invalid Shuttle request.")
		return false
	}
	upstream.Header.Set("Authorization", "Bearer "+token)
	upstream.Header.Set("Accept", "application/json")
	if method == http.MethodPost {
		upstream.Header.Set("Content-Type", "application/json")
		upstream.Header.Set("Idempotency-Key", r.Header.Get("Idempotency-Key"))
	}
	resp, err := shuttleHTTP.Do(upstream)
	if err != nil {
		writeError(w, http.StatusBadGateway, kindUnavailable, "Could not reach Shuttle.")
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		writeError(w, http.StatusBadGateway, "shuttle_token", "Shuttle refused its token. Check Settings.")
		return false
	}
	const limit = 16 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit {
		writeError(w, http.StatusBadGateway, kindUnreadable, "The Shuttle response is incomplete or too large.")
		return false
	}
	var envelope struct {
		Version string `json:"contract_version"`
		Host    string `json:"host_id"`
		AsOf    *int64 `json:"as_of"`
		Error   struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &envelope) != nil || envelope.Version != shuttleContract {
		writeError(w, http.StatusBadGateway, "shuttle_incompatible", "This host did not return a Shuttle v2 response.")
		return false
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode >= 400 && envelope.Error.Code != "" && envelope.Error.Message != "" {
			writeError(w, resp.StatusCode, "shuttle_"+envelope.Error.Code, strings.ReplaceAll(envelope.Error.Message, token, "[redacted]"))
		} else {
			writeError(w, http.StatusBadGateway, kindUnavailable, "Shuttle refused the request.")
		}
		return false
	}
	if envelope.Host == "" || envelope.AsOf == nil || *envelope.AsOf < 0 {
		writeError(w, http.StatusBadGateway, kindUnreadable, "Shuttle returned an invalid response.")
		return false
	}
	if expected := r.Header.Get("X-Weaver-Shuttle-Host"); expected != "" && expected != envelope.Host {
		writeError(w, http.StatusConflict, "shuttle_changed", "Shuttle changed host. Refresh to reconnect.")
		return false
	}
	if !probe {
		w.Header().Set("Content-Type", "application/json")
		if resp.Header.Get("Idempotent-Replayed") == "true" {
			w.Header().Set("Idempotent-Replayed", "true")
		}
		w.WriteHeader(resp.StatusCode)
		w.Write(body)
	}
	return true
}

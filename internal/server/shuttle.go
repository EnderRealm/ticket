package server

import (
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

func shuttlePath(r *http.Request) string {
	resource := r.PathValue("resource")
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
	case "service", "runs", "queue", "questions":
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
	upstream, err := http.NewRequestWithContext(r.Context(), http.MethodGet, a.shuttleOrigin+path, nil)
	if err != nil {
		writeError(w, http.StatusBadRequest, kindBadRequest, "Invalid Shuttle request.")
		return
	}
	upstream.Header.Set("Authorization", "Bearer "+token)
	upstream.Header.Set("Accept", "application/json")
	resp, err := shuttleHTTP.Do(upstream)
	if err != nil {
		writeError(w, http.StatusBadGateway, kindUnavailable, "Could not reach Shuttle.")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		writeError(w, http.StatusBadGateway, "shuttle_token", "Shuttle refused its token. Check Settings.")
		return
	}
	const limit = 16 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit {
		writeError(w, http.StatusBadGateway, kindUnreadable, "The Shuttle response is incomplete or too large.")
		return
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
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode >= 400 && envelope.Error.Code != "" && envelope.Error.Message != "" {
			writeError(w, resp.StatusCode, "shuttle_"+envelope.Error.Code, strings.ReplaceAll(envelope.Error.Message, token, "[redacted]"))
		} else {
			writeError(w, http.StatusBadGateway, kindUnavailable, "Shuttle refused the request.")
		}
		return
	}
	if envelope.Host == "" || envelope.AsOf == nil || *envelope.AsOf < 0 {
		writeError(w, http.StatusBadGateway, kindUnreadable, "Shuttle returned an invalid response.")
		return
	}
	if expected := r.Header.Get("X-Weaver-Shuttle-Host"); expected != "" && expected != envelope.Host {
		writeError(w, http.StatusConflict, "shuttle_changed", "Shuttle changed host. Refresh to reconnect.")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
}

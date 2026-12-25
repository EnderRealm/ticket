package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// WithLoom opts this server into local Loom reports and knowledge review.
// No request chooses an executable, database or working directory.
func WithLoom(path string) Option {
	return func(a *api) error {
		if path == "" {
			return nil
		}
		info, err := os.Stat(path)
		if !filepath.IsAbs(path) || err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return fmt.Errorf("server: --loom-bin must be an absolute path to an executable")
		}
		a.loomBin = path
		a.loomSlots = make(chan struct{}, 4)
		return nil
	}
}

type loomQuery struct {
	Projects []string `json:"projects"`
	Agent    string   `json:"agent"`
	Session  string   `json:"session"`
	Run      string   `json:"run"`
	Since    string   `json:"since"`
	Until    string   `json:"until"`
	Cursor   string   `json:"cursor"`
}

func (q loomQuery) args(resource string) []string {
	args := []string{resource}
	switch resource {
	case "sessions", "cost-report":
		// Omitting --project altogether would request the entire store.
		if len(q.Projects) == 0 || q.Agent != "" || q.Session != "" || q.Run != "" {
			return nil
		}
		for _, project := range q.Projects {
			if strings.TrimSpace(project) == "" {
				return nil
			}
			if resource == "sessions" {
				args = append(args, "--project="+project)
			}
		}
	case "session-report":
		if q.Agent == "" || q.Session == "" || q.Run != "" || len(q.Projects) != 0 {
			return nil
		}
		args = append(args, "--agent="+q.Agent, "--session="+q.Session)
	case "run-report":
		if q.Run == "" || q.Agent != "" || q.Session != "" || len(q.Projects) != 0 || q.Since != "" || q.Until != "" || q.Cursor != "" {
			return nil
		}
		return append(args, "--run="+q.Run)
	default:
		return nil
	}
	if q.Since != "" {
		args = append(args, "--since="+q.Since)
	}
	if q.Until != "" {
		args = append(args, "--until="+q.Until)
	}
	if resource == "cost-report" {
		if q.Cursor != "" {
			return nil
		}
		return args
	}
	if q.Cursor != "" {
		args = append(args, "--cursor="+q.Cursor)
	}
	return append(args, "--limit=1000")
}

func (a *api) loom(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if a.loomBin == "" {
		writeError(w, http.StatusServiceUnavailable, kindNotServed, "Loom is not configured on this Ticket server.")
		return
	}
	if r.PathValue("operation") != "" {
		a.knowledge(w, r)
		return
	}
	var q loomQuery
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if r.URL.RawQuery != "" || decoder.Decode(&q) != nil || decoder.Decode(new(any)) != io.EOF {
		writeError(w, http.StatusBadRequest, kindBadRequest, "Expected a Loom report selection.")
		return
	}
	args := q.args(r.PathValue("resource"))
	if len(args) == 0 || strings.ContainsRune(strings.Join(args, ""), 0) {
		writeError(w, http.StatusBadRequest, kindBadRequest, "Unknown Loom report or invalid selection.")
		return
	}

	a.serveLoom(w, r, args, nil, q.Projects)
}

func (a *api) serveLoom(w http.ResponseWriter, r *http.Request, args []string, input []byte, projects []string) {
	timeout := 25 * time.Second
	if len(input) > 0 {
		// The writer can wait 30 seconds on its lock before a filing and push.
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	select {
	case a.loomSlots <- struct{}{}:
		defer func() { <-a.loomSlots }()
	case <-ctx.Done():
		writeError(w, http.StatusGatewayTimeout, "loom_timeout", "Loom is busy. Retry the report.")
		return
	}
	data, ok := a.loomReport(ctx, args, input)
	if ok && args[0] == "cost-report" {
		data, ok = scopeCosts(data, projects)
	}
	if !ok {
		if len(input) > 0 {
			writeError(w, http.StatusBadGateway, "loom_unconfirmed", "Loom did not confirm the decision. Reload the record and check any ticket filing before retrying.")
			return
		}
		writeError(w, http.StatusBadGateway, "loom_unavailable", "Loom could not return this report. Check the server’s Loom installation and store.")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

// cost-report takes time bounds but has no project flag. A session can
// span projects, so the invocation's qualified ticket owns its cost.
func scopeCosts(data []byte, projects []string) ([]byte, bool) {
	var report struct {
		Since string            `json:"since"`
		Until string            `json:"until"`
		Runs  []json.RawMessage `json:"runs"`
	}
	if json.Unmarshal(data, &report) != nil || report.Runs == nil {
		return nil, false
	}
	selected := make(map[string]bool)
	for _, p := range projects {
		selected[p] = true
	}
	rows := report.Runs[:0]
	for _, row := range report.Runs {
		var r struct {
			Ticket string `json:"ticket"`
		}
		if json.Unmarshal(row, &r) != nil {
			return nil, false
		}
		project, id, ok := strings.Cut(r.Ticket, "/")
		if ok && id != "" && selected[project] {
			rows = append(rows, row)
		}
	}
	report.Runs = rows
	scoped, err := json.Marshal(report)
	return scoped, err == nil
}

func (a *api) loomReport(ctx context.Context, args []string, input []byte) ([]byte, bool) {
	const maxReport = 16 << 20
	cmd := exec.CommandContext(ctx, a.loomBin, args...)
	if len(input) > 0 {
		cmd.Stdin = bytes.NewReader(input)
	}
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(out, maxReport+1))
	if err != nil || len(data) > maxReport {
		cmd.Process.Kill()
		cmd.Wait()
		return nil, false
	}
	exit := cmd.Wait()
	if ctx.Err() != nil || !json.Valid(data) {
		return nil, false
	}
	// Exit 1 can carry a structured refusal, partial filing or missing
	// report. Never forward command stderr.
	if exit != nil {
		var status struct {
			State string `json:"state"`
		}
		if cmd.ProcessState.ExitCode() != 1 || json.Unmarshal(data, &status) != nil {
			return nil, false
		}
		switch status.State {
		case "not_found", "unavailable":
		case "refused", "failed", "partial":
			if args[0] != "knowledge" {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	return data, true
}

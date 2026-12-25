package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// Review bodies go to Loom's stdin intact. Loom checks the revision,
// duplicate token and permitted transition under its own writer lock.
func knowledgeCommand(op string, body []byte) ([]string, []byte) {
	args := []string{"knowledge", op}
	if op == "review" {
		var decision struct {
			Action   string `json:"action"`
			Ref      string `json:"ref"`
			Revision string `json:"revision"`
		}
		if json.Unmarshal(body, &decision) != nil || decision.Ref == "" || decision.Revision == "" {
			return nil, nil
		}
		switch decision.Action {
		case "validate", "reject", "restore", "edit", "copy_to_universal", "file":
			return args, body
		}
		return nil, nil
	}
	var q struct {
		Projects []string `json:"projects"`
		Ref      string   `json:"ref"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&q) != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, nil
	}
	switch op {
	case "list":
		if q.Ref != "" {
			return nil, nil
		}
		// A workspace without projects can still read universal artifacts.
		args = append(args, "--scope=universal")
		for _, p := range q.Projects {
			if strings.TrimSpace(p) == "" || strings.ContainsRune(p, 0) {
				return nil, nil
			}
			args = append(args, "--scope="+p)
		}
		return args, nil
	case "show", "duplicates":
		if q.Ref != "" && len(q.Projects) == 0 && !strings.ContainsRune(q.Ref, 0) {
			return append(args, "--", q.Ref), nil
		}
	}
	return nil, nil
}

func (a *api) knowledge(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	args, input := knowledgeCommand(r.PathValue("operation"), body)
	if err != nil || r.URL.RawQuery != "" || len(args) == 0 {
		writeError(w, http.StatusBadRequest, kindBadRequest, "Invalid Loom knowledge request.")
		return
	}
	a.serveLoom(w, r, args, input, nil)
}

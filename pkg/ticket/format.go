package ticket

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"
)

// legacyStageToStatus maps old pipeline stage values to the new status model.
var legacyStageToStatus = map[string]Status{
	"backlog":       StatusBacklog,
	"triage":        StatusReady,
	"spec":          StatusReady,
	"design":        StatusReady,
	"design-review": StatusReady,
	"implement":     StatusOpen,
	"code-review":   StatusOpen,
	"test":          StatusOpen,
	"verify":        StatusOpen,
	"done":          StatusDone,
}

// legacyStatusToStatus maps old status field values to the new model.
var legacyStatusToStatus = map[string]Status{
	"open":          StatusOpen,
	"in_progress":   StatusOpen,
	"needs_testing": StatusOpen,
	"closed":        StatusDone,
}

// Parse reads a ticket from markdown with YAML frontmatter.
func Parse(r io.Reader) (*Ticket, error) {
	front, body, err := splitFrontmatter(r)
	if err != nil {
		return nil, err
	}

	// A type mismatch on a typed field is not fatal, as long as what it cost stays
	// inside this one ticket. yaml.v3 collects such mismatches into a TypeError and
	// decodes every other field regardless, so `abandoned: maybe` or
	// `priority: high` costs that one field rather than the whole ticket — which is
	// what the store needs, because a ticket that fails to parse is a ticket absent
	// from every listing and absent from its epic's derivation. The central store
	// is a git repo other machines push into, so a value tk would never have
	// written can arrive at any time; losing a local field to it is recoverable and
	// losing the ticket is not. Everything else — broken YAML, frontmatter that
	// never closes — still fails: there is no partial reading of a document the
	// parser could not structure.
	//
	// That split is the whole rule, and the line is where a lost field stops being
	// this ticket's own business. Two ways a tolerated TypeError would cross it:
	//
	//   - The ID is what says the decode produced a ticket at all. A TypeError is
	//     not exclusively the per-field kind: yaml.v3 reports a repeated top-level
	//     key as one too, and finds it in the uniqueKeys scan of the mapping before
	//     decoding any field, so nothing decodes — the struct comes back entirely
	//     zero and the raw-map pass below fails the same check. A hand-resolved
	//     merge conflict in the synced store is exactly how a doubled `status:`
	//     arrives, and tolerating it would yield a blank ticket.
	//   - A load-bearing field — `parent`, `deps`, `type` — is other tickets'
	//     business, or the derivation's. `parent: [epic-1111]` decodes to no parent
	//     at all, which silently removes the ticket from its epic's children and
	//     lets the epic read done over it; `deps: notalist` silently empties the
	//     dependencies, which shows the ticket as unblocked in `tk ready` and the
	//     frontier; `type: [epic]` on an epic's own file leaves it typeless, so
	//     the snapshot passes over it and it renders the stale status its file
	//     stores — often a done a previous write baked in — with the demotion
	//     bypassed entirely. All three are the failure this leniency exists to
	//     remove, reintroduced through the door it opened, and none is visible
	//     anywhere: the file parses.
	//
	// Either way the file is refused, which makes it a reported skip and degrades
	// the epics around it, instead of a ticket quietly missing a field nothing can
	// see. The load-bearing check needs the raw map to tell a value that failed to
	// decode from one that was legitimately empty, so it runs with the second pass
	// and the original error is held until then — and if that pass cannot decode
	// either, the tolerance is taken back rather than granted unvetted. A struct
	// decode that succeeded outright is unaffected: the second pass has always been
	// best-effort for the fields only it reads.
	var t Ticket
	var typeErr *yaml.TypeError
	structErr := yaml.Unmarshal(front, &t)
	if structErr != nil {
		if !errors.As(structErr, &typeErr) || t.ID == "" {
			return nil, fmt.Errorf("parsing frontmatter: %w", structErr)
		}
	}

	// Second pass: capture unknown keys into Extra, and handle legacy fields.
	var raw map[string]interface{}
	rawErr := yaml.Unmarshal(front, &raw)
	if structErr != nil && (rawErr != nil || lostLoadBearing(&t, raw, front)) {
		return nil, fmt.Errorf("parsing frontmatter: %w", structErr)
	}
	// Independent of the tolerance above: a damaged receipt can decode without
	// a type error, and it is refused either way. The type error, when there
	// was one, names the line and is the better report.
	if err := damagedActions(&t, raw); err != nil {
		if structErr != nil {
			err = structErr
		}
		return nil, fmt.Errorf("parsing frontmatter: %w: %w", errDamagedActions, err)
	}
	if rawErr == nil {
		t.Extra = map[string]string{}
		for k, v := range raw {
			if !reservedKeys[k] && !legacyKeys[k] {
				t.Extra[k] = fmt.Sprintf("%v", v)
			}
		}

		// The dates use yaml:"-" and are parsed manually here.
		if v, ok := raw["created"]; ok {
			t.Created = parseTimeValue(v)
		}
		if v, ok := raw["updated"]; ok {
			t.Updated = parseTimeValue(v)
		}
		if v, ok := raw["completed"]; ok {
			t.Completed = parseTimeValue(v)
		}
		if v, ok := raw["abandoned-at"]; ok {
			t.AbandonedAt = parseTimeValue(v)
		}

		// Migrate legacy stage → status if status is not already set.
		if t.Status == "" {
			if stage, ok := raw["stage"]; ok {
				if s, ok := stage.(string); ok {
					if mapped, ok := legacyStageToStatus[s]; ok {
						t.Status = mapped
					}
				}
			}
		}

		// Migrate legacy old-style status values.
		if t.Status != "" && !validStatuses[t.Status] {
			if mapped, ok := legacyStatusToStatus[string(t.Status)]; ok {
				t.Status = mapped
			}
		}
	}

	// Ensure nil slices become empty slices for consistent handling.
	if t.Deps == nil {
		t.Deps = []string{}
	}
	if t.Links == nil {
		t.Links = []string{}
	}
	if t.Tags == nil {
		t.Tags = []string{}
	}
	if t.Extra == nil {
		t.Extra = map[string]string{}
	}

	// Migrate legacy types.
	if t.Type == "task" || t.Type == "chore" {
		t.Type = TypeFeature
	}

	parseBody(&t, body)
	return &t, nil
}

// lostLoadBearing reports whether a tolerated type error cost a field that
// something outside this ticket depends on: the parent an epic gathers its
// children by, the deps that decide whether the ticket is ready to pick up, or
// the type that decides whether the ticket is an epic and therefore derives a
// status at all. The frontmatter carried the key, the decode produced nothing
// for it, and the raw value is not itself empty — so the value was there and was
// dropped, rather than never having been written. `parent:`, `parent: ""`,
// `deps: []` and `type: ""` are all a writer saying "none": readable here, and
// judged by Validate on the way in like any other missing value.
//
// Deps are counted as well as vetted for presence: yaml.v3 drops a malformed
// element from a sequence and keeps its neighbours, so a deps list that decoded
// shorter than the raw one lost a blocker while still looking populated.
//
// Local fields are deliberately not checked. An unreadable priority or a
// mistyped abandon flag is wrong only about the ticket it is on, and that is
// visible on the ticket; a lost parent, dep or type is wrong about a ticket
// somewhere else, and nothing about the ticket shows it.
func lostLoadBearing(t *Ticket, raw map[string]interface{}, front []byte) bool {
	if v, ok := raw["parent"]; ok && t.Parent == "" && !emptyYAMLValue(v) {
		return true
	}
	if v, ok := raw["deps"]; ok && !emptyYAMLValue(v) {
		if len(t.Deps) == 0 {
			return true
		}
		if items, ok := v.([]interface{}); ok && len(t.Deps) < len(items) {
			return true
		}
	}
	if v, ok := raw["type"]; ok && t.Type == "" && !emptyYAMLValue(v) {
		return true
	}
	// A lost workflow_kind reads as coding, which puts a generic ticket back in
	// ready and the frontier for a run to pick up — the failure the deps check
	// above exists to prevent, by another field.
	if v, ok := raw["workflow_kind"]; ok && t.WorkflowKind == "" && !emptyYAMLValue(v) {
		return true
	}
	// The verdict ledger breaks the "local fields are not checked" rule above for
	// a different reason than parent, deps and type do. It is append-only, so a
	// tolerated decode loss would be replayed by the ticket's next write-back as
	// the deletion or the rewriting of the rows it held — through a path that
	// never meant to touch them, and past the append-only check in updateLocked,
	// which compares the damaged prior against the damaged next and finds them
	// equal. Refusing the file keeps the record.
	//
	// The loss is partial as often as it is total, so all three shapes are
	// refused: yaml.v3 records a type error per element and decodes the rest, so
	// a malformed element drops out of the slice while its neighbours survive —
	// caught by the element count — and an element with one unreadable field
	// yields a row missing that field, caught by the emptiness of a field
	// ValidateVerdictRow requires, which is what makes an empty one on this path
	// decode damage rather than something a writer wrote. Every field of a
	// VerdictRow is required on write, so the scan below covers all of them.
	if v, ok := raw["verdicts"]; ok && !emptyYAMLValue(v) {
		if len(t.Verdicts) == 0 {
			return true
		}
		if rows, ok := v.([]interface{}); ok && len(rows) != len(t.Verdicts) {
			return true
		}
		for _, r := range t.Verdicts {
			if r.Ticket == "" || r.SHA == "" || r.Class == "" || r.Role == "" || r.Evidence == "" || r.By == "" || r.At == "" {
				return true
			}
		}
	}
	// The tests break the same rule for the reason the verdicts do, bar that
	// they are not append-only: a tolerated loss would be written back as the
	// deletion of what a person said, and would leave retest an earlier test to
	// undo. Decoded again alone, since the type error that brought us here may
	// be any field's, and from the file's own bytes.
	if v, ok := raw["tests"]; ok && !emptyYAMLValue(v) {
		var only struct {
			Tests []TestRow `yaml:"tests"`
		}
		if yaml.Unmarshal(front, &only) != nil {
			return true
		}
	}
	// The marks on the tests' terms: a tolerated loss would be written back as
	// the deletion of what a person said, and leave unmark an earlier mark.
	if v, ok := raw["marks"]; ok && !emptyYAMLValue(v) {
		var only struct {
			Marks []MarkRow `yaml:"marks"`
		}
		if yaml.Unmarshal(front, &only) != nil {
			return true
		}
	}
	return false
}

// damagedActions reports the action receipts as unreadable when the block
// does not hold what a writer recorded. The receipts are append-only on the
// verdicts' terms above, and a tolerated decode loss would be replayed by the
// next write-back the same way — so the three shapes of loss are refused the
// same way. But a receipt is also the record a replay is judged by, and a
// damaged one that decodes cleanly disables the protection without a type
// error to catch it: a row with its `kind` or `id` dropped by a merge decodes
// to a receipt findReceipt never matches, so a retry applies the action
// again or creates a second ticket. Every field but a land's commit is
// required on write (ValidateActionReceipt), so every decoded receipt is held
// to that, whatever the decode reported.
func damagedActions(t *Ticket, raw map[string]interface{}) error {
	if v, ok := raw["actions"]; ok && !emptyYAMLValue(v) {
		if len(t.Actions) == 0 {
			return fmt.Errorf("actions block did not decode")
		}
		if rows, ok := v.([]interface{}); ok && len(rows) != len(t.Actions) {
			return fmt.Errorf("actions block holds %d rows and %d decoded", len(rows), len(t.Actions))
		} else if ok {
			// A receipt's commit is the one field a writer may leave out, so a
			// lost one is told from the raw row.
			for i, r := range rows {
				row, _ := r.(map[string]interface{})
				if t.Actions[i].Commit == "" && !emptyYAMLValue(row["commit"]) {
					return fmt.Errorf("actions[%d]: commit did not decode", i)
				}
			}
		}
	}
	for i, r := range t.Actions {
		if err := ValidateActionReceipt(r); err != nil {
			return fmt.Errorf("actions[%d]: %w", i, err)
		}
	}
	return nil
}

// carriesReceipts reports whether a ticket file's frontmatter holds a
// non-empty `actions` block, read from the raw map alone so the answer does
// not depend on whether the rest of the file decodes. It is what updateLocked
// asks of a prior Parse refused: the refusal may be a fault in any field, and
// the receipts behind it are still the record a replay is judged by. An error
// means the frontmatter could not be split or decoded at all, so the question
// has no answer.
func carriesReceipts(data []byte) (bool, error) {
	front, _, err := splitFrontmatter(bytes.NewReader(data))
	if err != nil {
		return false, err
	}
	var raw map[string]interface{}
	if err := yaml.Unmarshal(front, &raw); err != nil {
		return false, err
	}
	return !emptyYAMLValue(raw["actions"]), nil
}

// emptyYAMLValue reports whether a frontmatter value carries nothing — the
// forms a writer uses to say a field has no value. Anything else is content the
// decode was meant to produce something from.
func emptyYAMLValue(v interface{}) bool {
	switch val := v.(type) {
	case nil:
		return true
	case string:
		return val == ""
	case []interface{}:
		return len(val) == 0
	case map[string]interface{}:
		return len(val) == 0
	}
	return false
}

// legacyKeys are YAML keys from the old pipeline model that should be
// silently dropped on read rather than captured as Extra fields.
var legacyKeys = map[string]bool{
	"stage": true, "review": true, "risk": true, "skipped": true,
	"assignee": true, "conversations": true,
}

// Serialize writes a ticket to canonical markdown+YAML format.
func Serialize(t *Ticket) ([]byte, error) {
	var buf bytes.Buffer

	buf.WriteString("---\n")
	writeField(&buf, "id", t.ID)
	writeField(&buf, "status", string(t.Status))
	if t.Abandoned {
		writeField(&buf, "abandoned", "true")
	}
	if !t.AbandonedAt.IsZero() {
		writeField(&buf, "abandoned-at", t.AbandonedAt.UTC().Format(time.RFC3339))
	}
	writeFlowArray(&buf, "deps", t.Deps)
	writeFlowArray(&buf, "links", t.Links)
	writeField(&buf, "created", t.Created.UTC().Format(time.RFC3339))
	if !t.Updated.IsZero() {
		writeField(&buf, "updated", t.Updated.UTC().Format(time.RFC3339))
	}
	if !t.Completed.IsZero() {
		writeField(&buf, "completed", t.Completed.UTC().Format(time.RFC3339))
	}
	writeField(&buf, "type", string(t.Type))
	writeField(&buf, "priority", fmt.Sprintf("%d", t.Priority))
	if t.ExternalRef != "" {
		writeStringField(&buf, "external-ref", t.ExternalRef)
	}
	if t.Branch != "" {
		writeStringField(&buf, "branch", t.Branch)
	}
	if t.Parent != "" {
		writeStringField(&buf, "parent", t.Parent)
	}
	if len(t.Tags) > 0 {
		writeFlowArray(&buf, "tags", t.Tags)
	}
	if t.WorkflowKind != "" {
		writeStringField(&buf, "workflow_kind", string(t.WorkflowKind))
	}
	// Block sequences through yaml.v3, which quotes an entry carrying `#`, `: `,
	// a leading indicator or surrounding spaces, so a command reads back byte
	// for byte. The emitter's line width is unbounded, so no entry is folded.
	if len(t.How) > 0 {
		if err := writeYAMLBlock(&buf, "how", t.How); err != nil {
			return nil, err
		}
	}
	if len(t.Commands) > 0 {
		if err := writeYAMLBlock(&buf, "commands", t.Commands); err != nil {
			return nil, err
		}
	}
	if t.Machine != "" {
		writeStringField(&buf, "machine", t.Machine)
	}
	if len(t.Extra) > 0 {
		keys := make([]string, 0, len(t.Extra))
		for k := range t.Extra {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			buf.WriteString(yamlKey(k) + ": " + yamlScalar(t.Extra[k]) + "\n")
		}
	}
	if len(t.Outputs) > 0 {
		keys := make([]string, 0, len(t.Outputs))
		for k := range t.Outputs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteString("outputs:\n")
		for _, k := range keys {
			buf.WriteString("  " + yamlKey(k) + ": " + yamlScalar(t.Outputs[k]) + "\n")
		}
	}
	if len(t.DepCargo) > 0 {
		if err := writeMapBlock(&buf, "dep-cargo", t.DepCargo); err != nil {
			return nil, err
		}
	}
	if len(t.Verdicts) > 0 {
		// An evidence pointer or an identity is free-form text that needs quoting
		// when it carries punctuation. yaml.v3 preserves struct field order, so
		// the output is deterministic.
		if err := writeYAMLBlock(&buf, "verdicts", t.Verdicts); err != nil {
			return nil, err
		}
	}
	if len(t.Actions) > 0 {
		// Deterministic for the reason the verdicts block is.
		if err := writeYAMLBlock(&buf, "actions", t.Actions); err != nil {
			return nil, err
		}
	}
	if len(t.Tests) > 0 {
		// Deterministic for the reason the verdicts block is.
		if err := writeYAMLBlock(&buf, "tests", t.Tests); err != nil {
			return nil, err
		}
	}
	if len(t.Marks) > 0 {
		// Deterministic for the reason the verdicts block is.
		if err := writeYAMLBlock(&buf, "marks", t.Marks); err != nil {
			return nil, err
		}
	}
	buf.WriteString("---\n")

	buf.WriteString("# " + t.Title + "\n")

	if t.Body != "" {
		buf.WriteString("\n")
		buf.WriteString(t.Body)
		if !strings.HasSuffix(t.Body, "\n") {
			buf.WriteString("\n")
		}
	}

	if len(t.Notes) > 0 {
		if notesSectionIndex(t.Body) < 0 {
			buf.WriteString("\n" + notesHeading + "\n")
		}
		for _, n := range t.Notes {
			buf.WriteString("\n**" + n.Timestamp.UTC().Format(time.RFC3339) + "**\n\n")
			buf.WriteString(n.Text + "\n")
		}
	}

	return buf.Bytes(), nil
}

// splitFrontmatter separates YAML frontmatter from the markdown body.
// Expects the file to start with "---\n". A line has no maximum length: an extra
// field's value is one line however long it is, and a file tk wrote must read.
func splitFrontmatter(r io.Reader) (front []byte, body string, err error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), math.MaxInt)
	var state int // 0=before opening ---, 1=in frontmatter, 2=body
	var frontBuf bytes.Buffer
	var bodyBuf bytes.Buffer

	for scanner.Scan() {
		line := scanner.Text()
		switch state {
		case 0:
			if strings.TrimSpace(line) == "---" {
				state = 1
			}
		case 1:
			if strings.TrimSpace(line) == "---" {
				state = 2
			} else {
				frontBuf.WriteString(line + "\n")
			}
		case 2:
			bodyBuf.WriteString(line + "\n")
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, "", err
	}
	if state < 2 {
		return nil, "", fmt.Errorf("missing or incomplete YAML frontmatter")
	}
	return frontBuf.Bytes(), bodyBuf.String(), nil
}

// parseBody extracts title, body text, and notes from the markdown content.
func parseBody(t *Ticket, body string) {
	lines := strings.Split(body, "\n")

	// Find the title (first # heading).
	var titleIdx int = -1
	for i, line := range lines {
		if strings.HasPrefix(line, "# ") {
			t.Title = strings.TrimPrefix(line, "# ")
			titleIdx = i
			break
		}
	}

	// Everything after the title line is the body, or the whole text when there
	// is no title: Serialize writes a title line above it either way, and the
	// file read back from that must hold the same body and notes.
	// Split off Notes section (parsed into struct field).
	rest := body
	if titleIdx >= 0 {
		rest = strings.Join(lines[titleIdx+1:], "\n")
	}

	// The notes run to the end of the file, so whatever a note holds is its text.
	head := rest
	if notesIdx := notesSectionIndex(rest); notesIdx >= 0 {
		head = strings.TrimSuffix(rest[:notesIdx], "\n")
		t.Notes = parseNotes(rest[notesIdx+len(notesHeading):])
	}

	// Strip legacy ## Review Log section from body (no longer parsed). Only ahead
	// of the notes: every writer tk has shipped put it there, and below them the
	// same line is a note's text.
	//
	// The stripped section is recorded, not preserved: v7 retired the review
	// system and no reader has parsed the section since, so the byte count is
	// what lets writeTicket say what a write dropped and `tk audit` list the
	// files still holding one. It runs from the newline ahead of its heading to
	// the newline ahead of the next exact notes heading, opening or not, since
	// what a non-opening one holds is body text. That text stays in head, so a
	// section below it is stripped here too, or the write that keeps it would
	// leave a section for the next write to drop.
	for {
		reviewIdx := lineIndex(head, func(line string) bool { return line == reviewLogHeading })
		if reviewIdx < 0 {
			break
		}
		start, end := max(reviewIdx-1, 0), len(head)
		if below := lineIndex(head[reviewIdx:], func(line string) bool { return line == notesHeading }); below >= 0 {
			end = reviewIdx + below - 1
		}
		t.droppedReviewLog += end - start
		head = head[:start] + head[end:]
	}

	t.Body = strings.TrimSpace(head) + "\n"
}

// parseNotes extracts timestamped notes from the notes section.
// Format:
//
//	**2026-02-22T01:15:50Z**
//
//	Note text here
func parseNotes(section string) []Note {
	var notes []Note
	lines := strings.Split(section, "\n")
	var current *Note

	for _, line := range lines {
		if ts, ok := noteTimestamp(line); ok {
			// Valid timestamp: flush previous note and start a new one.
			if current != nil {
				current.Text = strings.TrimSpace(current.Text)
				notes = append(notes, *current)
			}
			current = &Note{Timestamp: ts}
		} else if current != nil {
			current.Text += line + "\n"
		}
	}
	if current != nil {
		current.Text = strings.TrimSpace(current.Text)
		notes = append(notes, *current)
	}
	return notes
}

// noteTimestamp reads line as the timestamp that opens a note.
func noteTimestamp(line string) (time.Time, bool) {
	if !strings.HasPrefix(line, "**") || !strings.HasSuffix(line, "**") {
		return time.Time{}, false
	}
	ts, err := time.Parse(time.RFC3339, strings.Trim(line, "*"))
	return ts, err == nil
}

// acceptanceHeadingPrefix opens the acceptance section: every heading beginning
// with it is part of one section.
const acceptanceHeadingPrefix = "## Acceptance"

// notesHeading is the heading Serialize writes notes under and parseBody reads
// them back from. An exact line of it opens the notes only as notesSectionIndex
// says; any other is body text.
const notesHeading = "## Notes"

// reviewLogHeading opens the legacy section parseBody strips.
const reviewLogHeading = "## Review Log"

// notesSectionIndex returns the byte offset of the line opening the notes
// section of s, or -1 if s has none. It is the first exact notesHeading line that
// a note follows. Any other such line is body text, the last line of a body
// included: a description can carry one, and reading it as the section would
// discard it and what is under it, since parseNotes keeps only text below a
// timestamp.
//
// This is the one definition of where the notes start. parseBody cuts the body
// there, Serialize writes the heading only when the body holds no such line, and
// UpdateSection keeps its edits above it, so a body written with text under a
// `## Notes` line reads back with that text in the same place. A body ending in
// the line has not opened the section either: Serialize writes its own heading
// below it, and the line reads back as text above that heading.
func notesSectionIndex(s string) int {
	for off := 0; ; off += len(notesHeading) {
		idx := lineIndex(s[off:], func(line string) bool { return line == notesHeading })
		if idx < 0 {
			return -1
		}
		off += idx
		if opensNotes(s[off+len(notesHeading):]) {
			return off
		}
	}
}

// opensNotes reports whether the text below a notes heading is notes: its first
// non-blank line is a note timestamp.
func opensNotes(below string) bool {
	for _, line := range strings.Split(below, "\n") {
		if strings.TrimSpace(line) != "" {
			_, ok := noteTimestamp(line)
			return ok
		}
	}
	return false
}

// sectionKind is the section a body line opens, if any.
type sectionKind int

const (
	sectionNone sectionKind = iota // not a `## ` heading
	sectionDesign
	sectionAcceptance
	sectionTestResults
	sectionOther // a `## ` heading tk does not name
)

// classifyLine is the one definition of the section boundaries in a ticket
// body. Both sides consume it — BodySections to split the body, UpdateSection
// to span the section it replaces — so the write cannot fall behind a change to
// the read. A `## Notes` line is no boundary: parseBody has taken the notes out
// of any body read from a file, so what is left of that heading is body text and
// stays in the section it follows, as any other unnamed heading does.
func classifyLine(line string) sectionKind {
	switch {
	case strings.HasPrefix(line, "## Design"):
		return sectionDesign
	case strings.HasPrefix(line, acceptanceHeadingPrefix):
		return sectionAcceptance
	case strings.HasPrefix(line, "## Test Results"):
		return sectionTestResults
	case strings.HasPrefix(line, "## "):
		return sectionOther
	}
	return sectionNone
}

// lineIndex returns the byte offset of the first line of s that match accepts,
// or -1 when no line does. Every heading lookup goes through it, because a
// heading named inline in prose — which is what a ticket about the ticket
// format is full of — is not a heading, and a substring search took it for one.
func lineIndex(s string, match func(line string) bool) int {
	for off := 0; off < len(s); {
		line, next := s[off:], len(s)
		if i := strings.IndexByte(line, '\n'); i >= 0 {
			line, next = line[:i], off+i+1
		}
		if match(line) {
			return off
		}
		off = next
	}
	return -1
}

// structural reports whether kind opens a section that bounds the one before
// it.
func (k sectionKind) structural() bool {
	switch k {
	case sectionDesign, sectionAcceptance, sectionTestResults:
		return true
	}
	return false
}

// nextStructuralSection returns the offset of the line opening the next
// structural section of s, or -1 if there is none.
func nextStructuralSection(s string) int {
	return lineIndex(s, func(line string) bool { return classifyLine(line).structural() })
}

// UpdateSection replaces or inserts a markdown section in the body.
// If heading is empty, replaces the description (text before first structural heading).
func UpdateSection(body, heading, content string) string {
	// The notes stay below every section and out of reach of the edit. Only a body
	// not yet read back from a file holds them, which is how a second edit in one
	// ticket_edit call sees text the first one wrote.
	if idx := notesSectionIndex(body); idx >= 0 {
		above := strings.TrimRight(body[:idx], "\n") + "\n"
		return strings.TrimRight(UpdateSection(above, heading, content), "\n") + "\n\n" + body[idx:]
	}

	if heading == "" {
		idx := nextStructuralSection(body)
		if idx >= 0 {
			return "\n" + content + "\n\n" + body[idx:]
		}
		return "\n" + content + "\n"
	}

	marker := "## " + heading
	if kind := classifyLine(marker); kind.structural() {
		// An edit replaces the whole merged section — every block BodySections
		// reads as one — under a single heading, so a client that writes the
		// merged value it read back does not duplicate it and no later block is
		// lost.
		if updated, ok := replaceSection(body, kind, marker, content); ok {
			return updated
		}
	}

	return body + "\n" + marker + "\n\n" + content + "\n"
}

// replaceSection rewrites every block of the kind section in body, which is what
// BodySections merges into one, as a single block under heading holding content,
// positioned where the first one was. Blocks sitting between two of them are
// re-emitted in order, so nothing but that section's text moves. A block ends
// where the read stops adding to it: an acceptance block at the next `## ` heading
// of any kind, a design or test results block at the next structural one, since
// those fold an unnamed heading into their text. ok is false when the body carries
// no heading of that kind, leaving the caller its insert path.
func replaceSection(body string, section sectionKind, heading, content string) (string, bool) {
	lines := strings.Split(body, "\n")
	out := make([]string, 0, len(lines)+3)
	var inSection, replaced bool
	for _, line := range lines {
		kind := classifyLine(line)
		if kind == section {
			if !replaced {
				out = append(out, heading, "", content, "")
				replaced = true
			}
			inSection = true
			continue
		}
		if kind.structural() || (kind == sectionOther && section == sectionAcceptance) {
			inSection = false
		}
		if !inSection {
			out = append(out, line)
		}
	}
	if !replaced {
		return "", false
	}
	return strings.Join(out, "\n"), true
}

// BodySections splits a ticket body into the free-text sections the structural
// headings delimit. The counterpart to UpdateSection, which writes them: the
// MCP response fields are read out with it, and so is the audit that inspects
// stored content, so both see the same split.
//
// The headings match on prefix, so `## Acceptance Notes` written by hand reads
// as the acceptance section — intentional, and the same looseness UpdateSection
// writes through, since both split the body with classifyLine. A `## Notes` line
// left in the body is an unnamed heading like any other, here and there: the
// notes are parsed out of the body rather than returned as a section.
//
// This is the single definition of the acceptance section — AcceptanceCriteria
// delegates here, so the criteria ticket_show reports are the ones `tk verify`
// and `--criterion <n>` index over. Two rules follow from that contract, which
// is verify's numbering as it has always run:
//
//   - Every `## Acceptance*` block is part of one section; a later block is
//     appended to the earlier one in body order rather than replacing it.
//   - Any other `## ` heading closes the acceptance section, and the text under
//     it lands in no returned field.
//   - Each acceptance block is trimmed of its surrounding blank lines but keeps
//     the indent of its first line, so ParseCriteria judges that line by the
//     same column rule as every other.
//
// Outside the acceptance section an unrecognised `## ` heading folds into the
// section in progress, because descriptions routinely carry their own
// subheadings and ticket_show must keep showing them. Design and test results
// blocks repeat the way acceptance blocks do: a later one is appended to the
// earlier one in body order, so neither loses text to the other.
//
// The write is the inverse of that read. An edit of any of the three goes
// through UpdateSection, which classifies the body the same way and replaces
// every block this merges — wherever they sit, including an acceptance block that
// follows a `## Design` block — with the new content under one heading,
// re-emitting the intervening blocks in place. So no later block is lost, none
// survives as stale text, and a client that writes back the merged value it read
// here does not duplicate it.
func BodySections(body string) (desc, design, acceptance, testResults string) {
	lines := strings.Split(body, "\n")
	var current *string
	var buf []string

	flush := func() {
		if current == nil {
			buf = nil
			return
		}
		text := strings.Join(buf, "\n")
		if current == &acceptance {
			text = trimBlankLines(text)
		} else {
			text = strings.TrimSpace(text)
		}
		if *current != "" {
			if text == "" {
				buf = nil
				return
			}
			text = *current + "\n\n" + text
		}
		*current = text
		buf = nil
	}

	desc = ""
	current = &desc

	for _, line := range lines {
		switch kind := classifyLine(line); {
		case kind == sectionDesign:
			flush()
			current = &design
		case kind == sectionAcceptance:
			flush()
			current = &acceptance
		case kind == sectionTestResults:
			flush()
			current = &testResults
		case kind == sectionOther && current == &acceptance:
			flush()
			current = nil
		default:
			buf = append(buf, line)
		}
	}
	flush()
	return
}

// trimBlankLines drops the blank lines around s and its trailing whitespace,
// but keeps the indent of its first line. ParseCriteria classifies a line by
// its leading column, so trimming that indent alone would turn an indented
// list's first bullet into a criterion while every later one stays none.
func trimBlankLines(s string) string {
	s = strings.TrimRightFunc(s, unicode.IsSpace)
	lead := len(s) - len(strings.TrimLeftFunc(s, unicode.IsSpace))
	return s[strings.LastIndexByte(s[:lead], '\n')+1:]
}

// parseTimeValue extracts a time.Time from a YAML-decoded frontmatter value,
// which may already be a time.Time or an RFC3339 string. Returns the zero time
// if the value cannot be parsed.
func parseTimeValue(v interface{}) time.Time {
	switch val := v.(type) {
	case time.Time:
		return val
	case string:
		if t, err := time.Parse(time.RFC3339, val); err == nil {
			return t
		}
	}
	return time.Time{}
}

// writeField emits a value tk formatted itself — an ID, a status, a date, a
// number — plain, exactly as given.
func writeField(buf *bytes.Buffer, key, value string) {
	buf.WriteString(key + ": " + value + "\n")
}

// writeStringField emits a string the caller chose — a parent, a branch, an
// external ref, an extra — plain when yaml reads it back as that same string
// and double-quoted otherwise. The API validates such values before a write,
// but a file migrated from a repository was never validated by it, and a value
// written plain is read as whatever yaml makes of it: a newline turns the rest
// of the value into a field of its own — `memo: "text\nparent: x"` parses as
// a memo and no parent, and written plain it would come back as a memo and a
// parent the boundary never checked — and ` #` starts a comment, `: ` a
// mapping, a leading indicator a sequence or a block, and `1.0` or `null` a
// value of another type. Quoting keeps every such value the string it was.
func writeStringField(buf *bytes.Buffer, key, value string) {
	buf.WriteString(key + ": " + yamlScalar(value) + "\n")
}

// yamlScalar is value as a YAML scalar that parses back to value: plain when
// yaml.v3 — the parser Parse reads with — decodes `key: value` to one scalar
// that prints as exactly that text, which is the reading Parse gives an extra,
// and double-quoted with escapes otherwise. A number or a bool stays plain
// (`estimate: 3` has always read back as "3"); a `1.0` or a `0x1f` that would
// print differently, a null, a collection, a comment, a second key or a parse
// error is quoted. Go's quoting is a subset of YAML's double-quoted escapes,
// so the quoted form needs no second parser.
func yamlScalar(value string) string {
	var m map[string]any
	if err := yaml.Unmarshal([]byte("v: "+value+"\n"), &m); err == nil && len(m) == 1 {
		switch m["v"].(type) {
		case string, bool, int, int64, uint64, float64:
			if fmt.Sprint(m["v"]) == value {
				return value
			}
		}
	}
	return strconv.Quote(value)
}

// yamlKey is key as a YAML mapping key that parses back to key: plain when
// yaml.v3 decodes `key: v` to a one-entry mapping under exactly that key, and
// double-quoted otherwise. Parse takes any top-level key into Extra, so a key
// another writer quoted, such as `"#owner"`, would otherwise be written as a
// comment and lost.
func yamlKey(key string) string {
	var m map[string]any
	if err := yaml.Unmarshal([]byte(key+": v\n"), &m); err == nil && len(m) == 1 {
		if _, ok := m[key]; ok {
			return key
		}
	}
	return strconv.Quote(key)
}

// writeYAMLBlock emits a nested block under key, encoding the value through
// yaml.v3 so scalars are quoted when they need it. Unlike writeField, this is
// safe for free-form prose containing colons, hashes or quotes. Whether the
// output is deterministic depends on what is encoded, so each caller states it.
func writeYAMLBlock(buf *bytes.Buffer, key string, v any) error {
	var block bytes.Buffer
	enc := yaml.NewEncoder(&block)
	enc.SetIndent(2)
	if err := enc.Encode(v); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	buf.WriteString(key + ":\n")
	for _, line := range strings.Split(strings.TrimRight(block.String(), "\n"), "\n") {
		buf.WriteString("  " + line + "\n")
	}
	return nil
}

// writeMapBlock emits a nested map under key. yaml.v3 sorts map keys, so the
// output is deterministic.
func writeMapBlock(buf *bytes.Buffer, key string, m map[string]string) error {
	return writeYAMLBlock(buf, key, m)
}

func writeFlowArray(buf *bytes.Buffer, key string, items []string) {
	if len(items) == 0 {
		buf.WriteString(key + ": []\n")
		return
	}
	quoted := make([]string, len(items))
	for i, item := range items {
		quoted[i] = flowItem(item)
	}
	buf.WriteString(key + ": [" + strings.Join(quoted, ", ") + "]\n")
}

// flowItem is item as an entry of a flow sequence that parses back to item:
// plain when yaml.v3 decodes `[item]` into exactly that one string, which is
// how Parse reads deps, links and tags, and double-quoted otherwise. Inside a
// flow sequence `,`, `[`, `]`, `{` and `}` end or open a node as well as the
// characters yamlScalar guards against, so a tag `a, b` or `#ui` written plain
// would read back as two tags or as a comment that swallows the bracket.
func flowItem(item string) string {
	var v struct {
		V []string `yaml:"v"`
	}
	if err := yaml.Unmarshal([]byte("v: ["+item+"]\n"), &v); err == nil && len(v.V) == 1 && v.V[0] == item {
		return item
	}
	return strconv.Quote(item)
}

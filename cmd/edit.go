package cmd

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/spf13/cobra"
)

var editCmd = &cobra.Command{
	Use:   "edit <id> [options]",
	Short: "Update ticket fields",
	Long: `Update ticket fields. Only the fields named by a flag change.

--description, --design, --acceptance and --test-results each replace one body
section: the description, ## Design, ## Acceptance Criteria and ## Test Results.
An edit writing the description or acceptance reports on stderr an acceptance
section no criterion parses from, a verify: line carrying shell syntax, or a
criterion carrying both a verify: and a test: line (see tk verify --help); the
edit is still written.

--parent names an epic in the same project, and an epic itself cannot have a
parent. A qualified project/id names an epic in another namespace, accepted
once the catalog requires cross-project-parents.

--status testing marks a change that has landed and waits on a person's test.
Tickets that depend on it are no longer blocked; it is not finished, so its
epic stays open. tk land sets it, and tk pass, fail and retest record the test.

An epic's status is derived from its children, and setting one by hand is
refused. The exception is --status closed, which abandons the epic: it records
abandoned: true and closes its unfinished children, naming them in the line
that reports the edit. Setting any other status on an abandoned epic takes the
abandon back. The same applies to a status set alongside --type epic. The
README's Epic Status section has the full rules.

--workflow-kind generic marks work no run can do, which tk frontier and ready
work leave out (see tk create --help). --how and --command each replace their
whole list when given, in the order repeated; a lone empty value clears it.
--machine names the machine those commands are for; --machine '' clears it.`,
	Args: cobra.MinimumNArgs(1),
	RunE: runEdit,
}

func init() {
	registerEditFlags(editCmd)
	rootCmd.AddCommand(editCmd)
}

// registerEditFlags declares the flags runEdit reads. Shared with tests so a
// test flag set can't drift from the real command.
func registerEditFlags(cmd *cobra.Command) {
	f := cmd.Flags()
	f.String("title", "", "new title")
	f.StringP("description", "d", "", "description text")
	f.String("design", "", "design section text")
	f.String("acceptance", "", "acceptance criteria section text")
	f.String("test-results", "", "test results section text")
	f.String("status", "", "ticket status (backlog, ready, open, testing, done, closed)")
	f.StringP("type", "t", "", "ticket type")
	f.StringP("priority", "p", "", "priority (0-4)")
	f.String("external-ref", "", "external reference")
	f.String("branch", "", "git branch name")
	f.String("parent", "", "parent epic ID (an epic in the same project)")
	f.String("tags", "", "comma-separated tags")
	f.String("note", "", "append a timestamped note")
	f.StringArray("set", nil, "set extra field (key=value, blank value removes)")
	f.StringArray("output", nil, "set output value, e.g. branch, commit, artifact (key=value, blank value removes)")
	f.String("workflow-kind", "", "how the ticket is worked: coding or generic (blank removes the field, which reads as coding)")
	f.StringArray("how", nil, "a step for a generic ticket, one line; repeat in order. Replaces the list; --how '' clears it")
	f.StringArray("command", nil, "a shell command for a generic ticket, one line, kept exactly as written; repeat in order. Replaces the list; --command '' clears it")
	f.String("machine", "", "the machine a generic ticket's commands are for, one line; a label, tk runs nothing on it (blank removes)")
}

func runEdit(cmd *cobra.Command, args []string) error {
	if hosted != nil {
		return runEditHosted(cmd, args[0])
	}
	store := TicketStore()
	id := args[0]

	t, err := store.Get(id)
	if err != nil {
		return err
	}

	changed := false

	if v, _ := cmd.Flags().GetString("title"); cmd.Flags().Changed("title") {
		t.Title = v
		changed = true
	}
	if v, _ := cmd.Flags().GetString("status"); cmd.Flags().Changed("status") {
		if err := ticket.ValidateStatus(ticket.Status(v)); err != nil {
			return err
		}
		t.Status = ticket.Status(v)
		changed = true
	}
	if v, _ := cmd.Flags().GetString("type"); cmd.Flags().Changed("type") {
		if err := ticket.ValidateType(ticket.TicketType(v)); err != nil {
			return err
		}
		t.Type = ticket.TicketType(v)
		changed = true
	}
	if v, _ := cmd.Flags().GetString("priority"); cmd.Flags().Changed("priority") {
		var p int
		if _, err := fmt.Sscanf(v, "%d", &p); err != nil {
			return fmt.Errorf("invalid priority %q", v)
		}
		if err := ticket.ValidatePriority(p); err != nil {
			return err
		}
		t.Priority = p
		changed = true
	}
	if v, _ := cmd.Flags().GetString("external-ref"); cmd.Flags().Changed("external-ref") {
		t.ExternalRef = v
		changed = true
	}
	if v, _ := cmd.Flags().GetString("branch"); cmd.Flags().Changed("branch") {
		t.Branch = v
		changed = true
	}
	if v, _ := cmd.Flags().GetString("parent"); cmd.Flags().Changed("parent") {
		t.Parent = v
		changed = true
	}
	if v, _ := cmd.Flags().GetString("tags"); cmd.Flags().Changed("tags") {
		t.Tags = splitTags(v)
		changed = true
	}

	if v, _ := cmd.Flags().GetString("workflow-kind"); cmd.Flags().Changed("workflow-kind") {
		t.WorkflowKind = ticket.WorkflowKind(v)
		changed = true
	}
	if cmd.Flags().Changed("how") {
		t.How = lineFlag(cmd, "how")
		changed = true
	}
	if cmd.Flags().Changed("command") {
		t.Commands = lineFlag(cmd, "command")
		changed = true
	}
	if v, _ := cmd.Flags().GetString("machine"); cmd.Flags().Changed("machine") {
		t.Machine = v
		changed = true
	}

	if v, _ := cmd.Flags().GetString("description"); cmd.Flags().Changed("description") {
		t.Body = ticket.UpdateSection(t.Body, "", v)
		changed = true
	}
	if v, _ := cmd.Flags().GetString("design"); cmd.Flags().Changed("design") {
		t.Body = ticket.UpdateSection(t.Body, "Design", v)
		changed = true
	}
	if v, _ := cmd.Flags().GetString("acceptance"); cmd.Flags().Changed("acceptance") {
		t.Body = ticket.UpdateSection(t.Body, "Acceptance Criteria", v)
		changed = true
	}
	if v, _ := cmd.Flags().GetString("test-results"); cmd.Flags().Changed("test-results") {
		t.Body = ticket.UpdateSection(t.Body, "Test Results", v)
		changed = true
	}
	if v, _ := cmd.Flags().GetString("note"); cmd.Flags().Changed("note") {
		t.Notes = append(t.Notes, ticket.Note{
			Timestamp: time.Now().UTC(),
			Text:      v,
		})
		changed = true
	}

	if sets, _ := cmd.Flags().GetStringArray("set"); cmd.Flags().Changed("set") {
		if t.Extra == nil {
			t.Extra = map[string]string{}
		}
		for _, s := range sets {
			key, value, err := parseSetFlag(s)
			if err != nil {
				return err
			}
			if value == "" {
				delete(t.Extra, key)
			} else {
				t.Extra[key] = value
			}
		}
		changed = true
	}

	if outputs, _ := cmd.Flags().GetStringArray("output"); cmd.Flags().Changed("output") {
		if t.Outputs == nil {
			t.Outputs = map[string]string{}
		}
		for _, o := range outputs {
			key, value, err := parseOutputFlag(o)
			if err != nil {
				return err
			}
			if value == "" {
				delete(t.Outputs, key)
			} else {
				t.Outputs[key] = value
			}
		}
		changed = true
	}

	if !changed {
		return fmt.Errorf("no options provided")
	}

	closed, err := ticket.SaveEdit(store, t, cmd.Flags().Changed("status"))
	if err != nil {
		return err
	}

	fmt.Printf("Updated %s%s\n", t.ID, ticket.ClosedChildrenNote(closed))

	// The same warnings ticket_edit returns, under the same condition: only an
	// edit that wrote a section able to carry the criteria repeats them.
	if cmd.Flags().Changed("description") || cmd.Flags().Changed("acceptance") {
		if ticket.UnparsedAcceptance(t.Body) {
			fmt.Fprintln(os.Stderr, ticket.UnparsedAcceptanceWarning(t.ID))
		}
		if shell := ticket.ShellSyntaxCriteria(t.Body); len(shell) > 0 {
			fmt.Fprintln(os.Stderr, ticket.ShellSyntaxWarning(t.ID, shell))
		}
		if both := ticket.TwoMarkerCriteria(t.Body); len(both) > 0 {
			fmt.Fprintln(os.Stderr, ticket.TwoMarkersWarning(t.ID, both))
		}
	}
	return nil
}

// editHostedFields are the edit flags ticket_edit takes as plain strings,
// by the argument each sets. ticket_edit reads an empty string as no change,
// so an empty value for one of these, which a local edit writes, is refused.
var editHostedFields = []struct{ flag, arg string }{
	{"title", "title"}, {"status", "status"}, {"type", "type"}, {"external-ref", "external_ref"},
	{"branch", "branch"}, {"description", "description"}, {"design", "design"},
	{"acceptance", "acceptance"}, {"test-results", "test_results"}, {"workflow-kind", "workflow_kind"},
}

// runEditHosted is runEdit through ticket_edit, with --note through
// ticket_add_note after it.
func runEditHosted(cmd *cobra.Command, id string) error {
	ns, err := hostedScope()
	if err != nil {
		return err
	}
	id = hostedRef(ns, id)
	f := cmd.Flags()
	edit := map[string]any{}
	for _, field := range editHostedFields {
		if v, _ := f.GetString(field.flag); f.Changed(field.flag) {
			if v == "" {
				return fmt.Errorf("--%s \"\" does not run in hosted mode: the server's ticket_edit reads an empty value as no change", field.flag)
			}
			edit[field.arg] = v
		}
	}
	// Split as a local edit splits them: ticket_edit keeps an empty part as an
	// empty tag, and reads an empty list as no change.
	if v, _ := f.GetString("tags"); f.Changed("tags") {
		tags := splitTags(v)
		if len(tags) == 0 {
			return fmt.Errorf("--tags %q does not run in hosted mode: it leaves no tags, and the server's ticket_edit reads an empty value as no change", v)
		}
		edit["tags"] = strings.Join(tags, ",")
	}
	if v, _ := f.GetString("priority"); f.Changed("priority") {
		var p int
		if _, err := fmt.Sscanf(v, "%d", &p); err != nil {
			return fmt.Errorf("invalid priority %q", v)
		}
		edit["priority"] = p
	}
	if v, _ := f.GetString("parent"); f.Changed("parent") {
		edit["parent"] = v
	}
	if v, _ := f.GetString("machine"); f.Changed("machine") {
		edit["machine"] = v
	}
	if f.Changed("how") {
		edit["how"] = append([]string{}, lineFlag(cmd, "how")...)
	}
	if f.Changed("command") {
		edit["commands"] = append([]string{}, lineFlag(cmd, "command")...)
	}
	// A blank value removes the key, which ticket_edit's maps say the same way.
	if sets, _ := f.GetStringArray("set"); f.Changed("set") {
		m := map[string]string{}
		for _, s := range sets {
			key, value, err := parseSetFlag(s)
			if err != nil {
				return err
			}
			m[key] = value
		}
		edit["set"] = m
	}
	if outputs, _ := f.GetStringArray("output"); f.Changed("output") {
		m := map[string]string{}
		for _, o := range outputs {
			key, value, err := parseOutputFlag(o)
			if err != nil {
				return err
			}
			m[key] = value
		}
		edit["outputs"] = m
	}
	note, _ := f.GetString("note")
	if len(edit) == 0 && !f.Changed("note") {
		return fmt.Errorf("no options provided")
	}

	var r remoteTicket
	if len(edit) > 0 {
		edit["id"] = id
		if err := hosted.call("ticket_edit", edit, &r); err != nil {
			return err
		}
	}
	if f.Changed("note") {
		edited := r.ID
		if err := hosted.call("ticket_add_note", map[string]any{"id": id, "text": note}, &r); err != nil {
			if edited != "" {
				return fmt.Errorf("updated %s, but the note was not added: %w", localID(edited), err)
			}
			return err
		}
	}
	fmt.Printf("Updated %s%s\n", localID(r.ID), ticket.ClosedChildrenNote(r.ClosedChildren))
	for _, w := range []string{r.UnparsedAcceptanceWarning, r.ShellSyntaxWarning, r.TwoMarkersWarning} {
		if w != "" {
			fmt.Fprintln(os.Stderr, w)
		}
	}
	return nil
}

// splitTags is a --tags value as tags: split on commas, trimmed, with empty
// parts dropped.
func splitTags(v string) []string {
	var tags []string
	for _, tag := range strings.Split(v, ",") {
		if tag = strings.TrimSpace(tag); tag != "" {
			tags = append(tags, tag)
		}
	}
	return tags
}

// lineFlag reads a repeatable --how or --command flag in the order given. Each
// value is kept exactly as typed — a StringArray does not split on commas — and
// an empty one is dropped, so a lone empty value clears the list.
func lineFlag(cmd *cobra.Command, name string) []string {
	values, _ := cmd.Flags().GetStringArray(name)
	var lines []string
	for _, v := range values {
		if v != "" {
			lines = append(lines, v)
		}
	}
	return lines
}

func parseSetFlag(s string) (key, value string, err error) {
	idx := strings.Index(s, "=")
	if idx < 0 {
		return "", "", fmt.Errorf("--set requires key=value format: %q", s)
	}
	key = s[:idx]
	value = s[idx+1:]
	if err := ticket.ValidateExtraKey(key); err != nil {
		return "", "", err
	}
	if value != "" {
		if err := ticket.ValidateExtraValue(value); err != nil {
			return "", "", err
		}
	}
	return key, value, nil
}

func parseOutputFlag(s string) (key, value string, err error) {
	idx := strings.Index(s, "=")
	if idx < 0 {
		return "", "", fmt.Errorf("--output requires key=value format: %q", s)
	}
	key = s[:idx]
	value = s[idx+1:]
	if err := ticket.ValidateOutputKey(key); err != nil {
		return "", "", err
	}
	if value != "" {
		if err := ticket.ValidateOutputValue(value); err != nil {
			return "", "", err
		}
	}
	return key, value, nil
}

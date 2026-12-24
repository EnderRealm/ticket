package ticket

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// servedGraph is snap as a tk server's GET /api/graph?full=true carries it,
// as a map so a case can alter the body before rebuilding from it. Only the
// keys SnapshotFromGraph reads are served.
func servedGraph(t *testing.T, snap *Snapshot) map[string]any {
	t.Helper()
	rows := []any{}
	for _, tk := range snap.Tickets {
		file, err := Serialize(tk)
		if err != nil {
			t.Fatalf("Serialize %s: %v", tk.ID, err)
		}
		rows = append(rows, map[string]any{"id": tk.ID, GraphFileKey: string(file), "precondition": tk.Precondition()})
	}
	skips := snap.Skips
	if skips == nil {
		skips = []FileSkip{}
	}
	namespaces := snap.Namespaces()
	if namespaces == nil {
		namespaces = []string{}
	}
	return map[string]any{
		"snapshot":              snap.Revision(),
		"complete":              snap.Complete,
		"namespaces":            namespaces,
		"diagnostics":           snap.Diagnostics(),
		"cross_project_parents": snap.CrossProjectParents(),
		"skips":                 skips,
		"tickets":               rows,
	}
}

func rebuildGraph(t *testing.T, body map[string]any) (*Snapshot, error) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return SnapshotFromGraph(bytes.NewReader(data))
}

// The shapes of a reading SnapshotFromGraph rebuilds — two files claiming one
// ID, an unreadable catalog, a single store with no namespace, values a plain
// flow sequence or mapping would misread — come back as the snapshot served,
// and a body that is not a rebuildable graph is refused.
func TestSnapshotFromGraph(t *testing.T) {
	cases := map[string]struct {
		read       func(t *testing.T) *Snapshot
		diagnostic string
		alter      func(body map[string]any)
		wantErr    string
	}{
		"two files claiming one ID": {
			read: func(t *testing.T) *Snapshot {
				root, ms := centralFixture(t, true)
				mustCreate(t, ms, mkEpic("_root/e-0001", StatusBacklog, ""), mkWithParent("warp/w-0002", StatusReady, "_root/e-0001"))
				plantTicketFile(t, filepath.Join(root, "tickets", "ticket"), "zz-twin-0001.md", mk("ticket/twin-0001", StatusDone))
				plantTicketFile(t, filepath.Join(root, "tickets", "ticket"), "twin-0001.md", mk("twin-0001", StatusReady))
				return mustSnapshot(t, ms)
			},
			diagnostic: "(duplicate-id)",
		},
		"unreadable catalog": {
			read: func(t *testing.T) *Snapshot {
				root, ms := centralFixture(t, true)
				mustCreate(t, ms, mkEpic("_root/e-0001", StatusBacklog, ""), mkWithParent("warp/w-0002", StatusReady, "_root/e-0001"))
				writeCatalog(t, root, "namespaces: [\n")
				return mustSnapshot(t, ms)
			},
			diagnostic: "catalog: ",
		},
		"single store with no namespace": {
			read: func(t *testing.T) *Snapshot {
				t.Setenv("HOME", t.TempDir())
				fs := NewFileStore(t.TempDir())
				mustCreate(t, fs, mkEpic("e-0001", StatusBacklog, ""), mkWithParent("w-0002", StatusReady, "e-0001", "w-0003"), mk("w-0003", StatusOpen))
				return mustSnapshot(t, fs)
			},
		},
		"quoted tags and output values": {
			read: func(t *testing.T) *Snapshot {
				root, ms := centralFixture(t, true)
				file := "---\nid: w-0001\nstatus: ready\ndeps: []\nlinks: []\ncreated: 2026-01-01T00:00:00Z\ntype: feature\npriority: 2\n" +
					"tags: [\"#ui\", \"a, b\"]\n\"#owner\": alice\noutputs:\n  note: \"a: b\"\n  tail: \"x #y\"\n---\n# Quoted values\n"
				if err := os.WriteFile(filepath.Join(root, "tickets", "warp", "w-0001.md"), []byte(file), 0o644); err != nil {
					t.Fatal(err)
				}
				snap := mustSnapshot(t, ms)
				tk, ok := snap.Get("warp/w-0001")
				if !ok || !reflect.DeepEqual(tk.Tags, []string{"#ui", "a, b"}) || !reflect.DeepEqual(tk.Outputs, map[string]string{"note": "a: b", "tail": "x #y"}) ||
					tk.Extra["#owner"] != "alice" {
					t.Fatalf("server's read of the file: %+v", tk)
				}
				return snap
			},
		},
		"title-less file with notes": {
			read: func(t *testing.T) *Snapshot {
				root, ms := centralFixture(t, true)
				file := "---\nid: w-0001\nstatus: ready\ndeps: []\nlinks: []\ncreated: 2026-01-01T00:00:00Z\ntype: feature\npriority: 2\n---\n" +
					"\nText\n\n## Notes\n\n**2026-01-02T00:00:00Z**\n\nhi\n"
				if err := os.WriteFile(filepath.Join(root, "tickets", "warp", "w-0001.md"), []byte(file), 0o644); err != nil {
					t.Fatal(err)
				}
				snap := mustSnapshot(t, ms)
				if tk, ok := snap.Get("warp/w-0001"); !ok || tk.Body != "Text\n" || len(tk.Notes) != 1 || tk.Notes[0].Text != "hi" {
					t.Fatalf("server's read of the file: %+v", tk)
				}
				return snap
			},
		},
		"altered snapshot": {
			read:    incompleteGraph,
			alter:   func(body map[string]any) { body["snapshot"] = "0000" },
			wantErr: "is not the one served",
		},
		"altered complete": {
			read:    incompleteGraph,
			alter:   func(body map[string]any) { body["complete"] = true },
			wantErr: "is not the one served",
		},
		"no cross_project_parents": {
			read:    incompleteGraph,
			alter:   func(body map[string]any) { delete(body, "cross_project_parents") },
			wantErr: "cross-project parents",
		},
		"unlisted namespace": {
			read: incompleteGraph,
			alter: func(body map[string]any) {
				var kept []string
				for _, ns := range body["namespaces"].([]string) {
					if ns != "warp" {
						kept = append(kept, ns)
					}
				}
				body["namespaces"] = kept
			},
			wantErr: `namespace "warp", which the graph does not list`,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			want := c.read(t)
			body := servedGraph(t, want)
			if c.alter != nil {
				c.alter(body)
			}
			got, err := rebuildGraph(t, body)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("SnapshotFromGraph: %v, want an error containing %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("SnapshotFromGraph: %v", err)
			}
			if diagnostics := strings.Join(got.Diagnostics(), "\n"); !strings.Contains(diagnostics, c.diagnostic) {
				t.Errorf("rebuilt diagnostics %q, want one containing %q", diagnostics, c.diagnostic)
			}
			if got.Revision() != want.Revision() || got.Complete != want.Complete || !reflect.DeepEqual(got.Diagnostics(), want.Diagnostics()) ||
				!reflect.DeepEqual(got.Namespaces(), want.Namespaces()) || got.CrossProjectParents() != want.CrossProjectParents() {
				t.Errorf("rebuilt: revision %s complete %t namespaces %q diagnostics %v\nserved:  revision %s complete %t namespaces %q diagnostics %v",
					got.Revision(), got.Complete, got.Namespaces(), got.Diagnostics(), want.Revision(), want.Complete, want.Namespaces(), want.Diagnostics())
			}
			if len(got.Tickets) != len(want.Tickets) {
				t.Fatalf("rebuilt %d tickets, served %d", len(got.Tickets), len(want.Tickets))
			}
			for i, w := range want.Tickets {
				g := got.Tickets[i]
				gf, _ := Serialize(g)
				wf, _ := Serialize(w)
				if string(gf) != string(wf) || RelationshipIssue(g) != RelationshipIssue(w) || !reflect.DeepEqual(g.Tags, w.Tags) || !reflect.DeepEqual(g.Outputs, w.Outputs) ||
					g.Body != w.Body || !reflect.DeepEqual(g.Notes, w.Notes) || !reflect.DeepEqual(g.Extra, w.Extra) {
					t.Errorf("ticket %d: rebuilt (issue %q)\n%s\nserved (issue %q)\n%s", i, RelationshipIssue(g), gf, RelationshipIssue(w), wf)
				}
				gt, gok := got.Get(w.ID)
				wt, wok := want.Get(w.ID)
				if gok != wok || (gok && gt.ID != wt.ID) {
					t.Errorf("%s: rebuilt Get %t, served %t", w.ID, gok, wok)
				}
			}
		})
	}
}

// incompleteGraph is a reading with tickets in several namespaces and one
// file it could not read, the body the refusal cases alter.
func incompleteGraph(t *testing.T) *Snapshot {
	root, ms := centralFixture(t, true)
	mustCreate(t, ms, mkEpic("_root/e-0001", StatusBacklog, ""), mkWithParent("warp/w-0002", StatusReady, "_root/e-0001"), mk("loom/l-0003", StatusReady))
	plantUnreadable(t, filepath.Join(root, "tickets", "loom"), "broken-9999.md")
	snap := mustSnapshot(t, ms)
	if snap.Complete {
		t.Fatal("the planted file did not make the reading incomplete")
	}
	return snap
}

func mustSnapshot(t *testing.T, s interface{ Snapshot() (*Snapshot, error) }) *Snapshot {
	t.Helper()
	snap, err := s.Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	return snap
}

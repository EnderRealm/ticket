package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWeaverKnowledge(t *testing.T) {
	root, ms := fixture(t)
	bin := filepath.Join(t.TempDir(), "loom")
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
case "$*" in
 "knowledge list --scope=universal --scope=ticket --scope=loom")
    echo '{"state":"ok","complete":false,"items":[]}' ;;
 "knowledge list --scope=universal")
    echo '{"state":"empty","complete":true,"items":[]}' ;;
 "knowledge show -- --help")
    echo '{"state":"not_found","item":null}'; exit 1 ;;
 "knowledge duplicates -- sample.md")
    echo '{"state":"ok","ref":"sample.md","duplicates":{"check":"fresh"}}' ;;
 "knowledge review")
    case "$(cat)" in
      '{"action":"file","ref":"sample.md","revision":"a","check":"fresh","create":true}')
        echo '{"state":"partial","reason":{"code":"not_archived"},"ticket":{"id":"loom/abc-1234","outcome":"created"}}'; exit 1 ;;
      '{"action":"edit","ref":"sample.md","revision":"a","body":"draft"}')
        echo '{"state":"refused","reason":{"code":"stale"}}'; exit 1 ;;
      '{"action":"validate","ref":"sample.md","revision":"b"}')
        echo '{"state":"failed","reason":{"code":"write_failed"}}'; exit 1 ;;
      *) echo 'private' >&2; exit 2 ;;
    esac ;;
 *) exit 2 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	srv := start(t, root, ms, WithLoom(bin))
	endpoint := srv.url + "/api/loom/knowledge/"
	if s, _ := request(t, "POST", endpoint+"review", "", nil); s != 401 {
		t.Fatal(s)
	}
	for _, tc := range []struct {
		op, body string
		status   int
		want     string
	}{
		{"list", `{"projects":["ticket","loom"]}`, 200, `"complete":false`},
		{"list", `{"projects":[]}`, 200, "empty"},
		{"list", `{"projects":[""]}`, 400, ""},
		{"show", `{"ref":"--help"}`, 200, "not_found"},
		{"duplicates", `{"ref":"sample.md"}`, 200, "fresh"},
		{"review", `{"action":"file","ref":"sample.md","revision":"a","check":"fresh","create":true}`, 200, "not_archived"},
		{"review", `{"action":"edit","ref":"sample.md","revision":"a","body":"draft"}`, 200, "stale"},
		{"review", `{"action":"validate","ref":"sample.md","revision":"b"}`, 200, "write_failed"},
		{"review", `{"action":"reject","ref":"sample.md","revision":"c"}`, 502, "loom_unconfirmed"},
		{"review", `{"action":"delete","ref":"sample.md","revision":"a"}`, 400, ""},
		{"review", `{"action":"reject","ref":"sample.md"}`, 400, ""},
		{"write", `{"ref":"sample.md"}`, 400, ""},
	} {
		code, data := request(t, "POST", endpoint+tc.op, "Bearer "+ownerToken, []byte(tc.body))
		if code != tc.status || !strings.Contains(string(data), tc.want) || strings.Contains(string(data), "private") {
			t.Errorf("%s %s: %d %s", tc.op, tc.body, code, data)
		}
	}
}

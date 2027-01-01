package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/internal/server"
)

// releaseVersion is what a release build reports: its tag without the v. A
// local build reports anything else.
var releaseVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

// releaseRecordPath holds the release this machine's tk server last went live
// on and when, beside the maintenance state.
func releaseRecordPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".ticket", "state", "server-release.json"), nil
}

// liveRelease is the release version names, with when it went live on this
// machine: now when the record names another release or there is none, which
// it then records, and the recorded time otherwise, so a restart keeps it.
// It is nil for a build that is not a release. A record that cannot be read or
// written is logged and leaves the time out, since any other would be wrong.
// Under TK_STORE_ROOT the server is not the machine's, so the record is left
// alone and the time is out too.
func liveRelease(version string, now time.Time) *server.Release {
	if !releaseVersion.MatchString(version) {
		return nil
	}
	release := &server.Release{Tag: "v" + version}
	if _, isolated, _ := project.StoreRootOverride(); isolated {
		return release
	}
	liveAt, err := recordRelease(release.Tag, now.UTC())
	if err != nil {
		log.Printf("server: when %s went live is unknown: %v", release.Tag, err)
		return release
	}
	release.LiveAt = liveAt
	return release
}

func recordRelease(tag string, now time.Time) (*time.Time, error) {
	path, err := releaseRecordPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		var recorded server.Release
		if err := json.Unmarshal(data, &recorded); err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		if recorded.Tag == tag {
			return recorded.LiveAt, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if err := replaceJSON(path, server.Release{Tag: tag, LiveAt: &now}); err != nil {
		return nil, err
	}
	return &now, nil
}

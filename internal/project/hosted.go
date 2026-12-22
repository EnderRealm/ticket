package project

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// serverTokenFileName is the bearer token file hosted mode reads when the
// local config names none: beside the config, in ~/.ticket.
const serverTokenFileName = "server-token"

// Hosted is this machine's hosted-mode setting: the tk server its CLI routes
// production reads and writes to, and the file holding its bearer token.
// Server is empty when the machine is not in hosted mode.
type Hosted struct {
	Server    string
	TokenFile string
}

// HostedConfig reads the hosted-mode setting from ~/.ticket/config.yaml.
// Hosted mode is opt-in per machine: a config with no `server` key leaves the
// CLI on its local store. TK_STORE_ROOT names an isolated store, which never
// reaches production, so while it is set the answer is always "not hosted",
// whatever the machine owner's config says.
//
// The server is an http(s) URL with a host. Plain http is accepted only to a
// loopback address: the bearer token rides on every request, and over plain
// http to anywhere else it would cross the network readable.
func HostedConfig() (Hosted, error) {
	if _, isolated, err := StoreRootOverride(); isolated || err != nil {
		return Hosted{}, err
	}
	path, err := homeConfigPath()
	if err != nil {
		return Hosted{}, err
	}
	local, err := loadFile(path)
	if err != nil {
		return Hosted{}, err
	}
	server := strings.TrimRight(strings.TrimSpace(local.Server), "/")
	if server == "" {
		return Hosted{}, nil
	}
	u, err := url.Parse(server)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return Hosted{}, fmt.Errorf("server %q in %s is not an http(s) URL with a host", local.Server, path)
	}
	if u.Scheme == "http" {
		if ip := net.ParseIP(u.Hostname()); ip == nil || !ip.IsLoopback() {
			return Hosted{}, fmt.Errorf("server %q in %s is plain http to a non-loopback host, which would send the bearer token unencrypted: use https", local.Server, path)
		}
	}
	tokenFile := local.ServerTokenFile
	if tokenFile == "" {
		tokenFile = filepath.Join(filepath.Dir(path), serverTokenFileName)
	}
	if !filepath.IsAbs(tokenFile) {
		return Hosted{}, fmt.Errorf("server_token_file %q in %s must be an absolute path", tokenFile, path)
	}
	return Hosted{Server: server, TokenFile: tokenFile}, nil
}

// Token reads the bearer token from TokenFile. A file another uid could read
// or write (any group or other permission bit) is refused rather than used,
// the same rule `tk server` applies to its clients file.
func (h Hosted) Token() (string, error) {
	info, err := os.Stat(h.TokenFile)
	if err != nil {
		return "", fmt.Errorf("server token file: %w", err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("server token file %s is mode %04o: it must be readable and writable by its owner alone (chmod 600)", h.TokenFile, perm)
	}
	data, err := os.ReadFile(h.TokenFile)
	if err != nil {
		return "", fmt.Errorf("server token file: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("server token file %s is empty", h.TokenFile)
	}
	return token, nil
}

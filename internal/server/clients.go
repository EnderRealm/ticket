package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// Caller is an authenticated client of the service. Name is what its writes
// are attributed to; Owner marks the store's owner.
type Caller struct {
	Name  string
	Owner bool
}

// Clients is the set of callers the service admits, each known by the sha256
// of its bearer token. It is the whole access decision: behind Studio's Caddy
// every request arrives from loopback with no identity attached, and the
// loopback port is reachable by any local uid, so neither the peer address nor
// a forwarded header says who is calling.
type Clients struct {
	byHash map[[sha256.Size]byte]Caller
}

// clientsFile is the clients file as written: one entry per caller, exactly one
// of them the owner, each token stored as its sha256 in hex.
type clientsFile struct {
	Clients []struct {
		Name        string `yaml:"name"`
		Owner       bool   `yaml:"owner"`
		TokenSHA256 string `yaml:"token_sha256"`
	} `yaml:"clients"`
}

// LoadClients reads the clients file at path. It refuses a file another uid
// could read or write (any group or other permission bit), one with no owner
// or more than one, a missing or repeated name, and a hash that is not 64 hex
// characters or that two callers share — a shared hash would make the caller
// a token names ambiguous.
func LoadClients(path string) (*Clients, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("clients file: %w", err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("clients file %s is mode %04o: it must be readable and writable by its owner alone (chmod 600)", path, perm)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("clients file: %w", err)
	}
	var file clientsFile
	if err := yaml.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("clients file %s: %w", path, err)
	}
	c := &Clients{byHash: map[[sha256.Size]byte]Caller{}}
	names := map[string]bool{}
	owners := 0
	for i, e := range file.Clients {
		name := strings.TrimSpace(e.Name)
		if name == "" {
			return nil, fmt.Errorf("clients file %s: entry %d has no name", path, i+1)
		}
		if names[name] {
			return nil, fmt.Errorf("clients file %s: name %q appears more than once", path, name)
		}
		names[name] = true
		raw, err := hex.DecodeString(strings.TrimSpace(e.TokenSHA256))
		if err != nil || len(raw) != sha256.Size {
			return nil, fmt.Errorf("clients file %s: %s's token_sha256 is not a sha256 in hex (64 characters)", path, name)
		}
		var sum [sha256.Size]byte
		copy(sum[:], raw)
		if _, dup := c.byHash[sum]; dup {
			return nil, fmt.Errorf("clients file %s: %s's token_sha256 is another client's", path, name)
		}
		if e.Owner {
			owners++
		}
		c.byHash[sum] = Caller{Name: name, Owner: e.Owner}
	}
	if owners != 1 {
		return nil, fmt.Errorf("clients file %s: %d clients are marked owner, want exactly one", path, owners)
	}
	return c, nil
}

// Authenticate returns the caller the request's bearer token names. Nothing
// else on the request is consulted.
func (c *Clients) Authenticate(r *http.Request) (Caller, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return Caller{}, false
	}
	sum := sha256.Sum256([]byte(token))
	var found Caller
	matched := false
	for h, caller := range c.byHash {
		if subtle.ConstantTimeCompare(h[:], sum[:]) == 1 {
			found, matched = caller, true
		}
	}
	return found, matched
}

type callerKey struct{}

// CallerFrom returns the caller Require admitted the request as.
func CallerFrom(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)
	return c, ok
}

// Require admits a request only with a bearer token naming a configured
// caller, which it puts on the request's context for CallerFrom; anything else
// is refused with 401 before next sees it. Every surface carrying ticket data
// or taking a write sits behind it.
func (c *Clients) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, ok := c.Authenticate(r)
		if !ok {
			log.Printf("server: refused unauthenticated %s %s", r.Method, r.URL.Path)
			w.Header().Set("WWW-Authenticate", `Bearer realm="tk"`)
			writeError(w, http.StatusUnauthorized, kindUnauthenticated, "a bearer token naming a configured client is required")
			return
		}
		log.Printf("server: %s %s %s", caller.Name, r.Method, r.URL.Path)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, caller)))
	})
}

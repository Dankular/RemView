// Package hub is the RemView node registry: approved nodes, pairing codes, presence, signaling routing
// and relay credentials. It brokers connections; media and input stay end to end encrypted.
package hub

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/Dankular/RemView/runtime/signaling"
)

// Node is an enrolled machine. A Host may be controlled by the nodes in Controllers.
type Node struct {
	ID          string   `json:"id"`
	Name        string   `json:"name,omitempty"`
	TokenSHA256 string   `json:"token_sha256"`
	Host        bool     `json:"host,omitempty"`
	Controllers []string `json:"controllers,omitempty"`
	Added       int64    `json:"added"`
}

// Code is a single-use pairing code that pre-approves one node ID.
type Code struct {
	SHA256      string   `json:"sha256"`
	Expires     int64    `json:"expires"`
	ID          string   `json:"id"`
	Name        string   `json:"name,omitempty"`
	Host        bool     `json:"host,omitempty"`
	Controllers []string `json:"controllers,omitempty"`
}

type state struct {
	Nodes []Node `json:"nodes"`
	Codes []Code `json:"codes"`
}

// Registry is a JSON file store. The server reloads it when the file changes, so the admin CLI and the
// running server can both edit it; writes are atomic renames.
type Registry struct {
	path string
	mu   sync.Mutex
	st   state
	mod  time.Time
}

const (
	CodeLifetime = 10 * time.Minute
	codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
)

func OpenRegistry(path string) (*Registry, error) {
	r := &Registry{path: path}
	if err := r.reload(true); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *Registry) reload(force bool) error {
	info, err := os.Stat(r.path)
	if errors.Is(err, os.ErrNotExist) {
		r.st = state{}
		return nil
	}
	if err != nil {
		return err
	}
	if !force && info.ModTime().Equal(r.mod) {
		return nil
	}
	data, err := os.ReadFile(r.path)
	if err != nil {
		return err
	}
	var st state
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("parse %s: %w", r.path, err)
	}
	r.st, r.mod = st, info.ModTime()
	return nil
}

func (r *Registry) save() error {
	data, err := json.MarshalIndent(r.st, "", "  ")
	if err != nil {
		return err
	}
	tmp := r.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, r.path); err != nil {
		return err
	}
	if info, err := os.Stat(r.path); err == nil {
		r.mod = info.ModTime()
	}
	return nil
}

// update runs fn on a freshly loaded state and saves when fn succeeds.
func (r *Registry) update(fn func(*state) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.reload(false); err != nil {
		return err
	}
	if err := fn(&r.st); err != nil {
		return err
	}
	return r.save()
}

func (r *Registry) view(fn func(*state)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.reload(false); err != nil {
		return err
	}
	fn(&r.st)
	return nil
}

func randomToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (s *state) node(id string) *Node {
	for i := range s.Nodes {
		if s.Nodes[i].ID == id {
			return &s.Nodes[i]
		}
	}
	return nil
}

// AddNode approves a node directly (the approved-list path) and returns its new bearer token.
func (r *Registry) AddNode(id, name string, host bool, controllers []string) (string, error) {
	if !signaling.ValidDevice(id) {
		return "", errors.New("invalid node id")
	}
	token, err := randomToken()
	if err != nil {
		return "", err
	}
	return token, r.update(func(s *state) error {
		if s.node(id) != nil {
			return fmt.Errorf("node %q already exists", id)
		}
		s.Nodes = append(s.Nodes, Node{ID: id, Name: name, TokenSHA256: digest(token), Host: host,
			Controllers: slices.Clone(controllers), Added: time.Now().Unix()})
		return nil
	})
}

// NewCode creates a single-use pairing code for a node that is not yet enrolled.
func (r *Registry) NewCode(id, name string, host bool, controllers []string) (string, error) {
	if !signaling.ValidDevice(id) {
		return "", errors.New("invalid node id")
	}
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	code := make([]byte, 8)
	for i := range code {
		code[i] = codeAlphabet[int(raw[i])%len(codeAlphabet)]
	}
	text := string(code)
	return text, r.update(func(s *state) error {
		if s.node(id) != nil {
			return fmt.Errorf("node %q already exists", id)
		}
		now := time.Now().Unix()
		s.Codes = slices.DeleteFunc(s.Codes, func(c Code) bool { return c.Expires < now || c.ID == id })
		s.Codes = append(s.Codes, Code{SHA256: digest(text), Expires: now + int64(CodeLifetime/time.Second),
			ID: id, Name: name, Host: host, Controllers: slices.Clone(controllers)})
		return nil
	})
}

// Redeem consumes a pairing code and enrolls its node, returning the node ID and bearer token.
func (r *Registry) Redeem(code string) (string, string, error) {
	token, err := randomToken()
	if err != nil {
		return "", "", err
	}
	var id string
	err = r.update(func(s *state) error {
		now := time.Now().Unix()
		sum := digest(code)
		for i, c := range s.Codes {
			if subtle.ConstantTimeCompare([]byte(c.SHA256), []byte(sum)) == 1 && c.Expires >= now && s.node(c.ID) == nil {
				s.Nodes = append(s.Nodes, Node{ID: c.ID, Name: c.Name, TokenSHA256: digest(token), Host: c.Host,
					Controllers: c.Controllers, Added: now})
				s.Codes = slices.Delete(s.Codes, i, i+1)
				id = c.ID
				return nil
			}
		}
		return errors.New("invalid or expired pairing code")
	})
	return id, token, err
}

// Allow lets controller control host.
func (r *Registry) Allow(host, controller string) error {
	return r.update(func(s *state) error {
		n := s.node(host)
		if n == nil || !n.Host || s.node(controller) == nil {
			return errors.New("unknown host or controller")
		}
		if !slices.Contains(n.Controllers, controller) {
			n.Controllers = append(n.Controllers, controller)
		}
		return nil
	})
}

// Revoke removes a node and every permission that names it.
func (r *Registry) Revoke(id string) error {
	return r.update(func(s *state) error {
		before := len(s.Nodes)
		s.Nodes = slices.DeleteFunc(s.Nodes, func(n Node) bool { return n.ID == id })
		if len(s.Nodes) == before {
			return errors.New("unknown node")
		}
		for i := range s.Nodes {
			s.Nodes[i].Controllers = slices.DeleteFunc(s.Nodes[i].Controllers, func(c string) bool { return c == id })
		}
		return nil
	})
}

// Authenticate checks a node's bearer token.
func (r *Registry) Authenticate(id, token string) (Node, bool) {
	var found Node
	var ok bool
	sum := digest(token)
	_ = r.view(func(s *state) {
		if n := s.node(id); n != nil && subtle.ConstantTimeCompare([]byte(n.TokenSHA256), []byte(sum)) == 1 {
			found, ok = *n, true
		}
	})
	return found, ok
}

// Lookup returns a node by ID.
func (r *Registry) Lookup(id string) (Node, bool) {
	var found Node
	var ok bool
	_ = r.view(func(s *state) {
		if n := s.node(id); n != nil {
			found, ok = *n, true
		}
	})
	return found, ok
}

// Nodes lists every enrolled node.
func (r *Registry) Nodes() []Node {
	var out []Node
	_ = r.view(func(s *state) { out = slices.Clone(s.Nodes) })
	return out
}

// Allowed reports whether controller may control host.
func (r *Registry) Allowed(host, controller string) bool {
	n, ok := r.Lookup(host)
	return ok && n.Host && slices.Contains(n.Controllers, controller)
}

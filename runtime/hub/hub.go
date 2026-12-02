package hub

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pion/turn/v5"

	"github.com/Dankular/RemView/runtime/signaling"
)

const (
	presenceWindow = 75 * time.Second // a host's pairing wait lasts up to 60 s
	credLifetime   = 10 * time.Minute
	enrollPerMin   = 10
)

type Config struct {
	Registry   *Registry
	TURNSecret string   // shared with the relay; empty disables /v1/ice
	TURNURLs   []string // e.g. turn:195.154.119.136:3478?transport=udp
	Audit      io.Writer // JSON lines: enrollments, denied and viewer connection requests; nil disables
}

// Hub serves the node API over TLS.
type Hub struct {
	cfg Config

	mu       sync.Mutex
	seen     map[string]time.Time // host presence
	pairs    map[string]pair
	attempts map[string][]time.Time // enrollment attempts per source address
}

type pair struct {
	hostHash, viewerHash [32]byte
	handler              http.Handler
}

func New(cfg Config) *Hub {
	return &Hub{cfg: cfg, seen: map[string]time.Time{}, pairs: map[string]pair{}, attempts: map[string][]time.Time{}}
}

// audit appends one JSON line describing a security-relevant event.
func (h *Hub) audit(event, node, peer, remote string) {
	if h.cfg.Audit == nil {
		return
	}
	line, _ := json.Marshal(map[string]string{"time": time.Now().UTC().Format(time.RFC3339), "event": event, "node": node, "peer": peer, "remote": remote})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cfg.Audit.Write(append(line, '\n'))
}

func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/enroll", h.enroll)
	mux.HandleFunc("/v1/nodes", h.nodes)
	mux.HandleFunc("/v1/ice", h.ice)
	mux.HandleFunc("/v1/signaling", h.signaling)
	return mux
}

func (h *Hub) authenticate(r *http.Request) (Node, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	id := r.Header.Get(signaling.DeviceHeader)
	if !ok || len(token) < 32 || len(token) > 256 || !signaling.ValidDevice(id) {
		return Node{}, false
	}
	return h.cfg.Registry.Authenticate(id, token)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (h *Hub) limited(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	now := time.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	recent := h.attempts[host][:0]
	for _, t := range h.attempts[host] {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	if len(recent) >= enrollPerMin {
		h.attempts[host] = recent
		return true
	}
	h.attempts[host] = append(recent, now)
	return false
}

// enroll redeems a pairing code for a node ID and bearer token.
func (h *Hub) enroll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || h.limited(r) {
		http.Error(w, "not allowed", http.StatusTooManyRequests)
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req) != nil || len(req.Code) != 8 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	id, token, err := h.cfg.Registry.Redeem(strings.ToUpper(req.Code))
	if err != nil {
		h.audit("enroll_failed", "", "", r.RemoteAddr)
		http.Error(w, "invalid or expired code", http.StatusForbidden)
		return
	}
	h.audit("enrolled", id, "", r.RemoteAddr)
	writeJSON(w, map[string]string{"id": id, "token": token})
}

type listed struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	Online bool   `json:"online"`
}

// nodes lists the hosts the caller may control, and the controllers allowed to reach the caller.
func (h *Hub) nodes(w http.ResponseWriter, r *http.Request) {
	self, ok := h.authenticate(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	out := struct {
		Hosts       []listed `json:"hosts"`
		Controllers []string `json:"controllers,omitempty"`
	}{Hosts: []listed{}, Controllers: self.Controllers}
	now := time.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, n := range h.cfg.Registry.Nodes() {
		if n.Host && h.cfg.Registry.Allowed(n.ID, self.ID) {
			out.Hosts = append(out.Hosts, listed{ID: n.ID, Name: n.Name, Online: now.Sub(h.seen[n.ID]) < presenceWindow})
		}
	}
	writeJSON(w, out)
}

// ice returns relay credentials in the shape of session.ICEOptions.
func (h *Hub) ice(w http.ResponseWriter, r *http.Request) {
	self, ok := h.authenticate(r)
	if !ok || h.cfg.TURNSecret == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	user, pass, err := turn.GenerateLongTermTURNRESTCredentials(h.cfg.TURNSecret, self.ID, credLifetime)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	type server struct{ URL, Username, Password string }
	servers := []server{}
	for _, u := range h.cfg.TURNURLs {
		// The relay also answers STUN binding requests, giving nodes their public address.
		servers = append(servers, server{"stun:" + strings.TrimPrefix(u, "turn:"), "", ""}, server{u, user, pass})
	}
	writeJSON(w, map[string]any{"Servers": servers})
}

func hash(hexSum string) (out [32]byte) {
	b, _ := hex.DecodeString(hexSum)
	copy(out[:], b)
	return out
}

// signaling routes a node to the signaling exchange for the pair it belongs to, after checking that the
// registry permits that pair.
func (h *Hub) signaling(w http.ResponseWriter, r *http.Request) {
	self, ok := h.authenticate(r)
	peerID := r.Header.Get(signaling.PeerHeader)
	if !ok || !signaling.ValidDevice(peerID) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	peer, ok := h.cfg.Registry.Lookup(peerID)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	asHost := h.cfg.Registry.Allowed(self.ID, peerID)
	asViewer := h.cfg.Registry.Allowed(peerID, self.ID)
	if asHost == asViewer { // neither, or ambiguous
		h.audit("signaling_denied", self.ID, peerID, r.RemoteAddr)
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	host, viewer := self, peer
	if asViewer {
		host, viewer = peer, self
	}
	key := host.ID + "|" + viewer.ID
	h.mu.Lock()
	p, ok := h.pairs[key]
	if !ok || p.hostHash != hash(host.TokenSHA256) || p.viewerHash != hash(viewer.TokenSHA256) {
		handler, err := signaling.NewServer(signaling.ServerConfig{
			HostDevice: host.ID, ViewerDevice: viewer.ID,
			HostTokenHash: hash(host.TokenSHA256), ViewerTokenHash: hash(viewer.TokenSHA256),
		})
		if err != nil {
			h.mu.Unlock()
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		p = pair{hash(host.TokenSHA256), hash(viewer.TokenSHA256), handler}
		h.pairs[key] = p
	}
	if asHost {
		h.seen[self.ID] = time.Now()
	}
	h.mu.Unlock()
	if asViewer {
		h.audit("viewer_connect", self.ID, peerID, r.RemoteAddr)
	}
	p.handler.ServeHTTP(w, r)
}

// Package signaling exchanges certificate pins and ICE credentials over an
// authenticated WebSocket for one configured host/viewer pair.
package signaling

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Dankular/RemView/runtime/session"
	"github.com/coder/websocket"
)

const (
	maxMessage   = 16 << 10
	pairTimeout  = 60 * time.Second
	deviceHeader = "X-RemView-Device"
	// PeerHeader names the remote device so a multi-device service can route before reading a message.
	PeerHeader = "X-RemView-Peer"
	// DeviceHeader names the authenticating device.
	DeviceHeader = deviceHeader
)

type ServerConfig struct {
	HostDevice, ViewerDevice       string
	HostTokenHash, ViewerTokenHash [32]byte
}

type ClientOptions struct {
	URL, Device, Peer, Token string
	Role                     session.Role
	Fingerprint              string
	RequiredPeerFingerprint  string
	RequireAllCapabilities   bool
	Candidates               session.ICECandidates
	Capabilities             uint16
	HTTPClient               *http.Client
}

type Peer struct {
	SessionID, Fingerprint string
	Candidates             session.ICECandidates
	Capabilities           uint16
}

type message struct {
	Version      int                   `json:"v"`
	Type         string                `json:"type"`
	ID           string                `json:"session_id,omitempty"`
	From         string                `json:"from,omitempty"`
	To           string                `json:"to"`
	Fingerprint  string                `json:"fingerprint_sha256"`
	ICE          session.ICECandidates `json:"ice"`
	Capabilities uint16                `json:"capabilities"`
	Expires      int64                 `json:"expires_at,omitempty"`
}

type invite struct {
	offer  message
	answer chan message
}

type server struct {
	cfg       ServerConfig
	mu        sync.Mutex
	host      chan invite
	hostReady chan struct{}
	viewer    bool
}

func NewServer(cfg ServerConfig) (http.Handler, error) {
	if !validDevice(cfg.HostDevice) || !validDevice(cfg.ViewerDevice) || cfg.HostDevice == cfg.ViewerDevice ||
		cfg.HostTokenHash == [32]byte{} || cfg.ViewerTokenHash == [32]byte{} || cfg.HostTokenHash == cfg.ViewerTokenHash {
		return nil, errors.New("configure two distinct identities and two distinct token hashes")
	}
	return &server{cfg: cfg, hostReady: make(chan struct{})}, nil
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil || r.Method != http.MethodGet {
		http.Error(w, "secure WebSocket required", http.StatusBadRequest)
		return
	}
	name := r.Header.Get(deviceHeader)
	var hash [32]byte
	role := session.Viewer
	switch name {
	case s.cfg.HostDevice:
		hash, role = s.cfg.HostTokenHash, session.Host
	case s.cfg.ViewerDevice:
		hash = s.cfg.ViewerTokenHash
	default:
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !validToken(token) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	digest := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare(digest[:], hash[:]) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxMessage)
	ctx, cancel := context.WithTimeout(r.Context(), pairTimeout)
	defer cancel()
	if role == session.Host {
		err = s.hostExchange(ctx, conn)
	} else {
		err = s.viewerExchange(ctx, conn)
	}
	if err != nil {
		_ = conn.Close(websocket.StatusPolicyViolation, "pairing did not complete")
		return
	}
	_ = conn.Close(websocket.StatusNormalClosure, "paired")
}

func (s *server) hostExchange(ctx context.Context, c *websocket.Conn) error {
	ready, err := read(ctx, c)
	if err != nil {
		return err
	}
	if err := validate(ready, "ready", s.cfg.ViewerDevice); err != nil || ready.ID != "" || ready.From != "" || ready.Expires != 0 {
		return errors.New("invalid host registration")
	}
	inbox := make(chan invite)
	s.mu.Lock()
	if s.host != nil {
		s.mu.Unlock()
		return errors.New("host already connected")
	}
	s.host = inbox
	close(s.hostReady)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.host = nil
		s.hostReady = make(chan struct{})
		s.mu.Unlock()
	}()
	// Keep a read pending while waiting, so a host that disappears is noticed and released at once instead of
	// staying registered until the timeout. The only message a host sends next is the answer to an offer.
	type incoming struct {
		m   message
		err error
	}
	next := make(chan incoming, 1)
	go func() { m, err := read(ctx, c); next <- incoming{m, err} }()
	var request invite
	select {
	case <-ctx.Done():
		return ctx.Err()
	case in := <-next:
		if in.err == nil {
			in.err = errors.New("unexpected message from host")
		}
		return in.err
	case request = <-inbox:
	}
	defer close(request.answer)
	request.offer.Capabilities &= ready.Capabilities
	if request.offer.Capabilities == 0 {
		return errors.New("no common capabilities")
	}
	if err := write(ctx, c, request.offer); err != nil {
		return err
	}
	var answer message
	select {
	case <-ctx.Done():
		return ctx.Err()
	case in := <-next:
		if in.err != nil {
			return in.err
		}
		answer = in.m
	}
	if err := validate(answer, "answer", s.cfg.ViewerDevice); err != nil || answer.ID != request.offer.ID ||
		answer.From != "" || answer.Expires != 0 || answer.Fingerprint != ready.Fingerprint ||
		!iceEqual(answer.ICE, ready.ICE) || answer.Capabilities != request.offer.Capabilities {
		return errors.New("invalid or mismatched pairing answer")
	}
	answer.From = s.cfg.HostDevice
	answer.Expires = request.offer.Expires
	select {
	case <-ctx.Done():
		return ctx.Err()
	case request.answer <- answer:
	}
	return nil
}

func (s *server) viewerExchange(ctx context.Context, c *websocket.Conn) error {
	s.mu.Lock()
	if s.viewer {
		s.mu.Unlock()
		return errors.New("viewer already connected")
	}
	s.viewer = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.viewer = false
		s.mu.Unlock()
	}()
	offer, err := read(ctx, c)
	if err != nil {
		return err
	}
	if err := validate(offer, "offer", s.cfg.HostDevice); err != nil || offer.ID != "" || offer.From != "" || offer.Expires != 0 {
		return errors.New("invalid viewer offer")
	}
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return err
	}
	offer.ID = hex.EncodeToString(entropy[:])
	offer.From = s.cfg.ViewerDevice
	offer.Expires = time.Now().Add(pairTimeout).Unix()
	s.mu.Lock()
	ready := s.hostReady
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-ready:
	}
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return errors.New("host disconnected")
	}
	answer := make(chan message)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case host <- invite{offer: offer, answer: answer}:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case response, ok := <-answer:
		if !ok {
			return errors.New("host declined pairing")
		}
		return write(ctx, c, response)
	}
}

// Exchange registers with a WSS pair service and returns the authorized remote
// fingerprint and transport path candidates.
func Exchange(ctx context.Context, cfg ClientOptions) (Peer, error) {
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Scheme != "wss" || u.Host == "" || u.User != nil || !validDevice(cfg.Device) || !validToken(cfg.Token) {
		return Peer{}, errors.New("a WSS URL, valid device and bearer token are required")
	}
	typ, answerType := "offer", "answer"
	if cfg.Role == session.Host {
		typ, answerType = "ready", "offer"
	} else if cfg.Role != session.Viewer {
		return Peer{}, errors.New("invalid pairing role")
	}
	local := message{Version: 1, Type: typ, To: cfg.Peer, Fingerprint: cfg.Fingerprint, ICE: cfg.Candidates, Capabilities: cfg.Capabilities}
	if err := validate(local, typ, cfg.Peer); err != nil {
		return Peer{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, pairTimeout)
	defer cancel()
	header := make(http.Header)
	header.Set(deviceHeader, cfg.Device)
	header.Set(PeerHeader, cfg.Peer)
	header.Set("Authorization", "Bearer "+cfg.Token)
	httpClient := *http.DefaultClient
	if cfg.HTTPClient != nil {
		httpClient = *cfg.HTTPClient
	}
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return errors.New("signaling WebSocket redirects are forbidden")
	}
	conn, _, err := websocket.Dial(ctx, cfg.URL, &websocket.DialOptions{HTTPClient: &httpClient, HTTPHeader: header})
	if err != nil {
		return Peer{}, fmt.Errorf("open pairing WebSocket: %w", err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxMessage)
	if err := write(ctx, conn, local); err != nil {
		return Peer{}, err
	}
	remote, err := read(ctx, conn)
	if err != nil {
		return Peer{}, err
	}
	now := time.Now().Unix()
	if err := validate(remote, answerType, cfg.Device); err != nil || remote.From != cfg.Peer || !validHex(remote.ID, 16) ||
		remote.Expires < now || remote.Expires > now+int64(pairTimeout/time.Second) ||
		remote.Capabilities&^cfg.Capabilities != 0 {
		return Peer{}, errors.New("pairing returned an invalid peer identity, capability set, or expiration")
	}
	if cfg.RequireAllCapabilities && remote.Capabilities != cfg.Capabilities {
		return Peer{}, errors.New("the peer did not authorize all required capabilities")
	}
	if cfg.RequiredPeerFingerprint != "" && !strings.EqualFold(remote.Fingerprint, cfg.RequiredPeerFingerprint) {
		return Peer{}, errors.New("signaling returned a different certificate fingerprint")
	}
	if cfg.Role == session.Host {
		local.Type = "answer"
		local.ID = remote.ID
		local.Capabilities = remote.Capabilities
		if err := write(ctx, conn, local); err != nil {
			return Peer{}, err
		}
		// A normal close acknowledges that the service accepted the answer.
		if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
			return Peer{}, errors.New("pairing server did not acknowledge the host answer")
		}
	}
	return Peer{SessionID: remote.ID, Fingerprint: remote.Fingerprint, Candidates: remote.ICE, Capabilities: remote.Capabilities}, nil
}

func read(ctx context.Context, c *websocket.Conn) (message, error) {
	kind, data, err := c.Read(ctx)
	if err != nil {
		return message{}, err
	}
	if kind != websocket.MessageText {
		return message{}, errors.New("pairing messages must use JSON text")
	}
	if err := uniqueFields(data); err != nil {
		return message{}, err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var m message
	err = d.Decode(&m)
	return m, err
}

func write(ctx context.Context, c *websocket.Conn, m message) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(data) > maxMessage {
		return errors.New("pairing message exceeds size limit")
	}
	return c.Write(ctx, websocket.MessageText, data)
}

func validate(m message, wantType, wantTo string) error {
	const caps = session.CapabilityVideo | session.CapabilityGamepad | session.CapabilityNativeGamepad | session.CapabilityKeyboardMouse
	if m.Version != 1 || m.Type != wantType || !validDevice(m.To) || m.To != wantTo ||
		!validHex(m.Fingerprint, 32) || m.Capabilities == 0 || m.Capabilities&^caps != 0 {
		return errors.New("invalid pairing message")
	}
	if len(m.ICE.Ufrag) < 4 || len(m.ICE.Ufrag) > 256 || len(m.ICE.Password) < 22 || len(m.ICE.Password) > 256 ||
		strings.ContainsAny(m.ICE.Ufrag+m.ICE.Password, " \r\n\t") || len(m.ICE.Candidates) == 0 || len(m.ICE.Candidates) > 64 {
		return errors.New("invalid ICE credentials or candidate count")
	}
	for _, candidate := range m.ICE.Candidates {
		if len(candidate) == 0 || len(candidate) > 1024 || strings.ContainsAny(candidate, "\r\n\x00") {
			return errors.New("invalid ICE candidate")
		}
	}
	return nil
}

// ValidDevice reports whether s is an acceptable device identifier.
func ValidDevice(s string) bool { return validDevice(s) }

func validDevice(s string) bool {
	return len(s) > 0 && len(s) <= 128 && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_')
	}) < 0
}

func validToken(s string) bool {
	return len(s) >= 32 && len(s) <= 256 && strings.IndexFunc(s, func(r rune) bool { return r < '!' || r > '~' }) < 0
}

func validHex(s string, n int) bool {
	if len(s) != n*2 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func iceEqual(a, b session.ICECandidates) bool {
	if a.Ufrag != b.Ufrag || a.Password != b.Password || len(a.Candidates) != len(b.Candidates) {
		return false
	}
	for i := range a.Candidates {
		if a.Candidates[i] != b.Candidates[i] {
			return false
		}
	}
	return true
}

func uniqueFields(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var visit func(int) error
	visit = func(depth int) error {
		if depth > 16 {
			return errors.New("pairing JSON nesting exceeds limit")
		}
		token, err := d.Token()
		if err != nil {
			return err
		}
		if token != json.Delim('{') && token != json.Delim('[') {
			return nil
		}
		keys := make(map[string]bool)
		for d.More() {
			if token == json.Delim('{') {
				key, err := d.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				name = strings.ToLower(name)
				if !ok || keys[name] {
					return errors.New("duplicate or invalid pairing key")
				}
				keys[name] = true
			}
			if err := visit(depth + 1); err != nil {
				return err
			}
		}
		_, err = d.Token()
		return err
	}
	if err := visit(0); err != nil {
		return err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("pairing message has trailing data")
	}
	return nil
}

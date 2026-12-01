package session

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/stun/v4"
)

const maxICECandidates = 64

type ICEServer struct {
	URL, Username, Password string
}

type ICEOptions struct {
	Servers                    []ICEServer
	RelayOnly, IncludeLoopback bool
	BindIP                     string
}

// ICECandidates must travel over the same authenticated signaling path as the peer fingerprint.
type ICECandidates struct {
	Ufrag      string   `json:"ice_ufrag"`
	Password   string   `json:"ice_pwd"`
	Candidates []string `json:"candidates"`
}

type ICEPath struct {
	agent *ice.Agent
	used  atomic.Bool

	closeOnce sync.Once
	closed    chan struct{}

	mu                    sync.RWMutex
	localType, remoteType string
}

func GatherICE(ctx context.Context, config ICEOptions) (*ICEPath, ICECandidates, error) {
	types := []ice.CandidateType{ice.CandidateTypeHost}
	var urls []*stun.URI
	if len(config.Servers) > 8 {
		return nil, ICECandidates{}, errors.New("too many ICE servers")
	}
	hasRelay, hasSTUN := false, false
	for _, server := range config.Servers {
		if len(server.URL) > 1024 || strings.Contains(server.URL, "@") {
			return nil, ICECandidates{}, errors.New("invalid ICE server URL")
		}
		uri, err := stun.ParseURI(server.URL)
		if err != nil || uri.Proto != stun.ProtoTypeUDP {
			return nil, ICECandidates{}, errors.New("ICE server must be a UDP STUN or TURN URL")
		}
		switch uri.Scheme {
		case stun.SchemeTypeSTUN:
			hasSTUN = true
			if server.Username != "" || server.Password != "" {
				return nil, ICECandidates{}, errors.New("STUN server does not accept TURN credentials")
			}
		case stun.SchemeTypeTURN:
			if server.Username == "" || server.Password == "" {
				return nil, ICECandidates{}, errors.New("TURN requires a username and password")
			}
			uri.Username, uri.Password = server.Username, server.Password
			hasRelay = true
		default:
			return nil, ICECandidates{}, errors.New("ICE server must be a UDP STUN or TURN URL")
		}
		urls = append(urls, uri)
	}
	switch {
	case config.RelayOnly && hasRelay:
		types = []ice.CandidateType{ice.CandidateTypeRelay}
	case config.RelayOnly:
		return nil, ICECandidates{}, errors.New("relay-only ICE needs an authenticated TURN server")
	default:
		if hasSTUN {
			types = append(types, ice.CandidateTypeServerReflexive)
		}
		if hasRelay {
			types = append(types, ice.CandidateTypeRelay)
		}
	}
	opts := []ice.AgentOption{
		ice.WithCandidateTypes(types),
		ice.WithUrls(urls),
		ice.WithNetworkTypes([]ice.NetworkType{ice.NetworkTypeUDP4, ice.NetworkTypeUDP6}),
		ice.WithMulticastDNSMode(ice.MulticastDNSModeDisabled),
		ice.WithSTUNGatherTimeout(3 * time.Second),
		ice.WithKeepaliveInterval(time.Second),
		ice.WithDisconnectedTimeout(peerTimeout),
	}
	if config.IncludeLoopback {
		opts = append(opts, ice.WithIncludeLoopback())
	}
	if config.BindIP != "" {
		ip := net.ParseIP(config.BindIP)
		if ip == nil || ip.IsUnspecified() || ip.IsMulticast() {
			return nil, ICECandidates{}, errors.New("invalid ICE bind address")
		}
		opts = append(opts, ice.WithIPFilter(ip.Equal))
	}

	agent, err := ice.NewAgentWithOptions(opts...)
	if err != nil {
		return nil, ICECandidates{}, fmt.Errorf("configure ICE: %w", err)
	}
	path := &ICEPath{agent: agent, closed: make(chan struct{})}
	bundle, err := gatherICE(ctx, agent)
	if err != nil {
		path.Close()
		return nil, ICECandidates{}, err
	}
	return path, bundle, nil
}

func gatherICE(ctx context.Context, agent *ice.Agent) (ICECandidates, error) {
	gathered := make(chan struct{})
	if err := agent.OnCandidate(func(candidate ice.Candidate) {
		if candidate == nil {
			close(gathered)
		}
	}); err != nil {
		return ICECandidates{}, err
	}
	if err := agent.GatherCandidates(); err != nil {
		return ICECandidates{}, err
	}
	select {
	case <-ctx.Done():
		return ICECandidates{}, ctx.Err()
	case <-gathered:
	}
	ufrag, pwd, err := agent.GetLocalUserCredentials()
	if err != nil {
		return ICECandidates{}, err
	}
	candidates, err := agent.GetLocalCandidates()
	if err != nil {
		return ICECandidates{}, err
	}
	if len(candidates) == 0 || len(candidates) > maxICECandidates {
		return ICECandidates{}, errors.New("ICE gathered outside the supported candidate count")
	}
	out := ICECandidates{Ufrag: ufrag, Password: pwd}
	for _, candidate := range candidates {
		out.Candidates = append(out.Candidates, candidate.Marshal())
	}
	return out, nil
}

// Open nominates one UDP pair and consumes the gathered path.
func (p *ICEPath) Open(ctx context.Context, remote ICECandidates, identity *Identity, fingerprint string, options Options) (*Session, error) {
	if !p.used.CompareAndSwap(false, true) {
		return nil, errors.New("gather a fresh ICE path before pairing again")
	}
	association, err := p.open(ctx, remote, identity, fingerprint, options)
	if err != nil {
		p.Close()
	}
	return association, err
}

func (p *ICEPath) open(ctx context.Context, remote ICECandidates, identity *Identity, fingerprint string, options Options) (*Session, error) {
	if err := options.setDefaults(); err != nil {
		return nil, err
	}
	if len(remote.Candidates) == 0 || len(remote.Candidates) > maxICECandidates ||
		!validICECredential(remote.Ufrag, 4) || !validICECredential(remote.Password, 22) {
		return nil, errors.New("invalid peer ICE credentials or candidate count")
	}
	for _, raw := range remote.Candidates {
		if len(raw) == 0 || len(raw) > 1024 || strings.ContainsAny(raw, "\r\n") {
			return nil, errors.New("invalid ICE candidate size or framing")
		}
		candidate, err := ice.UnmarshalCandidate(raw)
		if err != nil || !validRemoteCandidate(candidate) {
			return nil, errors.New("peer ICE candidate must be a unicast UDP component 1 address")
		}
		if err := p.agent.AddRemoteCandidate(candidate); err != nil {
			return nil, errors.New("peer ICE candidate rejected")
		}
	}
	nomination, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var link *ice.Conn
	var err error
	if options.Role == Viewer {
		link, err = p.agent.Dial(nomination, remote.Ufrag, remote.Password)
	} else {
		link, err = p.agent.Accept(nomination, remote.Ufrag, remote.Password)
	}
	if err != nil {
		return nil, fmt.Errorf("nominate ICE pair: %w", err)
	}
	pair, err := p.agent.GetSelectedCandidatePair()
	if err != nil || pair == nil || link.LocalAddr() == nil || link.RemoteAddr() == nil {
		return nil, errors.New("ICE did not select a UDP pair")
	}
	p.mu.Lock()
	p.localType, p.remoteType = pair.Local.Type().String(), pair.Remote.Type().String()
	p.mu.Unlock()
	options.relay = pair.Local.Type() == ice.CandidateTypeRelay || pair.Remote.Type() == ice.CandidateTypeRelay
	path := &icePacketConn{
		Conn: link, path: p, local: link.LocalAddr(), peer: link.RemoteAddr(),
		mtu: maxDatagram - options.relayOverhead(),
	}
	go path.monitorConsent()
	return openDTLS(ctx, path, path.peer, identity, fingerprint, options)
}

func validRemoteCandidate(candidate ice.Candidate) bool {
	if candidate == nil || !candidate.NetworkType().IsUDP() || candidate.Component() != 1 ||
		candidate.Port() <= 0 || candidate.Port() > 65535 {
		return false
	}
	switch candidate.Type() {
	case ice.CandidateTypeHost, ice.CandidateTypePeerReflexive, ice.CandidateTypeServerReflexive, ice.CandidateTypeRelay:
	default:
		return false
	}
	addr, err := netip.ParseAddr(candidate.Address())
	return err == nil && !addr.IsUnspecified() && !addr.IsMulticast() && addr != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}

func validICECredential(value string, minimum int) bool {
	if len(value) < minimum || len(value) > 256 {
		return false
	}
	for _, ch := range value {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '+' || ch == '/') {
			return false
		}
	}
	return true
}

func (p *ICEPath) SelectedPath() (localType, remoteType string) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.localType, p.remoteType
}

func (p *ICEPath) Close() error {
	var err error
	p.closeOnce.Do(func() {
		close(p.closed)
		err = p.agent.Close()
	})
	return err
}

type icePacketConn struct {
	*ice.Conn
	path        *ICEPath
	local, peer net.Addr
	mtu         int
}

func (c *icePacketConn) Close() error { return c.path.Close() }

func (c *icePacketConn) selected() bool {
	local, remote := c.LocalAddr(), c.RemoteAddr()
	return local != nil && remote != nil && local.String() == c.local.String() && remote.String() == c.peer.String()
}

func (c *icePacketConn) monitorConsent() {
	lastResponse := time.Now()
	var responseCount uint64
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-c.path.closed:
			return
		case now := <-ticker.C:
			if pair, ok := c.path.agent.GetSelectedCandidatePairStats(); ok && pair.ResponsesReceived > responseCount {
				responseCount = pair.ResponsesReceived
				lastResponse = now
			}
			if !c.selected() || now.Sub(lastResponse) >= peerTimeout {
				c.path.Close()
				return
			}
		}
	}
}

func (c *icePacketConn) ReadFrom(data []byte) (int, net.Addr, error) {
	for {
		if !c.selected() {
			return 0, nil, errors.New("ICE nominated pair changed")
		}
		n, err := c.Read(data)
		if err != nil {
			return 0, nil, err
		}
		if n <= c.mtu {
			return n, c.peer, nil
		}
	}
}

func (c *icePacketConn) WriteTo(data []byte, addr net.Addr) (int, error) {
	if !c.selected() || addr.String() != c.peer.String() || len(data) > c.mtu {
		return 0, errors.New("DTLS write violated the nominated ICE pair or size")
	}
	return c.Write(data)
}

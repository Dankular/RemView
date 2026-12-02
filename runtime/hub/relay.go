package hub

import (
	"errors"
	"net"
	"time"

	"github.com/pion/turn/v5"
)

const turnRealm = "remview"

type RelayConfig struct {
	Listen           string // UDP listen address, e.g. ":3478"
	PublicIP         net.IP
	MinPort, MaxPort uint16
	Secret           string
	// AllowPrivatePeers permits relaying to loopback and private addresses (tests, LAN-only deployments).
	AllowPrivatePeers bool
}

// StartRelay runs a TURN server that accepts only the registry-minted, time-limited credentials.
func StartRelay(cfg RelayConfig) (*turn.Server, error) {
	if cfg.Secret == "" || cfg.PublicIP == nil || cfg.MinPort == 0 || cfg.MaxPort < cfg.MinPort {
		return nil, errors.New("relay needs a secret, public IP, and port range")
	}
	conn, err := net.ListenPacket("udp4", cfg.Listen)
	if err != nil {
		return nil, err
	}
	server, err := turn.NewServer(turn.ServerConfig{
		Realm:              turnRealm,
		AuthHandler:        turn.LongTermTURNRESTAuthHandler(cfg.Secret, nil),
		AllocationLifetime: 10 * time.Minute,
		PacketConnConfigs: []turn.PacketConnConfig{{
			PacketConn: conn,
			RelayAddressGenerator: &turn.RelayAddressGeneratorPortRange{
				RelayAddress: cfg.PublicIP, Address: "0.0.0.0", MinPort: cfg.MinPort, MaxPort: cfg.MaxPort, MaxRetries: 10,
			},
			// Peers are other nodes on the public Internet; never relay into the hub's own networks.
			PermissionHandler: func(_ net.Addr, peer net.IP) bool {
				return cfg.AllowPrivatePeers || !(peer.IsLoopback() || peer.IsPrivate() || peer.IsLinkLocalUnicast() || peer.IsUnspecified() || peer.IsMulticast())
			},
		}},
	})
	if err != nil {
		conn.Close()
		return nil, err
	}
	return server, nil
}

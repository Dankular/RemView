package session

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pion/dtls/v3"
	pionelliptic "github.com/pion/dtls/v3/pkg/crypto/elliptic"
)

const applicationProtocol = "remview/1"

var ErrPeerIdentity = errors.New("peer certificate did not match the paired identity")

type Identity struct {
	certificate tls.Certificate
	fingerprint [sha256.Size]byte
	used        atomic.Bool
}

func NewIdentity() (*Identity, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	if serial.Sign() == 0 {
		serial.SetInt64(1)
	}
	now := time.Now()
	leaf := &x509.Certificate{
		SerialNumber:          serial,
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return makeIdentity(der, key)
}

func makeIdentity(der []byte, key *ecdsa.PrivateKey) (*Identity, error) {
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	public, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || public.Curve != elliptic.P256() || !public.Equal(&key.PublicKey) {
		return nil, errors.New("identity must contain a matching ECDSA P-256 certificate and key")
	}
	return &Identity{
		certificate: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf},
		fingerprint: sha256.Sum256(der),
	}, nil
}

// ValidFor reports whether the certificate is valid now and for at least d more.
func (i *Identity) ValidFor(d time.Duration) bool {
	leaf := i.certificate.Leaf
	return leaf != nil && !time.Now().Before(leaf.NotBefore) && time.Now().Add(d).Before(leaf.NotAfter)
}

func (i *Identity) Fingerprint() string {
	return hex.EncodeToString(i.fingerprint[:])
}

func (i *Identity) MarshalPEM() ([]byte, error) {
	key, err := x509.MarshalPKCS8PrivateKey(i.certificate.PrivateKey)
	if err != nil {
		return nil, err
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: i.certificate.Certificate[0]})
	return append(cert, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})...), nil
}

func ParseIdentityPEM(data []byte) (*Identity, error) {
	cert, remainder := pem.Decode(data)
	if cert == nil || cert.Type != "CERTIFICATE" {
		return nil, errors.New("missing identity certificate")
	}
	key, remainder := pem.Decode(remainder)
	if key == nil || key.Type != "PRIVATE KEY" || strings.TrimSpace(string(remainder)) != "" {
		return nil, errors.New("missing identity private key or unexpected trailing data")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(key.Bytes)
	if err != nil {
		return nil, err
	}
	private, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || private.Curve != elliptic.P256() {
		return nil, errors.New("identity key must be ECDSA P-256")
	}
	return makeIdentity(cert.Bytes, private)
}

func Listen(address string) (*net.UDPConn, error) {
	bind, err := net.ResolveUDPAddr("udp", address)
	if err != nil {
		return nil, err
	}
	return net.ListenUDP("udp", bind)
}

// Open pairs a bound UDP socket to an expected remote address and certificate.
// It owns socket on entry. The calling context controls the resulting session.
func Open(ctx context.Context, socket *net.UDPConn, peerAddr string, identity *Identity, peerFingerprint string, options Options) (*Session, error) {
	if socket == nil {
		return nil, errors.New("a bound UDP socket is required")
	}
	peer, err := net.ResolveUDPAddr("udp", peerAddr)
	if err != nil || peer.IP == nil || peer.IP.IsUnspecified() || peer.IP.IsMulticast() || peer.Port == 0 {
		socket.Close()
		return nil, errors.New("a specific peer UDP address is required")
	}
	return openDTLS(ctx, &pairedSocket{UDPConn: socket, peer: udpAddress(peer)}, peer, identity, peerFingerprint, options)
}

func openDTLS(ctx context.Context, path net.PacketConn, peer net.Addr, identity *Identity, peerFingerprint string, options Options) (*Session, error) {
	if err := options.setDefaults(); err != nil {
		path.Close()
		return nil, err
	}
	pin, err := hex.DecodeString(peerFingerprint)
	if err != nil || len(pin) != sha256.Size || hex.EncodeToString(pin) != peerFingerprint {
		path.Close()
		return nil, errors.New("peer fingerprint must be 64 lowercase SHA-256 hexadecimal digits")
	}
	if identity == nil || identity.certificate.Leaf == nil || !leafAllows(identity.certificate.Leaf, options.Role == Host) {
		path.Close()
		return nil, errors.New("a valid local identity is required")
	}
	if !identity.used.CompareAndSwap(false, true) {
		path.Close()
		return nil, errors.New("generate a fresh identity before pairing again")
	}

	verify := func(raw [][]byte, _ [][]*x509.Certificate) error {
		if len(raw) == 0 {
			return ErrPeerIdentity
		}
		sum := sha256.Sum256(raw[0])
		if subtle.ConstantTimeCompare(sum[:], pin) != 1 {
			return ErrPeerIdentity
		}
		leaf, parseErr := x509.ParseCertificate(raw[0])
		if parseErr != nil || !leafAllows(leaf, options.Role == Viewer) {
			return ErrPeerIdentity
		}
		return nil
	}
	mtu := maxDatagram - options.relayOverhead()
	peerOptions := []dtls.Option{
		dtls.WithCertificates(identity.certificate),
		dtls.WithCipherSuites(dtls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256),
		dtls.WithSignatureSchemes(tls.ECDSAWithP256AndSHA256),
		dtls.WithEllipticCurves(pionelliptic.P256),
		dtls.WithExtendedMasterSecret(dtls.RequireExtendedMasterSecret),
		dtls.WithSupportedProtocols(applicationProtocol),
		dtls.WithVerifyPeerCertificate(verify),
		dtls.WithReplayProtectionWindow(2048),
		dtls.WithMTU(mtu),
		dtls.WithFlightInterval(250 * time.Millisecond),
	}

	var conn *dtls.Conn
	if options.Role == Host {
		serverOptions := make([]dtls.ServerOption, 0, len(peerOptions)+1)
		for _, option := range peerOptions {
			serverOptions = append(serverOptions, option)
		}
		serverOptions = append(serverOptions, dtls.WithClientAuth(dtls.RequireAnyClientCert))
		conn, err = dtls.ServerWithOptions(path, peer, serverOptions...)
	} else {
		clientOptions := make([]dtls.ClientOption, 0, len(peerOptions)+1)
		for _, option := range peerOptions {
			clientOptions = append(clientOptions, option)
		}
		// The out-of-band fingerprint replaces a public CA identity for this certificate.
		clientOptions = append(clientOptions, dtls.WithInsecureSkipVerify(true))
		conn, err = dtls.ClientWithOptions(path, peer, clientOptions...)
	}
	if err != nil {
		path.Close()
		return nil, fmt.Errorf("configure DTLS: %w", err)
	}
	handshake, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := conn.HandshakeContext(handshake); err != nil {
		conn.Close()
		return nil, fmt.Errorf("DTLS handshake: %w", err)
	}
	state, ok := conn.ConnectionState()
	if !ok || state.NegotiatedProtocol != applicationProtocol || state.CipherSuiteID != dtls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256 {
		conn.Close()
		return nil, errors.New("DTLS negotiated a profile outside RemoteView v1")
	}
	return startSession(ctx, conn, options), nil
}

func leafAllows(leaf *x509.Certificate, server bool) bool {
	key, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	now := time.Now()
	if !ok || key.Curve != elliptic.P256() || leaf.IsCA || now.Before(leaf.NotBefore) ||
		now.After(leaf.NotAfter) || leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
		return false
	}
	required := x509.ExtKeyUsageClientAuth
	if server {
		required = x509.ExtKeyUsageServerAuth
	}
	for _, usage := range leaf.ExtKeyUsage {
		if usage == required {
			return true
		}
	}
	return false
}

const maxDatagram = 1200

type pairedSocket struct {
	*net.UDPConn
	peer netip.AddrPort
}

func udpAddress(a *net.UDPAddr) netip.AddrPort {
	p := a.AddrPort()
	return netip.AddrPortFrom(p.Addr().Unmap(), p.Port())
}

func (s *pairedSocket) ReadFrom(dst []byte) (int, net.Addr, error) {
	var wire [maxDatagram + 1]byte
	for {
		n, from, err := s.UDPConn.ReadFromUDP(wire[:])
		if err != nil {
			return 0, nil, err
		}
		if udpAddress(from) == s.peer && n <= maxDatagram && n <= len(dst) {
			return copy(dst, wire[:n]), from, nil
		}
	}
}

func (s *pairedSocket) WriteTo(wire []byte, target net.Addr) (int, error) {
	addr, ok := target.(*net.UDPAddr)
	if !ok || udpAddress(addr) != s.peer || len(wire) > maxDatagram {
		return 0, errors.New("DTLS write violated the paired UDP address or datagram size")
	}
	return s.UDPConn.WriteToUDP(wire, addr)
}

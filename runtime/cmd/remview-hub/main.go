// remview-hub runs the node registry, signaling router and relay, and administers the approved list.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Dankular/RemView/runtime/hub"
)

const usage = `usage:
  remview-hub serve --data DIR --public-ip IP [--listen :8444] [--turn-listen :3478] [--turn-ports 49152-49252]
  remview-hub fingerprint --data DIR
  remview-hub node add    --data DIR --id ID [--name N] [--host] [--controllers a,b]   approve a node, print its token
  remview-hub node code   --data DIR --id ID [--name N] [--host] [--controllers a,b]   print a 10-minute pairing code
  remview-hub node allow  --data DIR --target HOSTID --controller ID
  remview-hub node revoke --data DIR --id ID
  remview-hub node list   --data DIR`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "remview-hub:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "serve":
		return serve(args[1:])
	case "fingerprint":
		fs := flag.NewFlagSet("fingerprint", flag.ContinueOnError)
		data := fs.String("data", "", "data directory")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		cert, err := tls.LoadX509KeyPair(filepath.Join(*data, "cert.pem"), filepath.Join(*data, "key.pem"))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(cert.Certificate[0])
		fmt.Println(hex.EncodeToString(sum[:]))
		return nil
	case "node":
		return node(args[1:])
	}
	return errors.New(usage)
}

func node(args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	fs := flag.NewFlagSet("node "+args[0], flag.ContinueOnError)
	data := fs.String("data", "", "data directory")
	id := fs.String("id", "", "node ID")
	name := fs.String("name", "", "display name")
	host := fs.Bool("host", false, "node can be controlled")
	controllers := fs.String("controllers", "", "comma-separated node IDs allowed to control this host")
	target := fs.String("target", "", "host node ID (allow)")
	controller := fs.String("controller", "", "controller node ID")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *data == "" {
		return errors.New("--data is required")
	}
	reg, err := hub.OpenRegistry(filepath.Join(*data, "hub.json"))
	if err != nil {
		return err
	}
	var ctl []string
	if *controllers != "" {
		ctl = strings.Split(*controllers, ",")
	}
	switch args[0] {
	case "add":
		token, err := reg.AddNode(*id, *name, *host, ctl)
		if err != nil {
			return err
		}
		fmt.Println(token)
	case "code":
		code, err := reg.NewCode(*id, *name, *host, ctl)
		if err != nil {
			return err
		}
		fmt.Println(code)
	case "allow":
		return reg.Allow(*target, *controller)
	case "revoke":
		return reg.Revoke(*id)
	case "list":
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tNAME\tHOST\tCONTROLLERS")
		for _, n := range reg.Nodes() {
			fmt.Fprintf(w, "%s\t%s\t%v\t%s\n", n.ID, n.Name, n.Host, strings.Join(n.Controllers, ","))
		}
		return w.Flush()
	default:
		return errors.New(usage)
	}
	return nil
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	data := fs.String("data", "", "data directory (hub.json, cert.pem, key.pem, turn.secret)")
	listen := fs.String("listen", ":8444", "HTTPS listen address")
	turnListen := fs.String("turn-listen", ":3478", "relay UDP listen address, or empty to disable")
	ports := fs.String("turn-ports", "49152-49252", "relay allocation UDP port range")
	publicIP := fs.String("public-ip", "", "public IPv4 address of this host")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ip := net.ParseIP(*publicIP).To4()
	if *data == "" || ip == nil {
		return errors.New("--data and --public-ip are required")
	}
	if err := os.MkdirAll(*data, 0o700); err != nil {
		return err
	}
	cert, err := loadOrCreateCert(*data, ip)
	if err != nil {
		return err
	}
	reg, err := hub.OpenRegistry(filepath.Join(*data, "hub.json"))
	if err != nil {
		return err
	}
	cfg := hub.Config{Registry: reg}
	auditFile, err := os.OpenFile(filepath.Join(*data, "audit.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer auditFile.Close()
	cfg.Audit = auditFile
	if *turnListen != "" {
		secret, err := loadOrCreateSecret(filepath.Join(*data, "turn.secret"))
		if err != nil {
			return err
		}
		lo, hi, ok := strings.Cut(*ports, "-")
		min, err1 := strconv.ParseUint(lo, 10, 16)
		max, err2 := strconv.ParseUint(hi, 10, 16)
		if !ok || err1 != nil || err2 != nil {
			return errors.New("--turn-ports must look like 49152-49252")
		}
		_, port, err := net.SplitHostPort(*turnListen)
		if err != nil {
			return err
		}
		relay, err := hub.StartRelay(hub.RelayConfig{Listen: *turnListen, PublicIP: ip, MinPort: uint16(min), MaxPort: uint16(max), Secret: secret})
		if err != nil {
			return err
		}
		defer relay.Close()
		cfg.TURNSecret = secret
		cfg.TURNURLs = []string{"turn:" + ip.String() + ":" + port}
	}
	server := http.Server{
		Addr: *listen, Handler: hub.New(cfg).Handler(), ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 8 << 10,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}},
	}
	sum := sha256.Sum256(cert.Certificate[0])
	fmt.Fprintf(os.Stderr, "remview-hub listening on %s, certificate sha256 %s\n", *listen, hex.EncodeToString(sum[:]))
	go func() {
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt)
		<-c
		server.Close()
	}()
	if err := server.ListenAndServeTLS("", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func loadOrCreateSecret(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) >= 32 {
		return strings.TrimSpace(string(b)), nil
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	s := hex.EncodeToString(raw[:])
	return s, os.WriteFile(path, []byte(s+"\n"), 0o600)
}

func loadOrCreateCert(dir string, ip net.IP) (tls.Certificate, error) {
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if c, err := tls.LoadX509KeyPair(certPath, keyPath); err == nil {
		return c, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "remview-hub"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(10, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{ip, net.IPv4(127, 0, 0, 1)}, DNSNames: []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return tls.Certificate{}, err
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return tls.Certificate{}, err
	}
	return tls.LoadX509KeyPair(certPath, keyPath)
}

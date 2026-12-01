package main

import (
	"crypto/tls"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/Dankular/RemView/runtime/signaling"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:17690", "TLS signaling listener")
	cert := flag.String("cert", "", "TLS certificate PEM")
	key := flag.String("key", "", "TLS private key PEM")
	host := flag.String("host", "", "device ID authorized as host")
	viewer := flag.String("viewer", "", "device ID authorized as viewer")
	hostHash := flag.String("host-token-sha256", "", "hex SHA-256 of the host bearer token")
	viewerHash := flag.String("viewer-token-sha256", "", "hex SHA-256 of the viewer bearer token")
	flag.Parse()
	h, hErr := tokenHash(*hostHash)
	v, vErr := tokenHash(*viewerHash)
	if err := errors.Join(hErr, vErr); err != nil || *cert == "" || *key == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "configure a TLS certificate/key and distinct host and viewer token hashes")
		os.Exit(2)
	}
	handler, err := signaling.NewServer(signaling.ServerConfig{
		HostDevice: *host, ViewerDevice: *viewer, HostTokenHash: h, ViewerTokenHash: v,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	mux := http.NewServeMux()
	mux.Handle("/v1/signaling", handler)
	server := http.Server{
		Addr: *listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 8 << 10,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13},
	}
	if err := server.ListenAndServeTLS(*cert, *key); err != nil {
		fmt.Fprintln(os.Stderr, "signaling:", err)
		os.Exit(1)
	}
}

func tokenHash(s string) ([32]byte, error) {
	var digest [32]byte
	result, err := hex.DecodeString(s)
	if len(result) != len(digest) || err != nil {
		return digest, errors.New("token hash must be a 32-byte hex SHA-256 digest")
	}
	copy(digest[:], result)
	return digest, nil
}

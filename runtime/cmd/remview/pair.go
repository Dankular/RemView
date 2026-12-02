package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Dankular/RemView/runtime/session"
	"github.com/Dankular/RemView/runtime/signaling"
)

func openSession(ctx context.Context, cfg config, identity *session.Identity, options session.Options) (*session.Session, func(), error) {
	if cfg.hubFile != "" {
		return openHubSession(ctx, cfg, identity, options)
	}
	if cfg.signal == "" {
		udp, err := session.Listen(cfg.listen)
		if err != nil {
			return nil, nil, err
		}
		peer, err := session.Open(ctx, udp, cfg.peer, identity, cfg.pin, options)
		if err != nil {
			udp.Close()
			return nil, nil, err
		}
		return peer, func() { _ = udp.Close() }, nil
	}
	var ice session.ICEOptions
	if cfg.iceFile != "" {
		f, err := os.Open(cfg.iceFile)
		if err != nil {
			return nil, nil, err
		}
		reader := json.NewDecoder(io.LimitReader(f, 16<<10))
		reader.DisallowUnknownFields()
		err = errors.Join(reader.Decode(&ice), f.Close())
		if err != nil {
			return nil, nil, err
		}
	}
	token, err := readSmallFile(cfg.tokenFile, 512)
	if err != nil {
		return nil, nil, err
	}
	client, err := signalingClient(cfg.caFile)
	if err != nil {
		return nil, nil, err
	}
	defer client.CloseIdleConnections()
	path, candidates, err := session.GatherICE(ctx, ice)
	if err != nil {
		return nil, nil, err
	}
	remote, err := signaling.Exchange(ctx, signaling.ClientOptions{
		URL: cfg.signal, Device: cfg.device, Peer: cfg.peerDevice, Token: strings.TrimSpace(string(token)),
		Role: cfg.role, Fingerprint: identity.Fingerprint(), Candidates: candidates,
		Capabilities: options.Capabilities, HTTPClient: client,
		RequiredPeerFingerprint: cfg.pin, RequireAllCapabilities: true,
	})
	if err != nil {
		path.Close()
		return nil, nil, err
	}
	peer, err := path.Open(ctx, remote.Candidates, identity, remote.Fingerprint, options)
	if err != nil {
		path.Close()
		return nil, nil, err
	}
	localType, remoteType := path.SelectedPath()
	fmt.Fprintf(os.Stderr, "ICE nominated %s to %s UDP\n", localType, remoteType)
	return peer, func() { _ = path.Close() }, nil
}

func signalingClient(caFile string) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS13}
	if caFile != "" {
		pem, err := readSmallFile(caFile, 64<<10)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("signaling CA file contained no valid certificates")
		}
		transport.TLSClientConfig.RootCAs = pool
	}
	return &http.Client{
		Transport: transport,
		Timeout:   65 * time.Second,
	}, nil
}

func readSmallFile(path string, maximum int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(maximum)+1))
	if err == nil && len(data) > maximum {
		err = errors.New("configuration file exceeds its size limit")
	}
	return data, err
}

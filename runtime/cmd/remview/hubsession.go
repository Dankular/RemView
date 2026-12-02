package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/Dankular/RemView/runtime/hubclient"
	"github.com/Dankular/RemView/runtime/session"
	"github.com/Dankular/RemView/runtime/signaling"
)

// errNoViewer means no approved viewer asked to connect during this wait; callers wait again.
var errNoViewer = errors.New("no viewer connected")

type paired struct {
	session *session.Session
	closer  func()
	err     error
}

func iceFor(client *hubclient.Client, transport string) (session.ICEOptions, error) {
	ice, err := client.ICE()
	if err != nil {
		if transport == "relay" {
			return ice, err
		}
		return session.ICEOptions{}, nil // direct-only still works without hub servers
	}
	switch transport {
	case "direct":
		ice.Servers = slices.DeleteFunc(ice.Servers, func(s session.ICEServer) bool { return strings.HasPrefix(s.URL, "turn:") })
	case "relay":
		ice.RelayOnly = true
	}
	return ice, nil
}

func openHubSession(ctx context.Context, cfg config, identity *session.Identity, options session.Options) (*session.Session, func(), error) {
	node, err := hubclient.Load(cfg.hubFile)
	if err != nil {
		return nil, nil, err
	}
	client, err := hubclient.New(node)
	if err != nil {
		return nil, nil, err
	}
	peers := []string{cfg.peerDevice}
	if cfg.peerDevice == "" {
		listing, err := client.List()
		if err != nil {
			return nil, nil, err
		}
		peers = listing.Controllers
		if len(peers) == 0 {
			return nil, nil, errors.New("no controller is approved for this node; run remview-hub node allow on the hub")
		}
	}
	ice, err := iceFor(client, cfg.transport)
	if err != nil {
		return nil, nil, err
	}
	wss, err := client.SignalingURL()
	if err != nil {
		return nil, nil, err
	}
	sessionCtx := ctx // the session outlives pairing, so it must not use the cancelable pairing context
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan paired, len(peers))
	var wg sync.WaitGroup
	for _, peerID := range peers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, closer, err := pairOne(ctx, sessionCtx, client, wss, peerID, ice, identity, options, cfg)
			results <- paired{s, closer, err}
		}()
	}
	go func() { wg.Wait(); close(results) }()
	var firstErr error
	for r := range results {
		if r.err == nil {
			cancel() // other waiting peers stand down; any that already paired are closed below
			go func() {
				for extra := range results {
					if extra.session != nil {
						extra.session.Close()
						extra.closer()
					}
				}
			}()
			return r.session, r.closer, nil
		}
		if firstErr == nil || errors.Is(firstErr, errNoViewer) {
			firstErr = r.err
		}
	}
	return nil, nil, firstErr
}

func pairOne(ctx, sessionCtx context.Context, client *hubclient.Client, wss, peerID string, ice session.ICEOptions, identity *session.Identity, options session.Options, cfg config) (*session.Session, func(), error) {
	path, candidates, err := session.GatherICE(ctx, ice)
	if err != nil {
		return nil, nil, err
	}
	remote, err := signaling.Exchange(ctx, signaling.ClientOptions{
		URL: wss, Device: client.Node.ID, Peer: peerID, Token: client.Node.Token, Role: cfg.role,
		Fingerprint: identity.Fingerprint(), Candidates: candidates, Capabilities: options.Capabilities,
		HTTPClient: client.HTTP, RequireAllCapabilities: true,
	})
	if err != nil {
		path.Close()
		if cfg.role == session.Host && ctx.Err() == nil {
			return nil, nil, errNoViewer
		}
		return nil, nil, err
	}
	peer, err := path.Open(sessionCtx, remote.Candidates, identity, remote.Fingerprint, options)
	if err != nil {
		path.Close()
		return nil, nil, err
	}
	local, far := path.SelectedPath()
	fmt.Fprintf(os.Stderr, "paired with %s through the hub: ICE %s to %s UDP\n", peerID, local, far)
	return peer, func() { _ = path.Close() }, nil
}

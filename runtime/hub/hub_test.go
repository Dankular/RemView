package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Dankular/RemView/runtime/session"
	"github.com/Dankular/RemView/runtime/signaling"
)

func freeUDPPort(t *testing.T) int {
	t.Helper()
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

type client struct {
	t    *testing.T
	http *http.Client
	base string
	id   string
	tok  string
}

func (c *client) get(path string, out any) int {
	c.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, c.base+path, nil)
	req.Header.Set(signaling.DeviceHeader, c.id)
	req.Header.Set("Authorization", "Bearer "+c.tok)
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode == 200 {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			c.t.Fatal(err)
		}
	}
	return resp.StatusCode
}

func enroll(t *testing.T, srv *httptest.Server, code string) (string, string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"code": code})
	resp, err := srv.Client().Post(srv.URL+"/v1/enroll", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct{ ID, Token string }
	var raw map[string]string
	if resp.StatusCode != 200 {
		t.Fatalf("enroll status %d", resp.StatusCode)
	}
	json.NewDecoder(resp.Body).Decode(&raw)
	out.ID, out.Token = raw["id"], raw["token"]
	return out.ID, out.Token
}

func TestHubEndToEndThroughRelay(t *testing.T) {
	reg, err := OpenRegistry(filepath.Join(t.TempDir(), "hub.json"))
	if err != nil {
		t.Fatal(err)
	}
	port := freeUDPPort(t)
	relay, err := StartRelay(RelayConfig{Listen: "127.0.0.1:" + strconv.Itoa(port), PublicIP: net.IPv4(127, 0, 0, 1),
		MinPort: 41000, MaxPort: 41100, Secret: "test-secret", AllowPrivatePeers: true})
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	h := New(Config{Registry: reg, TURNSecret: "test-secret", TURNURLs: []string{"turn:127.0.0.1:" + strconv.Itoa(port)}})
	srv := httptest.NewTLSServer(h.Handler())
	defer srv.Close()

	hostCode, err := reg.NewCode("pc-host", "Host PC", true, []string{"pc-view"})
	if err != nil {
		t.Fatal(err)
	}
	viewCode, _ := reg.NewCode("pc-view", "Viewer", false, nil)
	otherCode, _ := reg.NewCode("pc-other", "Other", false, nil)
	hostID, hostTok := enroll(t, srv, hostCode)
	viewID, viewTok := enroll(t, srv, viewCode)
	otherID, otherTok := enroll(t, srv, otherCode)
	if body, _ := json.Marshal(map[string]string{"code": hostCode}); true {
		resp, _ := srv.Client().Post(srv.URL+"/v1/enroll", "application/json", bytes.NewReader(body))
		if resp.StatusCode == 200 {
			t.Fatal("a pairing code was accepted twice")
		}
		resp.Body.Close()
	}
	hostC := &client{t, srv.Client(), srv.URL, hostID, hostTok}
	viewC := &client{t, srv.Client(), srv.URL, viewID, viewTok}
	otherC := &client{t, srv.Client(), srv.URL, otherID, otherTok}

	var list struct{ Hosts []listed }
	viewC.get("/v1/nodes", &list)
	if len(list.Hosts) != 1 || list.Hosts[0].ID != "pc-host" || list.Hosts[0].Online {
		t.Fatalf("viewer list %+v", list)
	}
	list.Hosts = nil
	otherC.get("/v1/nodes", &list)
	if len(list.Hosts) != 0 {
		t.Fatalf("an unapproved node can see hosts: %+v", list)
	}
	bad := &client{t, srv.Client(), srv.URL, viewID, strings.Repeat("0", 64)}
	if bad.get("/v1/nodes", nil) != http.StatusUnauthorized {
		t.Fatal("wrong token accepted")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	iceFor := func(c *client) session.ICEOptions {
		var o session.ICEOptions
		if c.get("/v1/ice", &o) != 200 || len(o.Servers) == 0 {
			t.Fatal("no relay credentials")
		}
		o.RelayOnly, o.BindIP, o.IncludeLoopback = true, "127.0.0.1", true
		return o
	}
	hostPath, hostCands, err := session.GatherICE(ctx, iceFor(hostC))
	if err != nil {
		t.Fatal(err)
	}
	defer hostPath.Close()
	viewPath, viewCands, err := session.GatherICE(ctx, iceFor(viewC))
	if err != nil {
		t.Fatal(err)
	}
	defer viewPath.Close()
	hostID1, _ := session.NewIdentity()
	viewID1, _ := session.NewIdentity()
	wss := "wss" + strings.TrimPrefix(srv.URL, "https") + "/v1/signaling"
	caps := uint16(session.CapabilityVideo | session.CapabilityKeyboardMouse)

	// An unapproved node cannot even open the exchange.
	if _, err := signaling.Exchange(ctx, signaling.ClientOptions{URL: wss, Device: otherID, Peer: hostID, Token: otherTok,
		Role: session.Viewer, Fingerprint: viewID1.Fingerprint(), Candidates: viewCands, Capabilities: caps, HTTPClient: srv.Client()}); err == nil {
		t.Fatal("unapproved node paired")
	}

	type result struct {
		peer signaling.Peer
		err  error
	}
	hostRes := make(chan result, 1)
	go func() {
		p, err := signaling.Exchange(ctx, signaling.ClientOptions{URL: wss, Device: hostID, Peer: viewID, Token: hostTok,
			Role: session.Host, Fingerprint: hostID1.Fingerprint(), Candidates: hostCands, Capabilities: caps, HTTPClient: srv.Client()})
		hostRes <- result{p, err}
	}()
	time.Sleep(200 * time.Millisecond)
	viewPeer, err := signaling.Exchange(ctx, signaling.ClientOptions{URL: wss, Device: viewID, Peer: hostID, Token: viewTok,
		Role: session.Viewer, Fingerprint: viewID1.Fingerprint(), Candidates: viewCands, Capabilities: caps, HTTPClient: srv.Client(),
		RequiredPeerFingerprint: hostID1.Fingerprint()})
	if err != nil {
		t.Fatal(err)
	}
	hr := <-hostRes
	if hr.err != nil {
		t.Fatal(hr.err)
	}
	var onl struct{ Hosts []listed }
	viewC.get("/v1/nodes", &onl)
	if len(onl.Hosts) != 1 || !onl.Hosts[0].Online {
		t.Fatalf("host not shown online: %+v", onl)
	}

	opts := session.Options{Capabilities: caps}
	hostOpts, viewOpts := opts, opts
	hostOpts.Role, viewOpts.Role = session.Host, session.Viewer
	hostSess := make(chan *session.Session, 1)
	hostErr := make(chan error, 1)
	go func() {
		s, err := hostPath.Open(ctx, hr.peer.Candidates, hostID1, hr.peer.Fingerprint, hostOpts)
		hostSess <- s
		hostErr <- err
	}()
	viewer, err := viewPath.Open(ctx, viewPeer.Candidates, viewID1, viewPeer.Fingerprint, viewOpts)
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	if err := <-hostErr; err != nil {
		t.Fatal(err)
	}
	host := <-hostSess
	defer host.Close()
	if local, _ := viewPath.SelectedPath(); local != "relay" {
		t.Fatalf("expected a relayed path, got %q", local)
	}
	wait := func(s *session.Session, kind session.EventKind) session.Event {
		for {
			select {
			case e := <-s.Events():
				if e.Kind == kind {
					return e
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("timeout waiting for %d", kind)
			}
		}
	}
	wait(viewer, session.EventReady)
	wait(host, session.EventKMState)
	if err := viewer.SendKMEdge(session.KMEdge{Kind: session.KMKey, Code: 0x04, Down: true}); err != nil {
		t.Fatal(err)
	}
	if e := wait(host, session.EventKMEdge).KMEdge; e.Code != 0x04 || !e.Down {
		t.Fatalf("edge %+v", e)
	}
}

func TestRegistryApprovalAndRevoke(t *testing.T) {
	reg, _ := OpenRegistry(filepath.Join(t.TempDir(), "r.json"))
	tok, err := reg.AddNode("a", "A", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Authenticate("a", tok); !ok {
		t.Fatal("approved node rejected")
	}
	if _, err := reg.AddNode("b", "B", false, nil); err != nil {
		t.Fatal(err)
	}
	if err := reg.Allow("a", "b"); err != nil || !reg.Allowed("a", "b") {
		t.Fatal("allow failed")
	}
	if err := reg.Revoke("b"); err != nil || reg.Allowed("a", "b") {
		t.Fatal("revoke left a permission behind")
	}
	if _, ok := reg.Authenticate("a", "wrong"); ok {
		t.Fatal("bad token accepted")
	}
}

func TestAuditLog(t *testing.T) {
	reg, err := OpenRegistry(filepath.Join(t.TempDir(), "hub.json"))
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	srv := httptest.NewTLSServer(New(Config{Registry: reg, Audit: &log}).Handler())
	defer srv.Close()
	hostCode, _ := reg.NewCode("pc-host", "Host", true, []string{"pc-view"})
	otherCode, _ := reg.NewCode("pc-other", "Other", false, nil)
	enroll(t, srv, hostCode)
	otherID, otherTok := enroll(t, srv, otherCode)
	body, _ := json.Marshal(map[string]string{"code": "AAAAAAAA"})
	resp, _ := srv.Client().Post(srv.URL+"/v1/enroll", "application/json", bytes.NewReader(body))
	resp.Body.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/v1/signaling", nil)
	req.Header.Set("X-RemView-Device", otherID)
	req.Header.Set("Authorization", "Bearer "+otherTok)
	req.Header.Set("X-RemView-Peer", "pc-host")
	resp, err = srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d", resp.StatusCode)
	}
	for _, want := range []string{`"event":"enrolled"`, `"event":"enroll_failed"`, `"event":"signaling_denied"`, `"node":"pc-other"`} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("audit log lacks %s:\n%s", want, log.String())
		}
	}
}

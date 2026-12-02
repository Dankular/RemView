// Package hubclient is the node side of the RemView hub API: enrollment, machine list and relay credentials.
package hubclient

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Dankular/RemView/runtime/session"
	"github.com/Dankular/RemView/runtime/signaling"
)

// Node is a locally enrolled node: where its hub is, the hub certificate it trusts, and its credentials.
type Node struct {
	Hub      string `json:"hub"`      // https://host:port
	Pin      string `json:"pin"`      // hex SHA-256 of the hub's TLS certificate
	ID       string `json:"id"`       // node ID
	Token    string `json:"token"`    // bearer token
	Identity string `json:"identity"` // path of the session identity PEM
}

// DefaultPath is the per-user node file.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "RemView", "node.json"), nil
}

func Load(path string) (Node, error) {
	var n Node
	data, err := os.ReadFile(path)
	if err != nil {
		return n, err
	}
	if err := json.Unmarshal(data, &n); err != nil {
		return n, err
	}
	if n.Hub == "" || n.Pin == "" || n.ID == "" || n.Token == "" {
		return n, errors.New("node file is incomplete; run remview node enroll")
	}
	return n, nil
}

func (n Node) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, _ := json.MarshalIndent(n, "", "  ")
	return os.WriteFile(path, data, 0o600)
}

// HTTPClient trusts exactly the hub certificate with the pinned SHA-256.
func HTTPClient(pin string) (*http.Client, error) {
	want, err := hex.DecodeString(strings.ToLower(pin))
	if err != nil || len(want) != sha256.Size {
		return nil, errors.New("hub pin must be a hex SHA-256 certificate fingerprint")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // replaced by the pin check below
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("hub presented no certificate")
			}
			if sum := sha256.Sum256(raw[0]); !bytes.Equal(sum[:], want) {
				return errors.New("hub certificate does not match the pinned fingerprint")
			}
			return nil
		},
	}
	return &http.Client{Transport: transport, Timeout: 65 * time.Second}, nil
}

// Enroll redeems a pairing code and returns the new node ID and bearer token.
func Enroll(hub, pin, code string) (id, token string, err error) {
	c, err := HTTPClient(pin)
	if err != nil {
		return "", "", err
	}
	body, _ := json.Marshal(map[string]string{"code": code})
	resp, err := c.Post(strings.TrimRight(hub, "/")+"/v1/enroll", "application/json", bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return "", "", fmt.Errorf("enroll refused: %s %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	var out map[string]string
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&out); err != nil {
		return "", "", err
	}
	return out["id"], out["token"], nil
}

// Client is an authenticated hub connection.
type Client struct {
	Node Node
	HTTP *http.Client
}

func New(n Node) (*Client, error) {
	c, err := HTTPClient(n.Pin)
	if err != nil {
		return nil, err
	}
	return &Client{Node: n, HTTP: c}, nil
}

// Host is a machine the node may control.
type Host struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
}

type Listing struct {
	Hosts       []Host   `json:"hosts"`
	Controllers []string `json:"controllers"`
}

func (c *Client) get(path string, out any) error {
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(c.Node.Hub, "/")+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set(signaling.DeviceHeader, c.Node.ID)
	req.Header.Set("Authorization", "Bearer "+c.Node.Token)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("hub %s: %s", path, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

// List returns the machines this node may control and the nodes allowed to control it.
func (c *Client) List() (Listing, error) {
	var l Listing
	return l, c.get("/v1/nodes", &l)
}

// ICE returns relay servers with short-lived credentials.
func (c *Client) ICE() (session.ICEOptions, error) {
	var o session.ICEOptions
	return o, c.get("/v1/ice", &o)
}

// SignalingURL is the WSS URL of the hub's signaling endpoint.
func (c *Client) SignalingURL() (string, error) {
	u, err := url.Parse(c.Node.Hub)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", errors.New("hub URL must be https://host:port")
	}
	return "wss://" + u.Host + "/v1/signaling", nil
}

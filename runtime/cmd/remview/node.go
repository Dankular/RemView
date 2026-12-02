package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Dankular/RemView/runtime/hubclient"
)

const nodeUsage = `usage:
  remview node enroll --hub https://HOST:PORT --pin CERT_SHA256 --code CODE
  remview node list
  remview node host    [host options]            wait for approved controllers and serve them (add --km for input)
  remview node connect [--peer-device ID] [viewer options]   pick a machine and control it (add --km)
The node file is %APPDATA%\RemView\node.json, or the path in $REMVIEW_NODE.`

func nodePath() (string, error) {
	if p := os.Getenv("REMVIEW_NODE"); p != "" {
		return p, nil
	}
	return hubclient.DefaultPath()
}

func nodeCommand(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(nodeUsage)
	}
	path, err := nodePath()
	if err != nil {
		return err
	}
	switch args[0] {
	case "enroll":
		fs := flag.NewFlagSet("node enroll", flag.ContinueOnError)
		hub := fs.String("hub", "", "hub URL")
		pin := fs.String("pin", "", "hub certificate SHA-256 (from remview-hub fingerprint)")
		code := fs.String("code", "", "pairing code from remview-hub node code")
		identity := fs.String("identity", filepath.Join(filepath.Dir(path), "identity.pem"), "session identity file, created if missing")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *hub == "" || *pin == "" || *code == "" {
			return errors.New(nodeUsage)
		}
		if err := os.MkdirAll(filepath.Dir(*identity), 0o700); err != nil {
			return err
		}
		if _, err := os.Stat(*identity); errors.Is(err, os.ErrNotExist) {
			if err := createIdentity(*identity); err != nil {
				return err
			}
		}
		id, token, err := hubclient.Enroll(*hub, *pin, strings.ToUpper(strings.TrimSpace(*code)))
		if err != nil {
			return err
		}
		n := hubclient.Node{Hub: *hub, Pin: *pin, ID: id, Token: token, Identity: *identity}
		if err := n.Save(path); err != nil {
			return err
		}
		fmt.Printf("enrolled as %q; node file %s\n", id, path)
		return nil
	case "list":
		_, hosts, err := listHosts(path)
		if err != nil {
			return err
		}
		printHosts(hosts)
		return nil
	case "host":
		node, err := hubclient.Load(path)
		if err != nil {
			return err
		}
		full := append(slices.Clone(args[1:]), "--hub-config", path, "--identity", node.Identity)
		for ctx.Err() == nil {
			cfg, err := parseConfig("host", full)
			if err != nil {
				return err
			}
			err = connect(ctx, cfg)
			if ctx.Err() != nil {
				return nil
			}
			if err != nil && !errors.Is(err, errNoViewer) {
				fmt.Fprintln(os.Stderr, "session ended:", err)
				select {
				case <-time.After(3 * time.Second):
				case <-ctx.Done():
				}
			}
		}
		return nil
	case "connect":
		node, err := hubclient.Load(path)
		if err != nil {
			return err
		}
		full := append(slices.Clone(args[1:]), "--hub-config", path, "--identity", node.Identity)
		if !slices.ContainsFunc(args[1:], func(a string) bool { return strings.TrimLeft(a, "-") == "peer-device" || strings.HasPrefix(strings.TrimLeft(a, "-"), "peer-device=") }) {
			_, hosts, err := listHosts(path)
			if err != nil {
				return err
			}
			id, err := pick(hosts)
			if err != nil {
				return err
			}
			full = append(full, "--peer-device", id)
		}
		cfg, err := parseConfig("viewer", full)
		if err != nil {
			return err
		}
		return connect(ctx, cfg)
	}
	return errors.New(nodeUsage)
}

func listHosts(path string) (hubclient.Node, []hubclient.Host, error) {
	node, err := hubclient.Load(path)
	if err != nil {
		return node, nil, err
	}
	client, err := hubclient.New(node)
	if err != nil {
		return node, nil, err
	}
	l, err := client.List()
	return node, l.Hosts, err
}

func printHosts(hosts []hubclient.Host) {
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "#\tID\tNAME\tSTATE")
	for i, h := range hosts {
		state := "offline"
		if h.Online {
			state = "online"
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\n", i+1, h.ID, h.Name, state)
	}
	w.Flush()
}

func pick(hosts []hubclient.Host) (string, error) {
	if len(hosts) == 0 {
		return "", errors.New("no machines are approved for this node")
	}
	printHosts(hosts)
	fmt.Print("machine number: ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	n, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || n < 1 || n > len(hosts) {
		return "", errors.New("not a listed machine number")
	}
	if !hosts[n-1].Online {
		return "", fmt.Errorf("%s is offline", hosts[n-1].ID)
	}
	return hosts[n-1].ID, nil
}

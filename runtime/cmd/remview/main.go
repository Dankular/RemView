package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/Dankular/RemView/runtime/internal/media"
	"github.com/Dankular/RemView/runtime/session"
)

type config struct {
	role                                      session.Role
	listen, peer                              string
	identity, pin                             string
	signal, device, peerDevice                string
	tokenFile, caFile, iceFile                string
	width, height                             uint
	fps, bitrate                              uint
	padPath, padID, padDigest, normalizedPath string
	input, capture                            string
	monitor                                   string
	output, player, nativePlayer              string
	hwaccel                                   string
	limit                                     uint
	captureControl, noSharpen                 bool
	hubFile                                   string // node file for hub mode
	transport                                 string // auto, direct or relay
	km                                        bool   // keyboard and mouse control
	kmSelftest                                bool   // scripted viewer input for qualification
	consent                                   bool   // host: ask the person at this computer before accepting input
	kmHook                                    kmHook
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "remview:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: remview identity|node|host|viewer|inspect|pad-info [options]")
	}
	switch args[0] {
	case "identity":
		flags := flag.NewFlagSet("identity", flag.ContinueOnError)
		path := flags.String("out", "", "new private identity PEM file")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *path == "" || flags.NArg() != 0 {
			return errors.New("usage: remview identity --out <file>")
		}
		return createIdentity(*path)
	case "pad-info":
		flags := flag.NewFlagSet("pad-info", flag.ContinueOnError)
		path := flags.String("hidraw", "", "Linux wired controller device")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *path == "" || flags.NArg() != 0 {
			return errors.New("usage: remview pad-info --hidraw <device>")
		}
		return printPadInfo(*path)
	case "inspect":
		flags := flag.NewFlagSet("inspect", flag.ContinueOnError)
		path := flags.String("input", "", "length-prefixed HEVC access-unit file")
		width := flags.Uint("width", 1920, "encoded display width")
		height := flags.Uint("height", 1080, "encoded display height")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *path == "" || flags.NArg() != 0 || *width == 0 || *height == 0 || *width > 8192 || *height > 8192 {
			return errors.New("usage: remview inspect --input <file> [--width 1920 --height 1080]")
		}
		return inspect(*path, uint32(*width), uint32(*height))
	case "node":
		return nodeCommand(ctx, args[1:])
	case "host", "viewer":
		cfg, err := parseConfig(args[0], args[1:])
		if err != nil {
			return err
		}
		return connect(ctx, cfg)
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func parseConfig(command string, args []string) (config, error) {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	var cfg config
	fs.StringVar(&cfg.listen, "listen", "", "UDP endpoint to bind, as ip:port")
	fs.StringVar(&cfg.peer, "peer", "", "paired peer UDP endpoint, as ip:port")
	fs.StringVar(&cfg.identity, "identity", "", "private identity PEM from remview identity")
	fs.StringVar(&cfg.pin, "peer-fingerprint", "", "peer's SHA-256 certificate fingerprint")
	fs.StringVar(&cfg.signal, "signal", "", "WSS pairing service /v1/signaling URL")
	fs.StringVar(&cfg.device, "device", "", "local pairing device ID")
	fs.StringVar(&cfg.peerDevice, "peer-device", "", "authorized remote pairing device ID")
	fs.StringVar(&cfg.tokenFile, "signal-token-file", "", "private pairing bearer token file")
	fs.StringVar(&cfg.caFile, "signal-ca", "", "optional CA PEM for a private signaling service")
	fs.StringVar(&cfg.hubFile, "hub-config", "", "enrolled node file for hub mode (see remview node enroll)")
	fs.StringVar(&cfg.transport, "transport", "auto", "hub mode path policy: auto, direct or relay")
	fs.BoolVar(&cfg.consent, "consent", false, "host: ask the person at this computer before accepting keyboard and mouse input from a viewer")
	fs.BoolVar(&cfg.kmSelftest, "km-selftest", false, "viewer: send a scripted input sequence instead of capturing the keyboard and mouse")
	fs.BoolVar(&cfg.km, "km", false, "remote keyboard and mouse control (host injects through the remview-hid driver, viewer captures)")
	fs.StringVar(&cfg.iceFile, "ice-config", "", "optional ICE options JSON with STUN/TURN servers and credentials")
	fs.UintVar(&cfg.width, "width", 1920, "encoder width or viewer maximum")
	fs.UintVar(&cfg.height, "height", 1080, "encoder height or viewer maximum")
	fs.UintVar(&cfg.fps, "fps", 60, "encoder frame rate or viewer maximum")
	fs.UintVar(&cfg.bitrate, "bitrate-kbps", 12000, "send bitrate ceiling in kbit/s")
	if command == "host" {
		cfg.role = session.Host
		fs.StringVar(&cfg.input, "input", "", "length-prefixed HEVC fixture for transport qualification")
		fs.StringVar(&cfg.capture, "capture", "", "path to remview-capture executable")
		fs.StringVar(&cfg.monitor, "monitor", "", "capture monitor GDI name from --list-monitors")
		fs.UintVar(&cfg.limit, "frames", 0, "end capture after this many frames, or zero for continuous")
		fs.BoolVar(&cfg.captureControl, "capture-control", true, "enable bitrate and IDR commands for a compatible capture process")
		fs.StringVar(&cfg.padPath, "uhid", "", "Linux host UHID device to use")
		fs.StringVar(&cfg.padID, "pad-id", "", "authorized wired controller VID:PID in hexadecimal")
		fs.StringVar(&cfg.padDigest, "pad-descriptor-sha256", "", "authorized HID report descriptor fingerprint")
		fs.StringVar(&cfg.normalizedPath, "uinput", "", "Linux Xbox-compatible normalized host output device")
	} else {
		cfg.role = session.Viewer
		fs.StringVar(&cfg.output, "output", "", "new file to receive Annex B HEVC")
		fs.StringVar(&cfg.player, "player", "", "path to an FFplay-compatible diagnostic display")
		fs.StringVar(&cfg.nativePlayer, "native-player", "", "path to the native D3D11 remview-player executable (Intel oneVPL or NVIDIA NVDEC)")
		fs.BoolVar(&cfg.noSharpen, "no-sharpen", false, "disable adaptive display sharpening in the native viewer")
		fs.StringVar(&cfg.hwaccel, "hwaccel", "", "optional FFplay hardware decoder argument")
		fs.StringVar(&cfg.padPath, "hidraw", "", "Linux viewer wired controller hidraw device")
		fs.StringVar(&cfg.normalizedPath, "evdev", "", "Linux Xbox-compatible normalized viewer input device")
	}
	if err := fs.Parse(args); err != nil {
		return cfg, err
	}
	if fs.NArg() != 0 || cfg.identity == "" {
		return cfg, errors.New("supply an --identity file")
	}
	if cfg.transport != "auto" && cfg.transport != "direct" && cfg.transport != "relay" {
		return cfg, errors.New("--transport must be auto, direct or relay")
	}
	if cfg.hubFile != "" {
		if cfg.signal != "" || cfg.listen != "" || cfg.peer != "" || cfg.device != "" || cfg.tokenFile != "" || cfg.caFile != "" || cfg.iceFile != "" {
			return cfg, errors.New("--hub-config replaces the direct and signaling options")
		}
		if cfg.role == session.Viewer && cfg.peerDevice == "" {
			return cfg, errors.New("a viewer needs --peer-device, the machine to control")
		}
	} else if cfg.signal == "" {
		if cfg.listen == "" || cfg.peer == "" || cfg.pin == "" || cfg.device != "" ||
			cfg.peerDevice != "" || cfg.tokenFile != "" || cfg.caFile != "" || cfg.iceFile != "" {
			return cfg, errors.New("direct peer mode requires --listen, --peer, and --peer-fingerprint")
		}
	} else if cfg.listen != "" || cfg.peer != "" || cfg.device == "" || cfg.peerDevice == "" || cfg.tokenFile == "" {
		return cfg, errors.New("signaled mode requires --device, --peer-device, and --signal-token-file")
	}
	if cfg.width == 0 || cfg.width > 8192 || cfg.height == 0 || cfg.height > 8192 ||
		cfg.fps == 0 || cfg.fps > 240 || cfg.bitrate < 250 || cfg.bitrate > 500000 {
		return cfg, errors.New("invalid dimensions, frame rate, or bitrate")
	}
	if cfg.role == session.Host {
		if (cfg.input == "") == (cfg.capture == "") || (cfg.capture != "" && cfg.monitor == "") {
			return cfg, errors.New("supply --input <fixture> or --capture <executable> --monitor <display>")
		}
		if (cfg.padPath == "") != (cfg.padID == "") || (cfg.padPath == "") != (cfg.padDigest == "") {
			return cfg, errors.New("enable native input with --uhid, --pad-id, and --pad-descriptor-sha256")
		}
	} else {
		if cfg.noSharpen && cfg.nativePlayer == "" {
			return cfg, errors.New("--no-sharpen requires --native-player")
		}
		count := 0
		for _, path := range []string{cfg.output, cfg.player, cfg.nativePlayer} {
			if path != "" {
				count++
			}
		}
		if count != 1 || (cfg.hwaccel != "" && cfg.player == "") {
			return cfg, errors.New("choose one of --output, --native-player, or --player; --hwaccel requires --player")
		}
	}
	if cfg.padPath != "" && cfg.normalizedPath != "" {
		return cfg, errors.New("choose native HID forwarding or normalized Xbox input")
	}
	return cfg, nil
}

func createIdentity(path string) error {
	identity, err := session.NewIdentity()
	if err != nil {
		return err
	}
	pem, err := identity.MarshalPEM()
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(pem)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		_ = os.Remove(path)
		return err
	}
	fmt.Println(identity.Fingerprint())
	return nil
}

// renewIdentity replaces an expired session identity file with a fresh one.
func renewIdentity(path string) (*session.Identity, error) {
	identity, err := session.NewIdentity()
	if err != nil {
		return nil, err
	}
	pem, err := identity.MarshalPEM()
	if err != nil {
		return nil, err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, pem, 0600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	return identity, nil
}

func connect(ctx context.Context, cfg config) error {
	f, err := os.Open(cfg.identity)
	if err != nil {
		return err
	}
	pem, err := io.ReadAll(io.LimitReader(f, 32<<10))
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	identity, err := session.ParseIdentityPEM(pem)
	if err != nil {
		return err
	}
	if !identity.ValidFor(time.Hour) {
		// Session certificates last 24 h and the fingerprint is exchanged per session, so renew in place.
		if identity, err = renewIdentity(cfg.identity); err != nil {
			return err
		}
	}
	pad, err := configureGamepad(cfg)
	if err != nil {
		return err
	}
	caps := uint16(session.CapabilityVideo)
	if cfg.km {
		caps |= session.CapabilityKeyboardMouse
		hook, closeKM, err := newKMHook(cfg.role, cfg.kmSelftest, cfg.consent)
		if err != nil {
			return err
		}
		defer closeKM()
		cfg.kmHook = hook
	}
	if pad != nil {
		caps |= session.CapabilityNativeGamepad
	}
	norm, err := prepareNormalized(cfg)
	if err != nil {
		return err
	}
	if norm != nil {
		caps |= session.CapabilityGamepad
		defer norm.close()
	}
	peer, cleanup, err := openSession(ctx, cfg, identity, session.Options{
		Role: cfg.role, Capabilities: caps, MaxWidth: uint16(cfg.width),
		MaxHeight: uint16(cfg.height), MaxFPS: uint16(cfg.fps), MaxBitrate: int64(cfg.bitrate) * 1000,
	})
	if err != nil {
		return err
	}
	defer cleanup()
	defer peer.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	link, padErrors := startGamepad(ctx, peer, pad)
	if link != nil {
		defer link.Close()
	}
	if cfg.role == session.Host {
		err = runHost(ctx, peer, cfg, link, padErrors, norm)
	} else {
		err = runViewer(ctx, peer, cfg, link, padErrors, norm)
	}
	fmt.Fprintf(os.Stderr, "session statistics %+v\n", peer.Stats())
	return err
}

type gamepadRunner func(context.Context, io.ReadWriteCloser) error

func startGamepad(ctx context.Context, peer *session.Session, pad gamepadRunner) (*nativeLink, <-chan error) {
	if pad == nil {
		return nil, nil
	}
	link := newNativeLink(ctx, min(1024, session.MaxNativeGamepadPayload), peer.SendNativeGamepad)
	results := make(chan error, 1)
	return link, func() <-chan error {
		// Start after HELLO so the attachment cannot race authorization.
		go func() {
			select {
			case <-link.ready:
				results <- pad(ctx, link)
			case <-ctx.Done():
			}
		}()
		return results
	}()
}

func parseBusID(id string) (uint16, uint16, error) {
	vendor, product, ok := strings.Cut(id, ":")
	v, vErr := strconv.ParseUint(vendor, 16, 16)
	p, pErr := strconv.ParseUint(product, 16, 16)
	if !ok || len(vendor) != 4 || len(product) != 4 || vErr != nil || pErr != nil || v == 0 || p == 0 {
		return 0, 0, errors.New("pad identity must be a nonzero four-digit hexadecimal VID:PID")
	}
	return uint16(v), uint16(p), nil
}

type profileCheck struct {
	width, height uint32
	started       bool
}

func (p *profileCheck) inspect(data []byte) (media.UnitInfo, error) {
	info, err := media.InspectAccessUnit(data)
	if err != nil {
		return info, err
	}
	if !p.started && (!info.IDR || !info.Parameters) {
		return info, errors.New("first access unit must be an IDR with VPS, SPS, and PPS")
	}
	for _, sequence := range info.Sequence {
		if err := sequence.Require444SDR(p.width, p.height); err != nil {
			return info, err
		}
	}
	p.started = true
	return info, nil
}

func inspect(path string, width, height uint32) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	profile := profileCheck{width: width, height: height}
	count := 0
	for {
		data, err := media.ReadAccessUnit(f)
		if errors.Is(err, io.EOF) {
			if count == 0 {
				return errors.New("capture contained no access units")
			}
			fmt.Printf("%d HEVC access units passed %dx%d 8-bit 4:4:4 validation\n", count, width, height)
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := profile.inspect(data); err != nil {
			return err
		}
		count++
	}
}

const drainTimeout = 3 * time.Second

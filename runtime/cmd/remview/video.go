package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/Dankular/RemView/runtime/internal/media"
	"github.com/Dankular/RemView/runtime/session"
)

// detailHint adds an HEVC user_data_unregistered suffix SEI to an IDR. The
// strength byte is a percentage of the driver's positive enhancement range.
func detailHint(unit []byte, kbps int64, format session.Format) []byte {
	const uuid = "\x87\x53\xfb\x31\xd9\x43\x4c\x68\x9f\x85\x56\x17\x72\x93\xf7\xe1"
	const size = 26
	if len(unit) > media.MaxAccessUnit-size || format.FPSDen == 0 {
		return unit
	}
	// Our reference budget is 12 Mbps at 1080p60, scaled by pixel rate.
	reference := int64(format.Width) * int64(format.Height) * int64(format.FPSNum) * 12000 /
		(1920 * 1080 * 60 * int64(format.FPSDen))
	strength := byte(25 * max(0, reference-kbps) / max(1, reference))
	record := append(unit, 0, 0, 0, 1, 80, 1, 5, 17)
	record = append(record, uuid...)
	record = append(record, strength, 0x80)
	return record
}

type accessUnit struct {
	data []byte
	time time.Time
	err  error
}

type captureSource struct {
	reader  io.ReadCloser
	control io.WriteCloser
	wait    func() error
}

func openCapture(ctx context.Context, cfg config) (captureSource, error) {
	if cfg.input != "" {
		fmt.Fprintln(os.Stderr, "sending a fixture from disk, hardware capture is not in use")
		file, err := os.Open(cfg.input)
		return captureSource{reader: file, wait: func() error { return nil }}, err
	}
	args := []string{"--monitor", cfg.monitor, "--fps", strconv.FormatUint(uint64(cfg.fps), 10),
		"--bitrate-kbps", strconv.FormatUint(uint64(cfg.bitrate), 10)}
	if cfg.limit > 0 {
		args = append(args, "--frames", strconv.FormatUint(uint64(cfg.limit), 10))
	}
	command := exec.CommandContext(ctx, cfg.capture, args...)
	command.Stderr = os.Stderr
	reader, err := command.StdoutPipe()
	if err != nil {
		return captureSource{}, err
	}
	source := captureSource{reader: reader, wait: command.Wait}
	if cfg.captureControl {
		source.control, err = command.StdinPipe()
		if err != nil {
			reader.Close()
			return captureSource{}, err
		}
	}
	if err := command.Start(); err != nil {
		reader.Close()
		if source.control != nil {
			source.control.Close()
		}
		return captureSource{}, err
	}
	return source, nil
}

func readCapture(ctx context.Context, reader io.Reader, cadence time.Duration) <-chan accessUnit {
	result := make(chan accessUnit)
	go func() {
		defer close(result)
		reader := bufio.NewReaderSize(reader, 64<<10)
		earliest := time.Now()
		for {
			data, err := media.ReadAccessUnit(reader)
			if cadence > 0 && err == nil {
				t := time.NewTimer(time.Until(earliest))
				select {
				case <-ctx.Done():
					t.Stop()
					return
				case <-t.C:
				}
				earliest = time.Now().Add(cadence)
			}
			select {
			case <-ctx.Done():
				return
			case result <- accessUnit{data, time.Now(), err}:
			}
			if err != nil {
				return
			}
		}
	}()
	return result
}

func startAuthorizedGamepad(capabilities uint16, gamepad *nativeLink) error {
	if capabilities&session.CapabilityVideo == 0 {
		return errors.New("peer did not negotiate HEVC 4:4:4 video")
	}
	if gamepad != nil {
		if capabilities&session.CapabilityNativeGamepad == 0 {
			return errors.New("peer did not negotiate native controller forwarding")
		}
		close(gamepad.ready)
	}
	return nil
}

func runHost(ctx context.Context, peer *session.Session, cfg config, pad *nativeLink, padErrors <-chan error, norm *normalizedInput) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	format := session.Format{Generation: 1, Width: uint16(cfg.width), Height: uint16(cfg.height), FPSNum: uint32(cfg.fps), FPSDen: 1}
	profile := profileCheck{width: uint32(cfg.width), height: uint32(cfg.height)}
	var source captureSource
	var access <-chan accessUnit
	var number, queueFull, expired, waitingIDR uint32
	var started time.Time
	var captureWaited bool
	// A local reference gap must recover within a few frame intervals.
	// Throttle duplicate encoder commands while its next IDR is pending.
	idrRetry := max(50*time.Millisecond, 2*time.Second/time.Duration(cfg.fps))
	var lastIDRRequest time.Time
	requestIDR := func() error {
		if source.control == nil || time.Since(lastIDRRequest) < idrRetry {
			return nil
		}
		lastIDRRequest = time.Now()
		_, err := io.WriteString(source.control, "idr\n")
		if err != nil {
			return fmt.Errorf("request capture IDR: %w", err)
		}
		return nil
	}
	bitrateTimer := time.NewTicker(250 * time.Millisecond)
	defer bitrateTimer.Stop()
	lastBitrate := int64(cfg.bitrate)
	defer func() {
		cancel()
		if source.control != nil {
			source.control.Close()
		}
		if source.reader != nil {
			source.reader.Close()
			if !captureWaited {
				_ = source.wait()
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-norm.errors():
			if err != nil {
				return fmt.Errorf("normalized controller: %w", err)
			}
		case err := <-padErrors:
			if err != nil {
				return fmt.Errorf("gamepad: %w", err)
			}
			padErrors = nil
		case <-bitrateTimer.C:
			if source.control == nil {
				continue
			}
			next := peer.Stats().BitrateTarget / 1000
			if next == 0 {
				continue
			}
			difference := next - lastBitrate
			if difference < 0 {
				difference = -difference
			}
			if difference >= max(lastBitrate/20, 250) {
				if _, err := fmt.Fprintf(source.control, "bitrate %d\n", next); err != nil {
					return fmt.Errorf("update capture bitrate: %w", err)
				}
				lastBitrate = next
			}
		case ev, ok := <-peer.Events():
			if !ok {
				if err := peer.Err(); err != nil {
					return err
				}
				return errors.New("viewer closed during capture")
			}
			if err := norm.event(ctx, peer, ev); err != nil {
				return fmt.Errorf("normalized controller: %w", err)
			}
			if cfg.kmHook != nil {
				if err := cfg.kmHook(ctx, peer, ev); err != nil {
					return fmt.Errorf("keyboard and mouse: %w", err)
				}
			}
			if ev.Kind == session.EventNeutral && pad != nil {
				_ = pad.Close()
			}
			switch ev.Kind {
			case session.EventReady:
				if err := startAuthorizedGamepad(ev.Capabilities, pad); err != nil {
					return err
				}
				started = time.Now()
				if err := peer.SendFormat(format); err != nil {
					return err
				}
			case session.EventFormatAck:
				if ev.Generation != format.Generation || !ev.Accepted {
					return errors.New("viewer rejected the requested video format")
				}
				if access != nil {
					continue
				}
				var err error
				source, err = openCapture(ctx, cfg)
				if err != nil {
					return err
				}
				var cadence time.Duration
				if cfg.input != "" {
					cadence = time.Second / time.Duration(cfg.fps)
				}
				access = readCapture(ctx, source.reader, cadence)
			case session.EventRequestIDR:
				if ev.Generation == format.Generation {
					if err := requestIDR(); err != nil {
						return err
					}
				}
			case session.EventNativeGamepad:
				if pad != nil {
					pad.deliver(ev.Data)
				}
			}
		case unit, ok := <-access:
			if !ok {
				return errors.New("capture stopped without returning a result")
			}
			if errors.Is(unit.err, io.EOF) {
				if source.control != nil {
					source.control.Close()
				}
				err := source.wait()
				captureWaited = true
				if err != nil {
					return fmt.Errorf("capture process: %w", err)
				}
				if number == 0 {
					return errors.New("capture produced no access units")
				}
				fmt.Fprintf(os.Stderr, "capture frames=%d rejected-queue-full=%d rejected-expired=%d rejected-awaiting-idr=%d\n", number, queueFull, expired, waitingIDR)
				drainCtx, stop := context.WithTimeout(ctx, drainTimeout)
				err = peer.Drain(drainCtx)
				stop()
				if err == nil && peer.Stats().FramesSent == 0 {
					err = errors.New("all captured frames expired before delivery")
				}
				return err
			}
			if unit.err != nil {
				return fmt.Errorf("capture output: %w", unit.err)
			}
			info, err := profile.inspect(unit.data)
			if err != nil {
				return err
			}
			if info.IDR && source.control != nil {
				unit.data = detailHint(unit.data, lastBitrate, format)
			}
			number++
			err = peer.SendFrame(session.Frame{
				Generation: format.Generation, Number: number, Data: unit.data,
				CapturedAt: unit.time, CaptureUS: uint64(unit.time.Sub(started).Microseconds()),
				IDR: info.IDR, Parameters: info.Parameters,
			})
			switch {
			case err == nil:
			case errors.Is(err, session.ErrBackpressure):
				queueFull++
			case errors.Is(err, session.ErrExpired):
				expired++
			case errors.Is(err, session.ErrNeedIDR):
				waitingIDR++
			default:
				return err
			}
			if err != nil {
				if err := requestIDR(); err != nil {
					return err
				}
			}
		}
	}
}

type displaySink struct {
	io.WriteCloser
	wait func() error
}

func openDisplay(ctx context.Context, cfg config) (displaySink, error) {
	if cfg.output != "" {
		file, err := os.OpenFile(cfg.output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err != nil {
			return displaySink{}, err
		}
		return displaySink{file, func() error { return nil }}, nil
	}
	args := []string{"-hide_banner", "-loglevel", "warning", "-an", "-sn", "-sync", "ext", "-framedrop", "-autoexit"}
	if cfg.hwaccel != "" {
		args = append(args, "-hwaccel", cfg.hwaccel)
	}
	args = append(args, "-f", "hevc", "-i", "pipe:0")
	path := cfg.player
	if cfg.nativePlayer != "" {
		path, args = cfg.nativePlayer, nil
		if cfg.noSharpen {
			args = []string{"--no-sharpen"}
		}
	}
	command := exec.CommandContext(ctx, path, args...)
	command.Stdout, command.Stderr = os.Stderr, os.Stderr
	pipe, err := command.StdinPipe()
	if err != nil {
		return displaySink{}, err
	}
	if err := command.Start(); err != nil {
		pipe.Close()
		return displaySink{}, err
	}
	return displaySink{pipe, command.Wait}, nil
}

func runViewer(ctx context.Context, peer *session.Session, cfg config, pad *nativeLink, padErrors <-chan error, norm *normalizedInput) (result error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var profile profileCheck
	var format session.Format
	var receiveCount, displayDrops int
	var needsIDR bool
	video := make(chan []byte, 3)
	displayDone := make(chan error, 1)
	var sink displaySink
	displayFinished := false
	defer func() {
		close(video)
		if sink.WriteCloser != nil && !displayFinished {
			timer := time.NewTimer(drainTimeout)
			defer timer.Stop()
			select {
			case err := <-displayDone:
				result = errors.Join(result, err)
			case <-timer.C:
				cancel()
				_ = sink.Close()
				result = errors.Join(result, errors.New("display sink did not finish before its deadline"))
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-norm.errors():
			if err != nil {
				return fmt.Errorf("normalized controller: %w", err)
			}
		case err := <-padErrors:
			if err != nil {
				return fmt.Errorf("gamepad: %w", err)
			}
			padErrors = nil
		case err := <-displayDone:
			displayFinished = true
			if err == nil {
				err = errors.New("display sink exited before the stream closed")
			}
			return err
		case ev, ok := <-peer.Events():
			if !ok || ev.Kind == session.EventClosed {
				if err := peer.Err(); err != nil {
					return err
				}
				if receiveCount == 0 {
					return errors.New("session closed before a full video frame arrived")
				}
				fmt.Fprintf(os.Stderr, "received %d HEVC access units for output, display drops=%d\n", receiveCount, displayDrops)
				return nil
			}
			if err := norm.event(ctx, peer, ev); err != nil {
				return fmt.Errorf("normalized controller: %w", err)
			}
			if cfg.kmHook != nil {
				if err := cfg.kmHook(ctx, peer, ev); err != nil {
					return fmt.Errorf("keyboard and mouse: %w", err)
				}
			}
			if ev.Kind == session.EventNeutral && pad != nil {
				_ = pad.Close()
			}
			switch ev.Kind {
			case session.EventReady:
				if err := startAuthorizedGamepad(ev.Capabilities, pad); err != nil {
					return err
				}
			case session.EventFormat:
				format = ev.Format
				profile = profileCheck{width: uint32(format.Width), height: uint32(format.Height)}
				if sink.WriteCloser != nil {
					continue
				}
				var err error
				sink, err = openDisplay(ctx, cfg)
				if err != nil {
					return err
				}
				go func() {
					var err error
					for frame := range video {
						if cfg.nativePlayer != "" {
							err = media.WriteAccessUnit(sink, frame)
							if err != nil {
								break
							}
							continue
						}
						n, writeErr := sink.Write(frame)
						if writeErr != nil || n != len(frame) {
							err = writeErr
							if err == nil {
								err = io.ErrShortWrite
							}
							break
						}
					}
					displayDone <- errors.Join(err, sink.Close(), sink.wait())
				}()
			case session.EventFrame:
				if format.Generation != ev.Frame.Generation || sink.WriteCloser == nil {
					return errors.New("received video outside its negotiated format generation")
				}
				info, err := profile.inspect(ev.Frame.Data)
				if err != nil {
					return err
				}
				if needsIDR && !(info.IDR && info.Parameters) {
					displayDrops++
					if err := peer.RequestIDR(format.Generation); err != nil {
						return err
					}
					continue
				}
				select {
				case video <- ev.Frame.Data:
					needsIDR = false
					receiveCount++
				default:
					if cfg.nativePlayer == "" {
						return errors.New("video sink did not keep up with the bounded presentation queue")
					}
					displayDrops++
					needsIDR = true
					if err := peer.RequestIDR(format.Generation); err != nil {
						return err
					}
				}
			case session.EventNativeGamepad:
				if pad != nil {
					pad.deliver(ev.Data)
				}
			}
		}
	}
}

package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/Dankular/RemView/runtime/gamepad"
	"github.com/Dankular/RemView/runtime/session"
)

func configureGamepad(cfg config) (gamepadRunner, error) {
	if cfg.padPath == "" {
		return nil, nil
	}
	if cfg.role == session.Viewer {
		return func(ctx context.Context, conn io.ReadWriteCloser) error {
			device, err := gamepad.OpenPhysical(cfg.padPath)
			if err != nil {
				return err
			}
			return gamepad.RunViewer(ctx, gamepad.NewRecordConn(conn), device)
		}, nil
	}
	vendor, product, err := parseBusID(cfg.padID)
	if err != nil {
		return nil, err
	}
	digest, err := hex.DecodeString(cfg.padDigest)
	if err != nil || len(digest) != sha256.Size {
		return nil, errors.New("native gamepad descriptor pin must be a SHA-256 hex digest")
	}
	open := gamepad.OpenVirtual(cfg.padPath)
	return func(ctx context.Context, conn io.ReadWriteCloser) error {
		return gamepad.RunHost(ctx, gamepad.NewRecordConn(conn), func(info gamepad.DeviceInfo) (gamepad.VirtualDevice, error) {
			if info.Bus != 3 || info.Vendor != vendor || info.Product != product {
				return nil, fmt.Errorf("unauthorized controller bus or VID:PID %04x:%04x", info.Vendor, info.Product)
			}
			actual := sha256.Sum256(info.Descriptor)
			if subtle.ConstantTimeCompare(actual[:], digest) != 1 {
				return nil, errors.New("remote HID report descriptor is not authorized")
			}
			return open(info)
		})
	}, nil
}

func printPadInfo(path string) error {
	device, err := gamepad.OpenPhysical(path)
	if err != nil {
		return err
	}
	defer device.Close()
	info := device.Info()
	fmt.Printf("bus=%04x pad-id=%04x:%04x pad-descriptor-sha256=%x\n", info.Bus, info.Vendor, info.Product, sha256.Sum256(info.Descriptor))
	return nil
}

//go:build !linux

package main

import "errors"

func configureGamepad(cfg config) (gamepadRunner, error) {
	if cfg.padPath != "" {
		return nil, errors.New("this native gamepad adapter requires Linux UHID or hidraw")
	}
	return nil, nil
}

func printPadInfo(string) error {
	return errors.New("hidraw info requires Linux")
}

func prepareNormalized(cfg config) (*normalizedInput, error) {
	if cfg.normalizedPath != "" {
		return nil, errors.New("normalized evdev and uinput adapters require Linux")
	}
	return nil, nil
}

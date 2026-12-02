//go:build !windows

package main

import (
	"errors"

	"github.com/Dankular/RemView/runtime/session"
)

func newKMHook(session.Role, bool, bool) (kmHook, func(), error) {
	return nil, nil, errors.New("keyboard and mouse control is only available on Windows")
}

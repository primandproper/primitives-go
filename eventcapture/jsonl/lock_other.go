//go:build !(darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd || windows)

package jsonl

import (
	"errors"
	"io"
)

// acquireLock reports that this platform has no lock to take.
func acquireLock(string) (io.Closer, error) {
	return nil, errors.ErrUnsupported
}

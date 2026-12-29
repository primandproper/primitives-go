//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package jsonl

import (
	"errors"
	"io"
	"os"
	"syscall"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
)

// acquireLock takes an exclusive flock on the file at path, creating it if
// needed. Closing the result, or the process exiting, releases it. The error
// matches errors.ErrUnsupported where the filesystem has no locks.
func acquireLock(path string) (io.Closer, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}

	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}

	switch {
	case err == nil:
		return f, nil
	case errors.Is(err, syscall.EWOULDBLOCK):
		err = ErrPathInUse
	case errors.Is(err, syscall.ENOLCK):
		// What NFS answers when its lock service is not running.
		err = platformerrors.Join(errors.ErrUnsupported, err)
	}

	return nil, platformerrors.Join(err, f.Close())
}

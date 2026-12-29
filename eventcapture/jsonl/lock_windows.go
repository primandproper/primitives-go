package jsonl

import (
	"errors"
	"io"
	"os"
	"syscall"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
)

// errSharingViolation is ERROR_SHARING_VIOLATION, which syscall does not name.
const errSharingViolation syscall.Errno = 32

// acquireLock opens the file at path, creating it if needed, with no sharing,
// so every other open of it fails. Closing the result, or the process exiting,
// releases it.
func acquireLock(path string) (io.Closer, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}

	handle, err := syscall.CreateFile(
		name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil,
		syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0,
	)
	if errors.Is(err, errSharingViolation) {
		return nil, ErrPathInUse
	}
	if err != nil {
		return nil, platformerrors.Wrap(err, "opening lock file")
	}

	return os.NewFile(uintptr(handle), path), nil
}

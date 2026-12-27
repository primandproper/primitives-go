package objectstorage

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/uploads"

	"gocloud.dev/blob"
)

// attributesExtension is what fileblob appends to an object's path to name the
// sidecar file holding its attributes.
const attributesExtension = ".attrs"

// stagedSuffix matches what fileblob appends to an object's path to name the
// temporary file it writes before renaming it into place: the time in
// nanoseconds, in hex, which is sixteen digits until the year 2262.
var stagedSuffix = regexp.MustCompile(`\.[0-9a-f]{16}\.tmp$`)

// isStagedFile reports whether path names an upload that has not been committed.
func isStagedFile(path string) bool {
	return stagedSuffix.MatchString(path)
}

// filesystemCommitter finishes writes to the filesystem backend, doing the parts
// fileblob has no option for: file modes, and a create-only write that leaves the
// existing object alone.
type filesystemCommitter struct {
	// mu is held while a write is put in place. fileblob checks that a create-only
	// path is free and then renames over it, so without this two writers could
	// both find it free.
	mu       sync.Mutex
	fileMode os.FileMode
}

// stagedWrite is one write in progress.
type stagedWrite struct {
	committer *filesystemCommitter
	// objectPath is where fileblob will put the object. It is empty until
	// fileblob opens the temporary file, which for a small object is not until the
	// writer is closed.
	objectPath string
}

// beforeWrite is a blob.WriterOptions.BeforeWrite. It sets the temporary file's
// mode before any content is written to it, and the rename carries that mode to
// the object.
func (s *stagedWrite) beforeWrite(as func(any) bool) error {
	var f *os.File
	if !as(&f) {
		return platformerrors.New("filesystem bucket did not expose its temporary file")
	}

	if err := f.Chmod(s.committer.fileMode); err != nil {
		// fileblob abandons the file when this hook fails, without removing it.
		return errors.Join(platformerrors.Wrap(err, "setting object file mode"), f.Close(), os.Remove(f.Name()))
	}

	s.objectPath = stagedSuffix.ReplaceAllString(f.Name(), "")

	return nil
}

// commit closes w, putting the object in place, and sets the sidecar's mode.
// abort cancels the context w was opened with.
func (s *stagedWrite) commit(ctx context.Context, bucket *blob.Bucket, path string, w *blob.Writer, abort context.CancelFunc, createOnly bool) error {
	s.committer.mu.Lock()
	defer s.committer.mu.Unlock()

	if createOnly {
		// fileblob makes this check too, but only after it has overwritten the
		// existing object's sidecar.
		exists, err := bucket.Exists(ctx, path)
		if err == nil && exists {
			err = uploads.ErrAlreadyExists
		}

		if err != nil {
			// Closing an aborted writer removes the temporary file. The cancellation it
			// reports is the one made here.
			abort()
			if closeErr := w.Close(); !errors.Is(closeErr, context.Canceled) {
				err = errors.Join(err, closeErr)
			}

			return err
		}
	}

	if err := w.Close(); err != nil {
		return err
	}

	// fileblob creates the sidecar itself and offers no hook for it. A concurrent
	// Delete may already have removed it.
	if err := os.Chmod(filepath.Clean(s.objectPath+attributesExtension), s.committer.fileMode); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return platformerrors.Wrap(err, "setting attributes file mode")
	}

	return nil
}

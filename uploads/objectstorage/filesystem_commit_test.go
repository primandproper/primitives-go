package objectstorage

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/primandproper/primitives-go/v3/identifiers"
	"github.com/primandproper/primitives-go/v3/uploads"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
	"gocloud.dev/blob"
	"gocloud.dev/blob/memblob"
)

func newFilesystemUploader(t *testing.T, cfg *FilesystemConfig) *Uploader {
	t.Helper()

	u, err := NewUploadManager(t.Context(), &Config{
		BucketName:       "files",
		Provider:         FilesystemProvider,
		FilesystemConfig: cfg,
	})
	must.NoError(t, err)
	t.Cleanup(func() { must.NoError(t, u.Close()) })

	return u
}

func modeOf(t *testing.T, path string) fs.FileMode {
	t.Helper()

	info, err := os.Stat(path)
	must.NoError(t, err)

	return info.Mode().Perm()
}

func fileNames(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	must.NoError(t, err)

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}

	return names
}

func TestUploader_Filesystem_Save(T *testing.T) {
	T.Parallel()

	T.Run("a save in progress is private, beside its destination, and unlisted", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		root := t.TempDir()
		u := newFilesystemUploader(t, &FilesystemConfig{RootDirectory: root})
		// Unique, so nothing else can have put it in the shared directory.
		name := identifiers.New() + ".bin"

		body, feed := io.Pipe()
		saved := make(chan error, 1)
		go func() { saved <- u.Save(ctx, name, body) }()

		// A pipe write returns once it has been read, and the second read follows
		// the first chunk being written out. That chunk is long enough for its
		// content type to be sniffed, which is what opens the file.
		content := strings.Repeat("x", 4096)
		_, err := io.WriteString(feed, content)
		must.NoError(t, err)
		_, err = io.WriteString(feed, content)
		must.NoError(t, err)

		shared, err := filepath.Glob(filepath.Join(os.TempDir(), name+"*"))
		must.NoError(t, err)
		test.SliceEmpty(t, shared)

		staged := fileNames(t, root)
		must.SliceLen(t, 1, staged)
		test.True(t, isStagedFile(staged[0]), test.Sprintf("unexpected name %q", staged[0]))
		test.EqOp(t, 0o600, modeOf(t, filepath.Join(root, staged[0])))

		objects, err := uploads.ListAll(ctx, u, "")
		must.NoError(t, err)
		test.SliceEmpty(t, objects)

		must.NoError(t, feed.Close())
		must.NoError(t, <-saved)

		test.SliceContainsAll(t, fileNames(t, root), []string{name, name + attributesExtension})

		objects, err = uploads.ListAll(ctx, u, "")
		must.NoError(t, err)
		must.SliceLen(t, 1, objects)
		test.EqOp(t, name, objects[0].Path)
	})

	for name, tc := range map[string]struct {
		configured FileMode
		want       fs.FileMode
	}{
		"files default to owner-only": {want: 0o600},
		// 0666 is wider than any usual umask allows, so this also shows the umask
		// does not apply.
		"files take the configured mode": {configured: 0o666, want: 0o666},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			u := newFilesystemUploader(t, &FilesystemConfig{RootDirectory: root, FileMode: tc.configured})

			// A key fileblob escapes, so the sidecar is found from the path it chose.
			must.NoError(t, uploads.SaveFile(t.Context(), u, "dir/a//b.txt", []byte("hello")))

			var files int
			must.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return err
				}
				files++
				test.EqOp(t, tc.want, modeOf(t, path), test.Sprint(path))

				return nil
			}))
			test.EqOp(t, 2, files)
		})
	}

	T.Run("a failed save leaves no file behind", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		u := newFilesystemUploader(t, &FilesystemConfig{RootDirectory: root})

		must.Error(t, u.Save(t.Context(), "a.txt", io.MultiReader(strings.NewReader(strings.Repeat("x", 4096)), failingReader{})))
		test.SliceEmpty(t, fileNames(t, root))
	})

	T.Run("one of many concurrent create-only saves wins", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		root := t.TempDir()
		u := newFilesystemUploader(t, &FilesystemConfig{RootDirectory: root})

		var (
			wg     sync.WaitGroup
			wins   atomic.Int64
			winner atomic.Value
		)
		for range 16 {
			wg.Go(func() {
				id := identifiers.New()

				err := uploads.SaveFile(ctx, u, "a.txt", []byte(id), uploads.WithCreateOnly(), uploads.WithContentDisposition(id))
				if err == nil {
					wins.Add(1)
					winner.Store(id)
					return
				}
				test.ErrorIs(t, err, uploads.ErrAlreadyExists)
			})
		}
		wg.Wait()

		must.EqOp(t, 1, wins.Load())

		content, err := uploads.ReadFile(ctx, u, "a.txt")
		must.NoError(t, err)
		test.EqOp(t, winner.Load().(string), string(content))

		attrs, err := u.Attributes(ctx, "a.txt")
		must.NoError(t, err)
		test.EqOp(t, winner.Load().(string), attrs.ContentDisposition)

		test.SliceLen(t, 2, fileNames(t, root))
	})
}

func TestStagedWrite_beforeWrite(T *testing.T) {
	T.Parallel()

	T.Run("refuses a driver that exposes no file", func(t *testing.T) {
		t.Parallel()

		staged := &stagedWrite{committer: &filesystemCommitter{fileMode: 0o600}}
		b := memblob.OpenBucket(&memblob.Options{})

		test.Error(t, b.WriteAll(t.Context(), "a.txt", []byte("x"), &blob.WriterOptions{BeforeWrite: staged.beforeWrite}))
	})

	T.Run("removes the file when its mode cannot be set", func(t *testing.T) {
		t.Parallel()

		f, err := os.Create(filepath.Join(t.TempDir(), "a.txt"))
		must.NoError(t, err)
		must.NoError(t, f.Close())

		staged := &stagedWrite{committer: &filesystemCommitter{fileMode: 0o600}}
		test.Error(t, staged.beforeWrite(func(target any) bool {
			*(target.(**os.File)) = f

			return true
		}))

		_, err = os.Stat(f.Name())
		test.ErrorIs(t, err, fs.ErrNotExist)
	})
}

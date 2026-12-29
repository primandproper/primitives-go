package jsonl

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	clockmock "github.com/primandproper/primitives-go/v3/clock/mock"
	"github.com/primandproper/primitives-go/v3/config"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

type record struct {
	Name string `json:"name"`
	Seq  int    `json:"seq"`
}

// newTestSink builds a Sink over path. The rotation tests run inside a
// synctest bubble, where the production clock reads bubble time, so a
// time.Sleep between writes stamps each rotated file distinctly.
func newTestSink(t *testing.T, path string, maxBytes int64, maxFiles int) *Sink {
	t.Helper()

	s, err := NewSink(&Config{Path: path, MaxBytes: maxBytes, MaxFiles: maxFiles})
	must.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })

	return s
}

// testCapturePath is the temp capture file a test's sinks write to.
func testCapturePath(t *testing.T) string {
	t.Helper()

	return filepath.Join(t.TempDir(), "capture.jsonl")
}

func readLines(t *testing.T, path string) []record {
	t.Helper()

	f, err := os.Open(path)
	must.NoError(t, err)
	defer func() { _ = f.Close() }()

	var out []record
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var r record
		must.NoError(t, json.Unmarshal(scanner.Bytes(), &r))
		out = append(out, r)
	}
	must.NoError(t, scanner.Err())

	return out
}

func rotatedSiblings(t *testing.T, path string) []string {
	t.Helper()

	entries, err := os.ReadDir(filepath.Dir(path))
	must.NoError(t, err)

	var rotated []string
	for _, entry := range entries {
		if isRotationOf(filepath.Base(path), entry.Name()) {
			rotated = append(rotated, filepath.Join(filepath.Dir(path), entry.Name()))
		}
	}

	return rotated
}

// flakyFile stands in for the live file: its next Write puts only the first
// accept bytes on disk and fails with err. Later ones go through.
type flakyFile struct {
	io.WriteCloser
	err    error
	accept int
}

func (f *flakyFile) Write(p []byte) (int, error) {
	if f.err == nil {
		return f.WriteCloser.Write(p)
	}

	err := f.err
	f.err = nil
	n, writeErr := f.WriteCloser.Write(p[:f.accept])

	return n, errors.Join(err, writeErr)
}

// skipIfRoot skips a case that makes a file operation fail by revoking
// directory permissions, which root ignores.
func skipIfRoot(t *testing.T) {
	t.Helper()

	if os.Geteuid() == 0 {
		t.Skip("root bypasses the directory permissions this case relies on")
	}
}

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("path is required", func(t *testing.T) {
		t.Parallel()

		test.Error(t, (&Config{}).ValidateWithContext(t.Context()))
	})

	T.Run("a path is enough", func(t *testing.T) {
		t.Parallel()

		test.NoError(t, (&Config{Path: "/var/log/capture.jsonl"}).ValidateWithContext(t.Context()))
	})
}

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("fills unset knobs", func(t *testing.T) {
		t.Parallel()

		cfg := Config{Path: "capture.jsonl"}.WithDefaults()
		test.EqOp(t, DefaultMaxBytes, cfg.MaxBytes)
		test.EqOp(t, DefaultMaxFiles, cfg.MaxFiles)
	})

	T.Run("leaves set knobs alone", func(t *testing.T) {
		t.Parallel()

		cfg := Config{Path: "capture.jsonl", MaxBytes: 17, MaxFiles: 3}.WithDefaults()
		test.EqOp(t, int64(17), cfg.MaxBytes)
		test.EqOp(t, 3, cfg.MaxFiles)
	})

	T.Run("leaves the receiver alone", func(t *testing.T) {
		t.Parallel()

		cfg := Config{Path: "capture.jsonl"}
		_ = cfg.WithDefaults()

		test.Eq(t, Config{Path: "capture.jsonl"}, cfg)
	})

	T.Run("a negative knob fails validation", func(t *testing.T) {
		t.Parallel()

		test.Error(t, (&Config{Path: "capture.jsonl", MaxFiles: -1}).ValidateWithContext(t.Context()))
	})
}

func TestNewSink(T *testing.T) {
	T.Parallel()

	T.Run("rejects nil config and empty path", func(t *testing.T) {
		t.Parallel()

		_, err := NewSink(nil)
		test.Error(t, err)

		_, err = NewSink(&Config{})
		test.Error(t, err)
	})

	T.Run("creates parent directories", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join(t.TempDir(), "nested", "deeper", "capture.jsonl")
		s, err := NewSink(&Config{Path: path})
		must.NoError(t, err)
		must.NoError(t, s.Close())
	})

	T.Run("nil options are skipped", func(t *testing.T) {
		t.Parallel()

		s, err := NewSink(&Config{Path: testCapturePath(t)}, nil, WithLogger(loggingnoop.NewLogger()), WithClock(nil))
		must.NoError(t, err)
		must.NoError(t, s.Close())
	})

	T.Run("a parent path that is a file fails", func(t *testing.T) {
		t.Parallel()

		notADir := filepath.Join(t.TempDir(), "not-a-dir")
		must.NoError(t, os.WriteFile(notADir, []byte("x"), 0o600))

		_, err := NewSink(&Config{Path: filepath.Join(notADir, "capture.jsonl")})
		test.Error(t, err)
	})

	T.Run("a path that is a directory fails to open", func(t *testing.T) {
		t.Parallel()

		// The parent exists, so MkdirAll is a no-op and the failure comes from
		// opening the directory itself for appending.
		_, err := NewSink(&Config{Path: t.TempDir()})
		test.Error(t, err)
	})
}

func TestSink_WriteAndFlush(T *testing.T) {
	T.Parallel()

	T.Run("records land one JSON line each", func(t *testing.T) {
		t.Parallel()

		path := testCapturePath(t)
		s := newTestSink(t, path, DefaultMaxBytes, DefaultMaxFiles)

		must.NoError(t, s.Write(&record{Name: "a", Seq: 1}))
		must.NoError(t, s.Write(&record{Name: "b", Seq: 2}))
		must.NoError(t, s.Flush())

		lines := readLines(t, path)
		must.SliceLen(t, 2, lines)
		test.EqOp(t, "a", lines[0].Name)
		test.EqOp(t, 2, lines[1].Seq)
	})

	T.Run("writing to a closed sink errors", func(t *testing.T) {
		t.Parallel()

		s := newTestSink(t, testCapturePath(t), DefaultMaxBytes, DefaultMaxFiles)

		must.NoError(t, s.Close())
		// A second Close is a no-op.
		must.NoError(t, s.Close())

		test.Error(t, s.Write(&record{Name: "late"}))
		// Flushing a closed sink is a no-op rather than an error: Close already
		// flushed, so there is nothing left owed to the file.
		test.NoError(t, s.Flush())
	})

	T.Run("an unmarshalable record errors without touching the file", func(t *testing.T) {
		t.Parallel()

		path := testCapturePath(t)
		s := newTestSink(t, path, DefaultMaxBytes, DefaultMaxFiles)

		test.Error(t, s.Write(make(chan int)))
		must.NoError(t, s.Flush())
		test.SliceLen(t, 0, readLines(t, path))
	})

	T.Run("a dead handle is reopened by the next write", func(t *testing.T) {
		t.Parallel()

		path := testCapturePath(t)
		s := newTestSink(t, path, DefaultMaxBytes, DefaultMaxFiles)

		must.NoError(t, s.Write(&record{Name: "buffered", Seq: 1}))
		must.NoError(t, s.f.Close())
		test.Error(t, s.Flush())

		must.NoError(t, s.Write(&record{Name: "after", Seq: 2}))
		must.NoError(t, s.Flush())

		// The line whose flush failed was kept, not dropped.
		test.Eq(t, []record{{Name: "buffered", Seq: 1}, {Name: "after", Seq: 2}}, readLines(t, path))
	})

	T.Run("a write cut short mid-line is completed, not torn or repeated", func(t *testing.T) {
		t.Parallel()

		path := testCapturePath(t)
		s := newTestSink(t, path, DefaultMaxBytes, DefaultMaxFiles)

		want := []record{{Name: "first", Seq: 1}, {Name: "second", Seq: 2}, {Name: "third", Seq: 3}}
		must.NoError(t, s.Write(&want[0]))
		must.NoError(t, s.Write(&want[1]))

		// Lands the first line and part of the second.
		s.f = &flakyFile{WriteCloser: s.f, err: syscall.ENOSPC, accept: 30}
		test.ErrorIs(t, s.Flush(), syscall.ENOSPC)

		must.NoError(t, s.Write(&want[2]))
		must.NoError(t, s.Flush())
		test.Eq(t, want, readLines(t, path))

		info, err := os.Stat(path)
		must.NoError(t, err)
		test.EqOp(t, info.Size(), s.written)
	})

	T.Run("a line cut short is written whole when the file was replaced", func(t *testing.T) {
		t.Parallel()

		path := testCapturePath(t)
		s := newTestSink(t, path, DefaultMaxBytes, DefaultMaxFiles)

		must.NoError(t, s.Write(&record{Name: "first", Seq: 1}))
		s.f = &flakyFile{WriteCloser: s.f, err: syscall.EIO, accept: 5}
		test.Error(t, s.Flush())
		must.NoError(t, os.Rename(path, path+".moved"))

		must.NoError(t, s.Flush())
		test.Eq(t, []record{{Name: "first", Seq: 1}}, readLines(t, path))
	})

	T.Run("the old handle is used when reopening fails", func(t *testing.T) {
		t.Parallel()

		path := testCapturePath(t)
		s := newTestSink(t, path, DefaultMaxBytes, DefaultMaxFiles)

		must.NoError(t, s.Write(&record{Name: "first", Seq: 1}))
		s.f = &flakyFile{WriteCloser: s.f, err: syscall.ENOSPC}
		test.Error(t, s.Flush())

		// A directory in the file's place cannot be opened for writing.
		moved := path + ".moved"
		must.NoError(t, os.Rename(path, moved))
		must.NoError(t, os.Mkdir(path, 0o700))

		must.NoError(t, s.Flush())
		test.Eq(t, []record{{Name: "first", Seq: 1}}, readLines(t, moved))
	})

	T.Run("a full buffer that cannot be written refuses the record", func(t *testing.T) {
		t.Parallel()

		path := testCapturePath(t)
		s := newTestSink(t, path, DefaultMaxBytes, DefaultMaxFiles)
		big := strings.Repeat("a", bufferSize)

		must.NoError(t, s.Write(&record{Name: big, Seq: 1}))
		must.NoError(t, s.f.Close())
		test.Error(t, s.Write(&record{Name: big, Seq: 2}))

		must.NoError(t, s.Write(&record{Name: big, Seq: 3}))
		must.NoError(t, s.Flush())

		// An error means not accepted, so the refused record never appears.
		test.Eq(t, []record{{Name: big, Seq: 1}, {Name: big, Seq: 3}}, readLines(t, path))
	})

	T.Run("Close surfaces a flush failure", func(t *testing.T) {
		t.Parallel()

		s := newTestSink(t, testCapturePath(t), DefaultMaxBytes, DefaultMaxFiles)

		// Buffered, so the descriptor has not been touched yet.
		must.NoError(t, s.Write(&record{Name: "buffered"}))
		// Pull the descriptor out from under the buffer: the flush Close owes
		// the file now has nowhere to go.
		must.NoError(t, s.f.Close())

		test.Error(t, s.Close())
	})
}

func TestSink_Rotation(T *testing.T) {
	T.Parallel()

	T.Run("rotates by size and prunes to MaxFiles", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			path := testCapturePath(t)
			// Tiny threshold: every second write rotates.
			s := newTestSink(t, path, 40, 2)

			for seq := range 8 {
				must.NoError(t, s.Write(&record{Name: "rotate-me", Seq: seq}))
				// Distinct stamps for distinct rotations.
				time.Sleep(time.Second)
			}
			must.NoError(t, s.Flush())

			rotated := rotatedSiblings(t, path)
			test.SliceLen(t, 2, rotated)

			// The live file still has the newest record.
			lines := readLines(t, path)
			must.SliceLen(t, 1, lines)
			test.EqOp(t, 7, lines[0].Seq)
		})
	})

	T.Run("an oversized record is written whole to a fresh file", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			path := testCapturePath(t)
			s := newTestSink(t, path, 40, 4)

			must.NoError(t, s.Write(&record{Name: "small", Seq: 1}))
			time.Sleep(time.Second)

			big := record{Name: string(make([]byte, 200)), Seq: 2}
			must.NoError(t, s.Write(&big))
			must.NoError(t, s.Flush())

			// The small record rotated aside; the oversized one lives alone.
			test.SliceLen(t, 1, rotatedSiblings(t, path))
			lines := readLines(t, path)
			must.SliceLen(t, 1, lines)
			test.EqOp(t, 2, lines[0].Seq)
		})
	})

	T.Run("byte count resumes across a reopen", func(t *testing.T) {
		t.Parallel()

		path := testCapturePath(t)

		first, err := NewSink(&Config{Path: path, MaxBytes: 60, MaxFiles: 4})
		must.NoError(t, err)
		must.NoError(t, first.Write(&record{Name: "before-restart", Seq: 1}))
		must.NoError(t, first.Close())

		// A new sink over the same path inherits the existing bytes, so this
		// write pushes past MaxBytes and rotates rather than growing unbounded.
		second, err := NewSink(&Config{Path: path, MaxBytes: 60, MaxFiles: 4})
		must.NoError(t, err)
		t.Cleanup(func() { _ = second.Close() })

		must.NoError(t, second.Write(&record{Name: "after-restart", Seq: 2}))
		must.NoError(t, second.Flush())

		test.SliceLen(t, 1, rotatedSiblings(t, path))
		lines := readLines(t, path)
		must.SliceLen(t, 1, lines)
		test.EqOp(t, 2, lines[0].Seq)
	})

	T.Run("WithClock stamps the rotated name", func(t *testing.T) {
		t.Parallel()

		stamped := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
		c := &clockmock.ClockMock{NowFunc: func() time.Time { return stamped }}

		path := testCapturePath(t)
		s, err := NewSink(&Config{Path: path, MaxBytes: 40, MaxFiles: 4}, WithClock(c))
		must.NoError(t, err)
		t.Cleanup(func() { _ = s.Close() })

		must.NoError(t, s.Write(&record{Name: "first", Seq: 1}))
		must.NoError(t, s.Write(&record{Name: "second", Seq: 2}))

		rotated := rotatedSiblings(t, path)
		must.SliceLen(t, 1, rotated)
		test.EqOp(t, path+"."+stamped.Format(rotatedLayout), rotated[0])
		test.SliceLen(t, 1, c.NowCalls())
	})
}

func TestSink_RotationFailures(T *testing.T) {
	T.Parallel()

	T.Run("a rename failure keeps the live file, and a later rotation succeeds", func(t *testing.T) {
		t.Parallel()
		skipIfRoot(t)

		path := testCapturePath(t)
		dir := filepath.Dir(path)
		s := newTestSink(t, path, 40, 4)

		must.NoError(t, s.Write(&record{Name: "first", Seq: 1}))

		// Rotation renames within the parent directory, so revoking write
		// permission on it is enough to fail the rename.
		must.NoError(t, os.Chmod(dir, 0o500))
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

		must.NoError(t, s.Write(&record{Name: "second", Seq: 2}))
		must.NoError(t, s.Write(&record{Name: "third", Seq: 3}))
		// Flush is where the failure is reported.
		test.ErrorIs(t, s.Flush(), os.ErrPermission)
		test.SliceLen(t, 3, readLines(t, path))

		must.NoError(t, os.Chmod(dir, 0o700))
		must.NoError(t, s.Write(&record{Name: "fourth", Seq: 4}))
		must.NoError(t, s.Flush())

		rotated := rotatedSiblings(t, path)
		must.SliceLen(t, 1, rotated)
		test.SliceLen(t, 3, readLines(t, rotated[0]))
		test.Eq(t, []record{{Name: "fourth", Seq: 4}}, readLines(t, path))
	})

	T.Run("Flush retries a failed rotation without another write", func(t *testing.T) {
		t.Parallel()

		path := testCapturePath(t)
		s := newTestSink(t, path, 40, 4)

		must.NoError(t, s.Write(&record{Name: "first", Seq: 1}))
		must.NoError(t, s.Flush())
		s.rotateErr = syscall.EIO

		must.NoError(t, s.Flush())
		test.SliceLen(t, 1, rotatedSiblings(t, path))
		test.SliceLen(t, 0, readLines(t, path))
	})

	T.Run("a rotation that renamed but could not reopen is finished later", func(t *testing.T) {
		t.Parallel()

		path := testCapturePath(t)
		s := newTestSink(t, path, 40, 4)

		must.NoError(t, s.Write(&record{Name: "first", Seq: 1}))
		must.NoError(t, s.Flush())

		// The state such a rotation leaves: the live file already moved, and
		// the sink still holding its handle.
		moved := path + "." + time.Now().UTC().Format(rotatedLayout)
		must.NoError(t, os.Rename(path, moved))

		must.NoError(t, s.Write(&record{Name: "second", Seq: 2}))
		must.NoError(t, s.Flush())

		test.Eq(t, []string{moved}, rotatedSiblings(t, path))
		test.Eq(t, []record{{Name: "first", Seq: 1}}, readLines(t, moved))
		test.Eq(t, []record{{Name: "second", Seq: 2}}, readLines(t, path))
	})

	T.Run("a flush failure surfaces before the rename", func(t *testing.T) {
		t.Parallel()

		path := testCapturePath(t)
		s := newTestSink(t, path, 40, 4)

		must.NoError(t, s.Write(&record{Name: "first", Seq: 1}))
		must.NoError(t, s.f.Close())

		test.Error(t, s.Write(&record{Name: "second", Seq: 2}))
		test.SliceLen(t, 0, rotatedSiblings(t, path))

		must.NoError(t, s.Write(&record{Name: "third", Seq: 3}))
		test.SliceLen(t, 1, rotatedSiblings(t, path))
	})

	T.Run("a prune listing failure does not fail the write", func(t *testing.T) {
		t.Parallel()
		skipIfRoot(t)

		path := testCapturePath(t)
		dir := filepath.Dir(path)
		s := newTestSink(t, path, 40, 1)

		// Without read permission the directory cannot be listed, but renaming
		// within it still works.
		must.NoError(t, os.Chmod(dir, 0o300))
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

		must.NoError(t, s.Write(&record{Name: "first", Seq: 1}))
		must.NoError(t, s.Write(&record{Name: "second", Seq: 2}))
		must.NoError(t, s.Flush())

		lines := readLines(t, path)
		must.SliceLen(t, 1, lines)
		test.EqOp(t, 2, lines[0].Seq)
	})

	T.Run("an unremovable rotated file does not fail the write", func(t *testing.T) {
		t.Parallel()

		path := testCapturePath(t)

		// A non-empty directory occupying a rotated file's name: it sorts
		// oldest, so the pruner reaches for it first and os.Remove refuses.
		stale := path + ".00000101T000000.000000000"
		must.NoError(t, os.Mkdir(stale, 0o700))
		must.NoError(t, os.WriteFile(filepath.Join(stale, "occupant"), []byte("x"), 0o600))

		s := newTestSink(t, path, 40, 1)

		must.NoError(t, s.Write(&record{Name: "first", Seq: 1}))
		must.NoError(t, s.Write(&record{Name: "second", Seq: 2}))
		must.NoError(t, s.Flush())

		// The write landed, and the undeletable sibling is still there.
		lines := readLines(t, path)
		must.SliceLen(t, 1, lines)
		test.EqOp(t, 2, lines[0].Seq)
		_, err := os.Stat(stale)
		test.NoError(t, err)
	})
}

func TestSink_Prune(T *testing.T) {
	T.Parallel()

	const (
		oldest = ".20250101T000000.000000000"
		newer  = ".20250102T000000.000000000"
	)

	T.Run("siblings that are not rotations are kept", func(t *testing.T) {
		t.Parallel()

		// The bracket would make a glob pattern malformed.
		path := filepath.Join(t.TempDir(), "events[.jsonl")
		kept := []string{".gz", ".bak", oldest + ".gz", ".20250101T000000,000000000", ".20250101T000000"}
		for _, suffix := range append([]string{oldest, newer}, kept...) {
			must.NoError(t, os.WriteFile(path+suffix, nil, 0o600))
		}

		s := newTestSink(t, path, 40, 1)
		must.NoError(t, s.Write(&record{Name: "first", Seq: 1}))
		must.NoError(t, s.Write(&record{Name: "second", Seq: 2}))

		for _, suffix := range kept {
			_, err := os.Stat(path + suffix)
			test.NoError(t, err)
		}
		// Only the rotation this sink just made is left.
		rotated := rotatedSiblings(t, path)
		must.SliceLen(t, 1, rotated)
		test.NotEq(t, path+newer, rotated[0])
	})

	T.Run("a failed flush prunes", func(t *testing.T) {
		t.Parallel()

		path := testCapturePath(t)
		s := newTestSink(t, path, DefaultMaxBytes, 1)
		must.NoError(t, os.WriteFile(path+oldest, nil, 0o600))
		must.NoError(t, os.WriteFile(path+newer, nil, 0o600))

		must.NoError(t, s.Write(&record{Name: "first", Seq: 1}))
		s.f = &flakyFile{WriteCloser: s.f, err: syscall.ENOSPC}
		test.Error(t, s.Flush())

		test.Eq(t, []string{path + newer}, rotatedSiblings(t, path))
	})

	T.Run("a failed rotation prunes", func(t *testing.T) {
		t.Parallel()

		path := testCapturePath(t)
		s := newTestSink(t, path, 40, 1)
		must.NoError(t, s.Write(&record{Name: "first", Seq: 1}))
		must.NoError(t, s.Flush())
		must.NoError(t, os.WriteFile(path+oldest, nil, 0o600))
		must.NoError(t, os.WriteFile(path+newer, nil, 0o600))

		// A directory already holding the rotated name makes the rename fail.
		stamped := time.Date(2024, time.March, 4, 5, 6, 7, 0, time.UTC)
		s.clock = &clockmock.ClockMock{NowFunc: func() time.Time { return stamped }}
		blocker := path + "." + stamped.Format(rotatedLayout)
		must.NoError(t, os.MkdirAll(filepath.Join(blocker, "occupant"), 0o700))

		must.NoError(t, s.Write(&record{Name: "second", Seq: 2}))
		must.Error(t, s.rotateErr)

		test.Eq(t, []string{blocker, path + newer}, rotatedSiblings(t, path))
	})
}

func TestSink_Lock(T *testing.T) {
	T.Parallel()

	T.Run("a second sink on one path is refused until the first closes", func(t *testing.T) {
		t.Parallel()

		path := testCapturePath(t)
		first := newTestSink(t, path, 40, 4)

		// The lock has to outlive a rotation, which replaces the live file.
		must.NoError(t, first.Write(&record{Name: "first", Seq: 1}))
		must.NoError(t, first.Write(&record{Name: "second", Seq: 2}))

		_, err := NewSink(&Config{Path: path})
		must.ErrorIs(t, err, ErrPathInUse)

		must.NoError(t, first.Close())
		second, err := NewSink(&Config{Path: path})
		must.NoError(t, err)
		must.NoError(t, second.Close())
	})

	T.Run("a sink that fails to open releases the lock", func(t *testing.T) {
		t.Parallel()

		path := testCapturePath(t)
		must.NoError(t, os.Mkdir(path, 0o700))
		_, err := NewSink(&Config{Path: path})
		must.Error(t, err)

		must.NoError(t, os.Remove(path))
		s, err := NewSink(&Config{Path: path})
		must.NoError(t, err)
		must.NoError(t, s.Close())
	})
}

//nolint:paralleltest // t.Setenv forbids parallel tests.
func TestConfig_Environment(T *testing.T) {
	type parent struct {
		Capture Config
	}

	T.Run("the process PATH is not the sink's path", func(t *testing.T) {
		t.Setenv("PATH", "/usr/bin:/bin")

		cfg, err := config.LoadFromEnvironment[parent]()
		must.NoError(t, err)
		test.EqOp(t, "", cfg.Capture.Path)
	})

	T.Run("FILE_PATH is", func(t *testing.T) {
		t.Setenv("FILE_PATH", "/var/log/capture.jsonl")

		cfg, err := config.LoadFromEnvironment[parent]()
		must.NoError(t, err)
		test.EqOp(t, "/var/log/capture.jsonl", cfg.Capture.Path)
	})
}

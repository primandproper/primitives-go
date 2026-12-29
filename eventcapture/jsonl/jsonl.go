// Package jsonl implements eventcapture.Sink as an append-only,
// size-rotated, newline-delimited JSON file. Each record is marshaled as one
// line; the record's own JSON tags define the wire shape, so the sink
// prescribes nothing about content. Rotated files are renamed
// path.<timestamp> with a fixed-width stamp whose lexical order is
// chronological order, and the oldest are pruned so at most MaxFiles rotated
// siblings are retained alongside the live file. Only names carrying exactly
// that stamp are ever pruned.
//
// A Sink needs sole ownership of its file. Two writers on one path would
// interleave partial lines and rotate the file out from under each other, so
// NewSink takes an exclusive advisory lock, held until Close or process exit,
// and returns ErrPathInUse if another sink has it. The lock is on an empty
// sibling, path.lock, because the live file itself is replaced at every
// rotation; it is left behind on Close, since removing a lock file another
// process may be about to lock would let two processes each hold one. The lock
// only stops other Sinks. On a platform or filesystem without locks the sink
// logs that it is running unlocked, and sole ownership is the deployment's to
// arrange. Give each process its own path, including the old and new instances
// of a rolling deploy that share a volume.
//
// A failed write or rotation does not stop the sink. Lines already accepted
// stay buffered and the next write retries them against a reopened file, and a
// live file that cannot be rotated keeps growing until a retry rotates it.
package jsonl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/primandproper/primitives-go/v3/clock"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/eventcapture"
	"github.com/primandproper/primitives-go/v3/observability/logging"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

const (
	// DefaultMaxBytes is the rotation threshold when Config.MaxBytes is unset.
	DefaultMaxBytes int64 = 64 << 20
	// DefaultMaxFiles is the retained rotated-file count when Config.MaxFiles
	// is unset.
	DefaultMaxFiles = 8

	// rotatedLayout stamps rotated files. Fixed-width and
	// second-plus-nanosecond precise, so lexical order of rotated names is
	// chronological order and two rotations can never collide on a name.
	rotatedLayout = "20060102T150405.000000000"

	// lockSuffix names the lock file beside the live file.
	lockSuffix = ".lock"

	// bufferSize is how many bytes of lines accumulate before a write to the
	// file. One line larger than this is buffered whole.
	bufferSize = 4096
)

// ErrPathInUse indicates another sink, in this process or another, holds the
// lock on the configured path.
var ErrPathInUse = platformerrors.New("jsonl sink path is in use by another sink")

// Config configures a JSONL sink.
type Config struct {
	// Path is the live file's location; parent directories are created as
	// needed. The sink must be the file's only writer. The variable is not named
	// PATH because, embedded without a prefix, that reads the process's $PATH.
	Path string `env:"FILE_PATH" json:"path,omitempty" yaml:"path,omitempty"`
	// MaxBytes is the size at which the live file rotates aside.
	MaxBytes int64 `env:"MAX_BYTES" json:"maxBytes,omitempty" yaml:"maxBytes,omitempty"`
	// MaxFiles is how many rotated files are retained; older ones are pruned.
	MaxFiles int `env:"MAX_FILES" json:"maxFiles,omitempty" yaml:"maxFiles,omitempty"`
}

var _ validation.ValidatableWithContext = (*Config)(nil)

// WithDefaults returns a copy of cfg with every unset knob given the package
// default. It never modifies cfg. A negative knob is left for validation to
// refuse.
func (cfg Config) WithDefaults() Config {
	if cfg.MaxBytes == 0 {
		cfg.MaxBytes = DefaultMaxBytes
	}

	if cfg.MaxFiles == 0 {
		cfg.MaxFiles = DefaultMaxFiles
	}

	return cfg
}

// ValidateWithContext validates a Config struct with its defaults applied.
func (cfg *Config) ValidateWithContext(ctx context.Context) error {
	resolved := cfg.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.Path, validation.Required),
		validation.Field(&resolved.MaxBytes, validation.Min(int64(1))),
		validation.Field(&resolved.MaxFiles, validation.Min(1)),
	)
}

var _ eventcapture.Sink = (*Sink)(nil)

// Sink appends records to a newline-delimited JSON file, rotating it by
// size. Lines are buffered in memory; Flush (called on the Recorder's tick)
// makes the file tail-able, and Close flushes and closes it.
type Sink struct {
	clock clock.Clock
	// f is the live file, nil once the sink is closed.
	f io.WriteCloser
	// info identifies the file f is open on.
	info   fs.FileInfo
	lock   io.Closer
	logger logging.Logger
	// rotateErr is why the last rotation failed, nil once one succeeds.
	rotateErr error
	path      string
	// buf holds accepted lines, always whole, that are not known to be in the
	// file. The first landed bytes of it already are, which is only non-zero
	// after a write stopped partway through a line.
	buf    []byte
	landed int
	// written is the live file's size plus the buffered bytes it lacks.
	written  int64
	maxBytes int64
	maxFiles int
	mu       sync.Mutex
	// stale says the last write to f failed, so the next one reopens first.
	stale bool
}

// Option configures a Sink.
type Option func(*Sink)

// WithClock swaps the clock used to stamp rotated files. Tests generally do
// not need it: under testing/synctest the default clock already runs on
// bubble time, which makes the stamps deterministic.
func WithClock(c clock.Clock) Option {
	return func(s *Sink) {
		if c != nil {
			s.clock = c
		}
	}
}

// WithLogger attaches a logger. Rotation moves capture data to a new path and
// pruning deletes it outright; without a logger both happen invisibly, and a
// prune that keeps failing looks exactly like one that is working until the
// disk fills.
func WithLogger(logger logging.Logger) Option {
	return func(s *Sink) {
		s.logger = logging.NewNamedLogger(logger, "jsonl_capture_sink")
	}
}

// NewSink opens (creating if needed, appending if present) the JSONL file at
// cfg.Path. The live file's byte count is resumed from its current size, so
// rotation thresholds survive a restart. It returns ErrPathInUse if another
// sink has the path open.
func NewSink(cfg *Config, opts ...Option) (*Sink, error) {
	if cfg == nil {
		return nil, platformerrors.New("nil jsonl sink config provided")
	}
	if cfg.Path == "" {
		return nil, platformerrors.New("jsonl sink path is required")
	}

	resolved := cfg.WithDefaults()
	if resolved.MaxBytes < 0 || resolved.MaxFiles < 0 {
		return nil, platformerrors.New("jsonl sink MaxBytes and MaxFiles must not be negative")
	}

	s := &Sink{
		path:     filepath.Clean(resolved.Path),
		maxBytes: resolved.MaxBytes,
		maxFiles: resolved.MaxFiles,
		clock:    clock.NewClock(),
		logger:   logging.NewNamedLogger(nil, "jsonl_capture_sink"),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}

	if dir := filepath.Dir(s.path); dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, platformerrors.Wrap(err, "creating sink directory")
		}
	}

	lock, err := acquireLock(s.path + lockSuffix)
	switch {
	case err == nil:
		s.lock = lock
	case errors.Is(err, errors.ErrUnsupported):
		s.logger.WithValue("path", s.path).Error("capture file cannot be locked, continuing without a lock", err)
	default:
		return nil, platformerrors.Wrap(err, "locking sink file")
	}

	f, info, err := s.open()
	if err != nil {
		s.unlock()

		return nil, err
	}
	s.adoptLocked(f, info)

	return s, nil
}

// Write marshals one record and appends it as a line, rotating first if the
// line would push the live file past MaxBytes. A line larger than MaxBytes on
// its own is still written (to a fresh file) rather than lost.
//
// An error means this record was not accepted. Records accepted earlier are
// still buffered, and the next Write or Flush retries them. A rotation that
// fails is not an error here, because the record is still accepted into the
// live file: it is logged, retried by later calls, and reported by Flush.
func (s *Sink) Write(record any) error {
	line, err := json.Marshal(record)
	if err != nil {
		return platformerrors.Wrap(err, "marshaling record")
	}
	line = append(line, '\n')

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.f == nil {
		return platformerrors.New("sink is closed")
	}

	rotate := s.written > 0 && s.written+int64(len(line)) > s.maxBytes
	if rotate || len(s.buf)+len(line) > bufferSize {
		if err = s.flushLocked(); err != nil {
			return platformerrors.Wrap(err, "writing buffered records")
		}
	}
	if rotate {
		s.rotateLocked()
	}

	s.buf = append(s.buf, line...)
	s.written += int64(len(line))

	return nil
}

// Flush pushes buffered lines to the OS so the file can be tailed between
// rotations. It also retries a rotation that failed, and returns the error if
// it is still failing, so that a sink that cannot rotate shows up in the
// caller's error count.
func (s *Sink) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.f == nil {
		return nil
	}

	err := s.flushLocked()
	if err == nil && s.rotateErr != nil {
		s.rotateLocked()
		err = s.rotateErr
	}
	if err != nil {
		// Whatever is wrong may be a full disk, which pruning can relieve.
		s.pruneLocked()
	}

	return err
}

// Close flushes and closes the live file and releases its lock. Safe to call
// more than once.
func (s *Sink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.f == nil {
		return nil
	}

	flushErr := s.flushLocked()
	closeErr := s.f.Close()
	s.f, s.buf = nil, nil
	s.unlock()

	if flushErr != nil {
		return flushErr
	}
	if errors.Is(closeErr, fs.ErrClosed) {
		// A failed rotation on Windows leaves the handle closed.
		return nil
	}

	return closeErr
}

// unlock releases the path's lock, if the sink got one.
func (s *Sink) unlock() {
	if s.lock == nil {
		return
	}

	if err := s.lock.Close(); err != nil {
		s.logger.Error("releasing capture file lock", err)
	}
	s.lock = nil
}

// open opens the live file for appending, creating it if needed.
func (s *Sink) open() (*os.File, fs.FileInfo, error) {
	f, err := os.OpenFile(s.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, platformerrors.Wrap(err, "opening sink file")
	}

	info, err := f.Stat()
	if err != nil {
		return nil, nil, platformerrors.Join(platformerrors.Wrap(err, "stating sink file"), f.Close())
	}

	return f, info, nil
}

// adoptLocked makes f the live file, closing the one it replaces, and resumes
// the byte count from its current size.
func (s *Sink) adoptLocked(f *os.File, info fs.FileInfo) {
	if s.f != nil {
		if err := s.f.Close(); err != nil && !errors.Is(err, fs.ErrClosed) {
			s.logger.Error("closing replaced capture file", err)
		}

		if !os.SameFile(s.info, info) {
			// A line cut short in the old file has to be written whole to this
			// one, and an overdue rotation of the old file is moot.
			s.landed = 0
			s.rotateErr = nil
		}
	}

	s.f, s.info, s.stale = f, info, false
	s.written = info.Size() + int64(len(s.buf)-s.landed)
}

// flushLocked writes the buffered lines to the live file, reopening it first
// if the previous attempt failed. On error the lines that did not land stay
// buffered.
func (s *Sink) flushLocked() error {
	if len(s.buf) == 0 {
		return nil
	}

	var openErr error
	if s.stale {
		// Failing to reopen is not fatal: the old handle may work again, as it
		// does once a full disk has space.
		f, info, err := s.open()
		if err == nil {
			s.adoptLocked(f, info)
		}
		openErr = err
	}

	n, err := s.f.Write(s.buf[s.landed:])
	s.landed += n
	if err != nil {
		// Drop the lines that landed whole and keep the rest.
		done := bytes.LastIndexByte(s.buf[:s.landed], '\n') + 1
		s.buf = append(s.buf[:0], s.buf[done:]...)
		s.landed -= done

		// Only on the first failure of a run, so an outage does not list the
		// directory once per record. Flush prunes on every tick of one.
		if !s.stale {
			s.pruneLocked()
		}
		s.stale = true

		return platformerrors.Join(err, openErr)
	}

	s.buf, s.landed, s.stale = s.buf[:0], 0, false

	return nil
}

// rotateLocked renames the live file aside and starts a fresh one, recording
// the outcome in rotateErr. The buffer must already be flushed. The old handle
// is kept until both steps succeed, so on failure the sink goes on writing.
func (s *Sink) rotateLocked() {
	err := s.replaceLocked()
	first := s.rotateErr == nil
	s.rotateErr = err

	if err != nil && !first {
		// Every write past MaxBytes retries; one log line and one prune is
		// enough, and Flush repeats both the prune and the error.
		return
	}
	if err != nil {
		s.logger.WithValue("path", s.path).Error("rotating capture file, continuing with the current one", err)
	}

	s.pruneLocked()
}

// replaceLocked does the rename and reopen of a rotation.
func (s *Sink) replaceLocked() error {
	if runtime.GOOS == "windows" {
		// Windows refuses to rename a file Go has open. Marking the handle
		// stale makes the next write reopen the live file if this fails.
		s.stale = true
		if err := s.f.Close(); err != nil && !errors.Is(err, fs.ErrClosed) {
			return platformerrors.Wrap(err, "closing before rotation")
		}
	}

	rotated := s.path + "." + s.clock.Now().UTC().Format(rotatedLayout)
	switch err := os.Rename(s.path, rotated); {
	case err == nil:
		s.logger.WithValues(map[string]any{"rotated_to": rotated, "bytes": s.written}).Info("rotated capture file")
	case errors.Is(err, fs.ErrNotExist):
		// Already moved, by an earlier attempt that then failed to open the
		// fresh file or by something else. Only the open is left to do.
	default:
		return platformerrors.Wrap(err, "rotating sink file")
	}

	f, info, err := s.open()
	if err != nil {
		return err
	}
	s.adoptLocked(f, info)

	return nil
}

// pruneLocked deletes the oldest rotated files until at most MaxFiles remain.
// The rotation stamp is fixed-width, so lexical order is age order. Prune
// failures do not fail the write — losing old capture files beats failing a
// write — but they are logged, because a prune that never succeeds is
// indistinguishable from one that is working right up until the disk fills.
func (s *Sink) pruneLocked() {
	dir, base := filepath.Split(s.path)
	if dir == "" {
		dir = "."
	}

	// Sorted by name, which for rotations of one file is oldest first.
	entries, err := os.ReadDir(dir)
	if err != nil {
		s.logger.Error("listing rotated capture files for pruning", err)

		return
	}

	var rotated []string
	for _, entry := range entries {
		if isRotationOf(base, entry.Name()) {
			rotated = append(rotated, filepath.Join(dir, entry.Name()))
		}
	}

	for _, old := range rotated[:max(0, len(rotated)-s.maxFiles)] {
		if removeErr := os.Remove(old); removeErr != nil {
			// Best effort; the next prune retries.
			s.logger.WithValue("path", old).Error("pruning rotated capture file", removeErr)
		}
	}
}

// isRotationOf reports whether name is one rotateLocked gives a rotation of
// base. The stamp is formatted back because time.Parse is laxer than Format.
func isRotationOf(base, name string) bool {
	stamp, ok := strings.CutPrefix(name, base+".")
	if !ok {
		return false
	}

	at, err := time.Parse(rotatedLayout, stamp)

	return err == nil && at.Format(rotatedLayout) == stamp
}

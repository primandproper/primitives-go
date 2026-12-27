package objectstorage

import (
	"context"
	"errors"
	"io"
	"iter"
	"mime"
	"net/http"
	"syscall"
	"time"

	"github.com/primandproper/primitives-go/v3/circuitbreaking"
	platformerrors "github.com/primandproper/primitives-go/v3/errors"
	"github.com/primandproper/primitives-go/v3/observability"
	"github.com/primandproper/primitives-go/v3/observability/keys"
	"github.com/primandproper/primitives-go/v3/uploads"

	"gocloud.dev/blob"
	"gocloud.dev/gcerrors"
)

var (
	_ uploads.UploadManager = (*Uploader)(nil)
	_ uploads.RangeReader   = (*Uploader)(nil)
	_ uploads.URLSigner     = (*Uploader)(nil)
	_ uploads.Attributer    = (*Uploader)(nil)
	_ uploads.Lister        = (*Uploader)(nil)
)

// rejected reports an operation the circuit breaker refused to attempt: it
// counts the rejection and puts it on the span, then returns the sentinel
// wrapped with what was being attempted.
//
// All eight methods used to return a bare circuitbreaking.ErrCircuitBroken here,
// which left the span green and no counter moved. errors.Is still matches the
// sentinel through the wrap, so callers branching on it are unaffected.
func (u *Uploader) rejected(ctx context.Context, op observability.Operation, operation string) error {
	u.instruments.rejected(ctx, operation)

	return op.Error(circuitbreaking.ErrCircuitBroken, "%s rejected by open circuit breaker", operation)
}

// isNotFound accepts, for circuitbreaking.Report, the error that proves the
// storage backend answered: there is no such object.
//
// ENOTDIR is the filesystem's answer for a key beneath an existing object, such as
// "a.txt/b", and fileblob gives it no code.
func isNotFound(err error) bool {
	return gcerrors.Code(err) == gcerrors.NotFound || errors.Is(err, syscall.ENOTDIR)
}

// withNotFound joins uploads.ErrNotFound onto err when err says there is no such
// object, and returns any other err as it is.
func withNotFound(err error) error {
	if !isNotFound(err) {
		return err
	}

	return platformerrors.Join(uploads.ErrNotFound, err)
}

// isRefused accepts, for circuitbreaking.Report, a refusal of what the caller
// asked for: a key that is not UTF-8, a negative offset or expiry, a condition the
// stored object does not meet. gocloud makes most of these itself, and one the
// storage backend makes is an answer.
func isRefused(err error) bool {
	switch gcerrors.Code(err) {
	case gcerrors.InvalidArgument, gcerrors.FailedPrecondition:
		return true
	default:
		return false
	}
}

// isAlreadyExists accepts, for circuitbreaking.Report, a create-only Save finding
// its path taken.
func isAlreadyExists(err error) bool {
	return errors.Is(err, uploads.ErrAlreadyExists)
}

// isContentTypeRefused returns a predicate for circuitbreaking.Report that
// accepts any error from opening a writer with a malformed content type. gocloud
// parses it before asking the backend, and returns mime's bare error.
func isContentTypeRefused(contentType string) func(error) bool {
	return func(error) bool {
		if contentType == "" {
			return false
		}
		_, _, err := mime.ParseMediaType(contentType)

		return err != nil
	}
}

// isSigningRefused returns a predicate for circuitbreaking.Report that accepts
// any error from signing with options gocloud turns down before asking the
// driver. Unlike a bad key or expiry, these carry no gcerrors code.
func isSigningRefused(opts *blob.SignedURLOptions) func(error) bool {
	return func(error) bool {
		switch opts.Method {
		case http.MethodPut:
			return false
		case "", http.MethodGet, http.MethodDelete:
			return opts.ContentType != ""
		default:
			return true
		}
	}
}

// Save writes the contents of r to the object at path.
//
// With uploads.WithCreateOnly it fails with uploads.ErrAlreadyExists if an object
// is there already. The object stores make that check as they commit the write, so
// it holds against every other writer. The filesystem has no such operation, and
// there it holds against writes through this Uploader only.
func (u *Uploader) Save(ctx context.Context, path string, r io.Reader, opts ...uploads.SaveOption) error {
	ctx, op := u.o11y.Begin(ctx, observability.WithValue(keys.FilenameKey, path))
	defer op.End()

	if u.circuitBreaker.CannotProceed() {
		return u.rejected(ctx, op, opSave)
	}

	so := uploads.BuildSaveOptions(opts...)

	startTime := time.Now()

	// gocloud commits the write when Close returns without error, so a mid-copy failure must
	// abort the write by cancelling its context before Close; otherwise a truncated object is
	// committed at path even though Save reports an error.
	writeCtx, cancelWrite := context.WithCancel(ctx)
	defer cancelWrite()

	writerOpts := &blob.WriterOptions{
		ContentType:        so.ContentType,
		CacheControl:       so.CacheControl,
		ContentDisposition: so.ContentDisposition,
		IfNotExist:         so.CreateOnly,
	}

	var staged *stagedWrite
	if u.filesystem != nil {
		staged = &stagedWrite{committer: u.filesystem}
		writerOpts.BeforeWrite = staged.beforeWrite
	}

	writer, err := u.bucket.NewWriter(writeCtx, path, writerOpts)
	if err != nil {
		u.instruments.failed(ctx, opSave, startTime)
		circuitbreaking.Report(u.circuitBreaker, err, isRefused, isContentTypeRefused(so.ContentType))
		return op.Error(err, "creating object writer")
	}

	written, copyErr := io.Copy(writer, r)

	var commitErr error
	switch {
	case copyErr != nil:
		cancelWrite()
		commitErr = writer.Close()
	case staged != nil:
		commitErr = staged.commit(ctx, u.bucket, path, writer, cancelWrite, so.CreateOnly)
	default:
		commitErr = writer.Close()
	}

	// The only condition Save sets is that the path be free.
	if so.CreateOnly && gcerrors.Code(commitErr) == gcerrors.FailedPrecondition {
		commitErr = platformerrors.Join(uploads.ErrAlreadyExists, commitErr)
	}

	if err = errors.Join(copyErr, commitErr); err != nil {
		u.instruments.failed(ctx, opSave, startTime)

		// Aborting the write above makes Close report a cancellation of this
		// method's own making, which must not pass for the caller's and hide the
		// failure that prompted it.
		outcome := err
		if copyErr != nil && ctx.Err() == nil {
			outcome = copyErr
		}
		circuitbreaking.Report(u.circuitBreaker, outcome, isRefused, isAlreadyExists)
		return op.Error(err, "writing object content")
	}

	op.Set(keys.LengthKey, written)

	u.instruments.succeeded(ctx, opSave, startTime)
	u.circuitBreaker.Succeeded()
	return nil
}

// Open returns a reader for the object at path. The caller is responsible for closing it.
func (u *Uploader) Open(ctx context.Context, path string) (io.ReadCloser, error) {
	return u.openRange(ctx, path, 0, -1, opOpen, "opening object reader")
}

// OpenRange returns a reader over length bytes of the object at path, starting at offset. A
// negative length reads to the end. The caller is responsible for closing it.
func (u *Uploader) OpenRange(ctx context.Context, path string, offset, length int64) (io.ReadCloser, error) {
	return u.openRange(ctx, path, offset, length, opOpenRange, "opening ranged object reader")
}

func (u *Uploader) openRange(ctx context.Context, path string, offset, length int64, operation, failureDesc string) (io.ReadCloser, error) {
	ctx, op := u.o11y.Begin(ctx, observability.WithValue(keys.FilenameKey, path))
	defer op.End()

	if u.circuitBreaker.CannotProceed() {
		return nil, u.rejected(ctx, op, operation)
	}

	startTime := time.Now()

	reader, err := u.bucket.NewRangeReader(ctx, path, offset, length, nil)
	if err != nil {
		u.instruments.failed(ctx, operation, startTime)
		circuitbreaking.Report(u.circuitBreaker, err, isNotFound, isRefused)
		return nil, op.Error(withNotFound(err), "%s", failureDesc)
	}

	op.Set(keys.LengthKey, reader.Size())

	u.instruments.succeeded(ctx, operation, startTime)
	u.circuitBreaker.Succeeded()
	return reader, nil
}

// Delete removes the object at path.
func (u *Uploader) Delete(ctx context.Context, path string) error {
	ctx, op := u.o11y.Begin(ctx, observability.WithValue(keys.FilenameKey, path))
	defer op.End()

	if u.circuitBreaker.CannotProceed() {
		return u.rejected(ctx, op, opDelete)
	}

	startTime := time.Now()

	err := u.bucket.Delete(ctx, path)
	if err != nil {
		u.instruments.failed(ctx, opDelete, startTime)
		circuitbreaking.Report(u.circuitBreaker, err, isNotFound, isRefused)
		return op.Error(withNotFound(err), "deleting object")
	}

	u.instruments.succeeded(ctx, opDelete, startTime)
	u.circuitBreaker.Succeeded()
	return nil
}

// Exists reports whether an object exists at path.
func (u *Uploader) Exists(ctx context.Context, path string) (bool, error) {
	ctx, op := u.o11y.Begin(ctx, observability.WithValue(keys.FilenameKey, path))
	defer op.End()

	if u.circuitBreaker.CannotProceed() {
		return false, u.rejected(ctx, op, opExists)
	}

	startTime := time.Now()

	exists, err := u.bucket.Exists(ctx, path)
	if err != nil && !isNotFound(err) {
		u.instruments.failed(ctx, opExists, startTime)
		circuitbreaking.Report(u.circuitBreaker, err, isRefused)
		return false, op.Error(err, "checking object existence")
	}

	u.instruments.succeeded(ctx, opExists, startTime)
	u.circuitBreaker.Succeeded()
	return exists, nil
}

// Attributes fetches the stored metadata for the object at path.
func (u *Uploader) Attributes(ctx context.Context, path string) (*uploads.Attributes, error) {
	ctx, op := u.o11y.Begin(ctx, observability.WithValue(keys.FilenameKey, path))
	defer op.End()

	if u.circuitBreaker.CannotProceed() {
		return nil, u.rejected(ctx, op, opAttributes)
	}

	startTime := time.Now()

	attrs, err := u.bucket.Attributes(ctx, path)
	if err != nil {
		u.instruments.failed(ctx, opAttributes, startTime)
		circuitbreaking.Report(u.circuitBreaker, err, isNotFound, isRefused)
		return nil, op.Error(withNotFound(err), "fetching object attributes")
	}

	u.instruments.succeeded(ctx, opAttributes, startTime)
	u.circuitBreaker.Succeeded()
	return &uploads.Attributes{
		ContentType:        attrs.ContentType,
		CacheControl:       attrs.CacheControl,
		ContentDisposition: attrs.ContentDisposition,
		ETag:               attrs.ETag,
		ModTime:            attrs.ModTime,
		Size:               attrs.Size,
	}, nil
}

// List streams the objects stored under prefix. Objects are fetched lazily as the returned
// iterator is consumed; the caller may stop early by breaking out of the range loop.
func (u *Uploader) List(ctx context.Context, prefix string) iter.Seq2[uploads.ObjectInfo, error] {
	return func(yield func(uploads.ObjectInfo, error) bool) {
		spanCtx, op := u.o11y.Begin(ctx, observability.WithValue("prefix", prefix))
		defer op.End()

		if u.circuitBreaker.CannotProceed() {
			yield(uploads.ObjectInfo{}, u.rejected(spanCtx, op, opList))
			return
		}

		startTime := time.Now()

		it := u.bucket.List(&blob.ListOptions{Prefix: prefix})

		count := 0
		for {
			obj, err := it.Next(spanCtx)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				u.instruments.failed(spanCtx, opList, startTime)
				circuitbreaking.Report(u.circuitBreaker, err, isNotFound, isRefused)
				yield(uploads.ObjectInfo{}, op.Error(err, "listing objects"))
				return
			}

			// The filesystem backend stages uploads beside their destination, and
			// fileblob lists them.
			if u.filesystem != nil && isStagedFile(obj.Key) {
				continue
			}

			count++
			if !yield(uploads.ObjectInfo{
				Path:    obj.Key,
				ModTime: obj.ModTime,
				Size:    obj.Size,
				IsDir:   obj.IsDir,
			}, nil) {
				break
			}
		}

		op.Set("object.count", count)

		u.instruments.succeeded(spanCtx, opList, startTime)
		u.circuitBreaker.Succeeded()
	}
}

// SignedURL mints a signed URL granting temporary, direct access to the object at path.
//
// Not every provider can sign: memory cannot, and filesystem is opened with no URL signer. On
// those the call returns an error matching uploads.ErrSigningUnsupported, joined with gocloud's
// own, so a caller branches on the sentinel and never on gocloud.dev/gcerrors.
//
// That refusal is not held against the circuit breaker. It is a capability answer the driver
// gives without touching storage, so counting it as a failure let a caller that asked a
// development bucket for URLs trip the breaker and take Save and Open down with it — an outage
// manufactured from a configuration fact. It is reported as a success, because the breaker has
// already let the call through and has to hear an outcome for it: one that limits how many trial
// calls a half-open circuit admits would otherwise wait on this one forever.
func (u *Uploader) SignedURL(ctx context.Context, path string, opts *uploads.SignedURLOptions) (string, error) {
	ctx, op := u.o11y.Begin(ctx, observability.WithValue(keys.FilenameKey, path))
	defer op.End()

	if u.circuitBreaker.CannotProceed() {
		return "", u.rejected(ctx, op, opSignedURL)
	}

	signOpts := &blob.SignedURLOptions{}
	if opts != nil {
		signOpts.Expiry = opts.Expiry
		signOpts.Method = opts.Method
		signOpts.ContentType = opts.ContentType
	}

	startTime := time.Now()

	signedURL, err := u.bucket.SignedURL(ctx, path, signOpts)
	if gcerrors.Code(err) == gcerrors.Unimplemented {
		u.instruments.unsupported(ctx, opSignedURL)
		u.circuitBreaker.Succeeded()
		return "", op.Error(platformerrors.Join(uploads.ErrSigningUnsupported, err), "signing object URL")
	}
	if err != nil {
		u.instruments.failed(ctx, opSignedURL, startTime)
		circuitbreaking.Report(u.circuitBreaker, err, isRefused, isSigningRefused(signOpts))
		return "", op.Error(err, "signing object URL")
	}

	u.instruments.succeeded(ctx, opSignedURL, startTime)
	u.circuitBreaker.Succeeded()
	return signedURL, nil
}

// Close releases the underlying gocloud bucket, and with it whatever client
// the provider opened. It does not delete anything.
//
// It is safe to call more than once: the bucket is closed by the first call, and
// the rest report the same result.
func (u *Uploader) Close() error {
	return u.Shutdown(context.Background())
}

// Shutdown is Close under the name a do container calls, and it
// stops waiting when ctx is done. The two share one release: whichever is called
// first performs it, and both report how it went.
func (u *Uploader) Shutdown(ctx context.Context) error {
	return u.closing.Do(ctx, func() error {
		if u.bucket == nil {
			return nil
		}

		return u.bucket.Close()
	})
}

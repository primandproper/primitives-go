package uploads

import (
	"bytes"
	"context"
	"errors"
	"io"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"
)

var (
	// ErrNotFound is returned when an operation names an object that does not
	// exist. Implementations join it with the provider's own error, so errors.Is
	// matches it on every backend and a caller can tell a missing object from an
	// outage without importing a storage driver's error package.
	ErrNotFound = platformerrors.New("object not found")

	// ErrAlreadyExists is returned by Save when WithCreateOnly was given and an
	// object is already stored at the path. That object is left as it was.
	ErrAlreadyExists = platformerrors.New("object already exists")
)

// UploadManager reads and writes objects in a storage provider.
type UploadManager interface {
	// Save writes the contents of r to the object at path, replacing any object
	// already there unless WithCreateOnly is given.
	//
	// A caller storing content a user supplied should pass WithContentType with a
	// type it chose, or WithContentDisposition("attachment"). See
	// SaveOptions.ContentType for why.
	Save(ctx context.Context, path string, r io.Reader, opts ...SaveOption) error
	// Open returns a reader for the object at path. The caller must close it. A
	// missing object is ErrNotFound.
	Open(ctx context.Context, path string) (io.ReadCloser, error)
	// Delete removes the object at path. A missing object is ErrNotFound.
	Delete(ctx context.Context, path string) error
	// Exists reports whether an object exists at path.
	Exists(ctx context.Context, path string) (bool, error)
	// Close releases the provider's client — for the gocloud-backed providers,
	// the underlying *blob.Bucket. It does not delete anything. After Close the
	// manager must not be used again.
	Close() error
}

type (
	// SaveOption customizes a Save call.
	SaveOption func(*SaveOptions)

	// SaveOptions are the resolved settings for a Save call. Implementations obtain one via
	// BuildSaveOptions.
	SaveOptions struct {
		_ struct{} `json:"-"`

		// ContentType sets the stored Content-Type. When empty, the provider sniffs it from the
		// content on write.
		//
		// Sniffing lets whoever supplied the content choose the type. An upload that
		// sniffs as text/html and is served from the bucket's origin runs its scripts
		// there, which is stored cross-site scripting. Callers that serve user uploads
		// should set this explicitly, or set ContentDisposition to "attachment".
		ContentType string
		// CacheControl sets the stored Cache-Control header for served objects.
		CacheControl string
		// ContentDisposition sets the stored Content-Disposition header for served objects.
		// "attachment" makes a browser download the object rather than render it.
		ContentDisposition string
		// CreateOnly makes Save fail with ErrAlreadyExists, rather than overwrite, when an object
		// is already stored at the path.
		CreateOnly bool
	}
)

// WithContentType sets the stored Content-Type for a saved object.
func WithContentType(contentType string) SaveOption {
	return func(o *SaveOptions) { o.ContentType = contentType }
}

// WithCacheControl sets the stored Cache-Control header for a saved object.
func WithCacheControl(cacheControl string) SaveOption {
	return func(o *SaveOptions) { o.CacheControl = cacheControl }
}

// WithContentDisposition sets the stored Content-Disposition header for a saved object.
func WithContentDisposition(contentDisposition string) SaveOption {
	return func(o *SaveOptions) { o.ContentDisposition = contentDisposition }
}

// WithCreateOnly makes Save fail with ErrAlreadyExists, rather than overwrite, when an object is
// already stored at the path.
func WithCreateOnly() SaveOption {
	return func(o *SaveOptions) { o.CreateOnly = true }
}

// BuildSaveOptions resolves SaveOptions from a list of options. UploadManager implementations call
// this to read the requested settings.
func BuildSaveOptions(opts ...SaveOption) SaveOptions {
	var o SaveOptions
	for _, fn := range opts {
		fn(&o)
	}

	return o
}

// SaveFile is a convenience helper that saves a byte slice via UploadManager.Save.
func SaveFile(ctx context.Context, m UploadManager, path string, content []byte, opts ...SaveOption) error {
	return m.Save(ctx, path, bytes.NewReader(content), opts...)
}

// ReadFile is a convenience helper that reads an entire object into memory via UploadManager.Open.
func ReadFile(ctx context.Context, m UploadManager, path string) (b []byte, err error) {
	r, err := m.Open(ctx, path)
	if err != nil {
		return nil, err
	}

	defer func() {
		err = errors.Join(err, r.Close())
	}()

	b, err = io.ReadAll(r)

	return b, err
}

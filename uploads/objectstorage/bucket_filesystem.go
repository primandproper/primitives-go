package objectstorage

import (
	"context"
	"encoding"
	"os"
	"strconv"
	"strings"

	platformerrors "github.com/primandproper/primitives-go/v3/errors"

	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// defaultDirectoryMode is the mode for directories the filesystem backend creates.
// 0700 (owner-only) is used instead of gocloud's 0777 default so other users on the
// host can't traverse into the upload directory and read stored objects.
const defaultDirectoryMode DirectoryMode = 0o700

// defaultFileMode is the mode for the files the filesystem backend writes, both
// the object and the sidecar holding its attributes. gocloud would leave them at
// 0666 less the umask.
const defaultFileMode FileMode = 0o600

// DirectoryMode is a Unix file mode that parses as octal from configuration.
//
// It exists because os.FileMode is a uint32, and every config decoder reads a
// bare integer in base 10 — so DIRECTORY_MODE=0700 parsed to decimal 700, which
// is 0o1274: the sticky bit plus a permission set nobody asked for. Every way
// anyone writes a Unix mode is octal, so that is what this parses.
type DirectoryMode os.FileMode

var (
	_ encoding.TextUnmarshaler = (*DirectoryMode)(nil)
	_ encoding.TextMarshaler   = DirectoryMode(0)
)

// UnmarshalText parses a mode in octal, with or without a leading "0" or "0o".
func (m *DirectoryMode) UnmarshalText(text []byte) error {
	return unmarshalMode((*os.FileMode)(m), text, "directory")
}

// MarshalText renders the mode as octal, so a round trip through config is
// stable.
func (m DirectoryMode) MarshalText() ([]byte, error) {
	return marshalMode(m.FileMode()), nil
}

// FileMode returns the mode as an os.FileMode.
func (m DirectoryMode) FileMode() os.FileMode {
	return os.FileMode(m)
}

// FileMode is DirectoryMode for files: a Unix file mode that parses as octal
// from configuration.
type FileMode os.FileMode

var (
	_ encoding.TextUnmarshaler = (*FileMode)(nil)
	_ encoding.TextMarshaler   = FileMode(0)
)

// UnmarshalText parses a mode in octal, with or without a leading "0" or "0o".
func (m *FileMode) UnmarshalText(text []byte) error {
	return unmarshalMode((*os.FileMode)(m), text, "file")
}

// MarshalText renders the mode as octal, so a round trip through config is
// stable.
func (m FileMode) MarshalText() ([]byte, error) {
	return marshalMode(m.FileMode()), nil
}

// FileMode returns the mode as an os.FileMode.
func (m FileMode) FileMode() os.FileMode {
	return os.FileMode(m)
}

// unmarshalMode parses text as octal into m, leaving m alone when text is blank.
// kind names the mode in the error.
func unmarshalMode(m *os.FileMode, text []byte, kind string) error {
	raw := strings.TrimSpace(string(text))
	if raw == "" {
		return nil
	}

	// Base 8 explicitly rather than ParseUint's base-0 auto-detection: base 0
	// would read an unprefixed "700" as decimal, which is the bug these types
	// exist to prevent.
	parsed, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimPrefix(raw, "0o"), "0O"), 8, 32)
	if err != nil {
		return platformerrors.Wrapf(err, "parsing %s mode %q as octal", kind, raw)
	}

	*m = os.FileMode(parsed)

	return nil
}

func marshalMode(m os.FileMode) []byte {
	return []byte("0o" + strconv.FormatUint(uint64(m), 8))
}

type (
	// FilesystemConfig configures a filesystem-based objectstorage provider.
	FilesystemConfig struct {
		_ struct{} `json:"-" yaml:"-"`

		RootDirectory string `env:"ROOT_DIRECTORY" json:"rootDirectory,omitempty" yaml:"rootDirectory,omitempty"`
		// DirectoryMode is the mode for directories the backend creates, parsed as
		// octal. Defaults to 0700 when unset (zero).
		DirectoryMode DirectoryMode `env:"DIRECTORY_MODE" json:"directoryMode,omitempty" yaml:"directoryMode,omitempty"`
		// FileMode is the mode for files the backend writes, parsed as octal and
		// applied whatever the umask. Defaults to 0600 when unset (zero). It may hold
		// permission bits only, and must let the owner read and write: an Uploader
		// has to read back and overwrite what it stored.
		FileMode FileMode `env:"FILE_MODE" json:"fileMode,omitempty" yaml:"fileMode,omitempty"`
	}
)

// WithDefaults returns a copy of c with unset modes given their owner-only
// defaults. It never modifies c.
func (c FilesystemConfig) WithDefaults() FilesystemConfig {
	if c.DirectoryMode == 0 {
		c.DirectoryMode = defaultDirectoryMode
	}

	if c.FileMode == 0 {
		c.FileMode = defaultFileMode
	}

	return c
}

var _ validation.ValidatableWithContext = (*FilesystemConfig)(nil)

// ValidateWithContext validates the FilesystemConfig with its defaults applied.
func (c *FilesystemConfig) ValidateWithContext(ctx context.Context) error {
	resolved := c.WithDefaults()

	return validation.ValidateStructWithContext(ctx, &resolved,
		validation.Field(&resolved.RootDirectory, validation.Required),
		validation.Field(&resolved.FileMode, validation.By(func(any) error {
			const ownerReadWrite = 0o600

			mode := resolved.FileMode.FileMode()
			if mode&^os.ModePerm != 0 || mode&ownerReadWrite != ownerReadWrite {
				return platformerrors.Newf("file mode %#o must be permission bits that include 0600", uint32(mode))
			}

			return nil
		})),
	)
}

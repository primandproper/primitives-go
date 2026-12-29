package objectstorage

import (
	"testing"

	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestFilesystemConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &FilesystemConfig{
			RootDirectory: t.Name(),
		}

		test.NoError(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with missing root directory", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		cfg := &FilesystemConfig{}

		test.Error(t, cfg.ValidateWithContext(ctx))
	})

	T.Run("with file modes the backend could not work with", func(t *testing.T) {
		t.Parallel()

		for _, mode := range []FileMode{0o400, 0o200, 0o066, 0o1600} {
			cfg := &FilesystemConfig{RootDirectory: t.Name(), FileMode: mode}
			test.Error(t, cfg.ValidateWithContext(t.Context()), test.Sprintf("mode %#o", mode))
		}
	})
}

func TestFilesystemConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("fills in unset modes", func(t *testing.T) {
		t.Parallel()

		cfg := FilesystemConfig{RootDirectory: "r"}.WithDefaults()

		test.Eq(t, FilesystemConfig{RootDirectory: "r", DirectoryMode: 0o700, FileMode: 0o600}, cfg)
	})

	T.Run("keeps configured modes", func(t *testing.T) {
		t.Parallel()

		cfg := FilesystemConfig{RootDirectory: "r", DirectoryMode: 0o750, FileMode: 0o640}

		test.Eq(t, cfg, cfg.WithDefaults())
	})
}

func TestFileMode(T *testing.T) {
	T.Parallel()

	T.Run("parses octal and round trips", func(t *testing.T) {
		t.Parallel()

		var parsed, again FileMode
		must.NoError(t, parsed.UnmarshalText([]byte("0640")))
		test.EqOp(t, FileMode(0o640), parsed)

		out, err := parsed.MarshalText()
		must.NoError(t, err)
		must.NoError(t, again.UnmarshalText(out))
		test.EqOp(t, parsed, again)
	})

	T.Run("rejects a non-octal value", func(t *testing.T) {
		t.Parallel()

		var m FileMode
		test.Error(t, m.UnmarshalText([]byte("0800")))
	})
}

func TestDirectoryMode_UnmarshalText(T *testing.T) {
	T.Parallel()

	// The bug: os.FileMode is a uint32, so every decoder read DIRECTORY_MODE=0700
	// in base 10 — decimal 700 is 0o1274, the sticky bit plus a permission set
	// nobody asked for.
	T.Run("parses octal with and without a prefix", func(t *testing.T) {
		t.Parallel()

		for _, raw := range []string{"0700", "700", "0o700"} {
			var m DirectoryMode
			must.NoError(t, m.UnmarshalText([]byte(raw)), must.Sprintf("input %q", raw))
			test.EqOp(t, DirectoryMode(0o700), m, test.Sprintf("input %q", raw))
		}
	})

	T.Run("rejects a non-octal value", func(t *testing.T) {
		t.Parallel()

		var m DirectoryMode
		test.Error(t, m.UnmarshalText([]byte("0800")))
	})

	T.Run("round trips through MarshalText", func(t *testing.T) {
		t.Parallel()

		out, err := DirectoryMode(0o750).MarshalText()
		must.NoError(t, err)

		var m DirectoryMode
		must.NoError(t, m.UnmarshalText(out))
		test.EqOp(t, DirectoryMode(0o750), m)
	})
}

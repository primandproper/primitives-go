package http

import (
	"net/http"
	"path"
	"strings"
)

// indexFile is the app shell: what "/" answers with, and what WithSPAFallback
// falls back to.
const indexFile = "index.html"

// RootLevelAssetsHandler returns an http.HandlerFunc that serves static files from assetsDir.
// It only serves root-level files (no subdirectories) and guards against path traversal.
// Register with router.Get("/*", RootLevelAssetsHandler(assetsDir)) as the last route.
//
// "/" serves index.html. A path with any segment beginning with a dot is a 404,
// whether or not the file exists, so a .env or .git beside the bundle is not
// served. WithSPAFallback also serves index.html for client-side routes; the
// package's other options have no effect here.
//
// Every failure to resolve a path answers 404, the same as a path that resolves
// cleanly to nothing. The alternative, reporting why, describes the server's
// filesystem to whoever asked for the file.
func RootLevelAssetsHandler(assetsDir string, opts ...Option) http.HandlerFunc {
	o := newOptions(opts)
	assets := http.Dir(assetsDir)

	return func(w http.ResponseWriter, r *http.Request) {
		// http.StripPrefix can leave the path empty.
		if r.URL.Path == "" || hasDotSegment(r.URL.Path) {
			http.NotFound(w, r)
			return
		}

		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = indexFile
		}

		// Only root-level files are served (no subdirectories).
		if !strings.Contains(name, "/") && serveAsset(w, r, assets, name) {
			return
		}

		if o.spaFallback && path.Ext(name) == "" && serveAsset(w, r, assets, indexFile) {
			return
		}

		http.NotFound(w, r)
	}
}

// hasDotSegment reports whether any segment of urlPath begins with a dot, which
// covers "." and ".." as well as dotfiles.
func hasDotSegment(urlPath string) bool {
	for segment := range strings.SplitSeq(urlPath, "/") {
		if strings.HasPrefix(segment, ".") {
			return true
		}
	}

	return false
}

// serveAsset serves the named file from assets, and reports whether there was
// one to serve. When it reports false it has written nothing.
//
// It uses http.ServeContent rather than http.FileServer because the latter
// redirects every request for index.html to its directory.
func serveAsset(w http.ResponseWriter, r *http.Request, assets http.Dir, name string) bool {
	file, err := assets.Open(name)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }() //nolint:errcheck // a file only read from has nothing to fail at

	info, err := file.Stat()
	if err != nil || info.IsDir() {
		return false
	}

	http.ServeContent(w, r, name, info.ModTime(), file)

	return true
}

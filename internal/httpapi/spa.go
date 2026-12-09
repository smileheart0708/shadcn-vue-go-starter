package httpapi

import (
	"bytes"
	"embed"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

type spaHandler struct {
	fsys fs.FS
}

type embeddedFrontend struct{ fs.FS }

// EmbeddedFrontend preserves the immutable origin of the files across fs.Sub.
func EmbeddedFrontend(assets embed.FS, dir string) (fs.FS, error) {
	sub, err := fs.Sub(assets, dir)
	if err != nil {
		return nil, err
	}
	return embeddedFrontend{sub}, nil
}

func newSPAHandler(fsys fs.FS) http.Handler {
	if fsys == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "frontend assets are unavailable", http.StatusServiceUnavailable)
		})
	}

	return &spaHandler{fsys: fsys}
}

func (h *spaHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NotFound(w, r)
		return
	}

	requestedPath := cleanFrontendPath(r.URL.Path)
	switch {
	case requestedPath == "" || requestedPath == ".":
		h.serveFrontendFile(w, r, "index.html")
	case h.fileExists(requestedPath):
		h.serveFrontendFile(w, r, requestedPath)
	case looksLikeStaticAsset(requestedPath):
		http.NotFound(w, r)
	default:
		h.serveFrontendFile(w, r, "index.html")
	}
}

func (h *spaHandler) serveFrontendFile(w http.ResponseWriter, r *http.Request, name string) {
	// Advertised on both branches, not just the gzip one: the response body depends on
	// Accept-Encoding either way, and the immutable header below makes shared caches willing
	// to store it. Without Vary here a cache can hand a gzip body to a client that never
	// asked for one.
	setVary(w.Header(), "Accept-Encoding")

	storedName := name
	if clientAcceptsGzip(r.Header.Get("Accept-Encoding")) && h.fileExists(name+".gz") {
		w.Header().Set("Content-Encoding", "gzip")
		storedName += ".gz"
	}
	h.serveFSContent(w, r, storedName, name)
}

// cacheControlFor is keyed on the logical path rather than the stored one, because the gzip
// branch resolves to `<name>.gz` while the URL the browser sees is still `<name>`.
//
// Vite fingerprints everything under assets/, so those bytes never change for a given URL and
// revalidating them is pure latency. Everything else keeps its name across deploys — pinning
// index.html would leave users on a shell that references asset hashes the server no longer
// serves, which is a blank page rather than a stale one.
func cacheControlFor(name string) string {
	if strings.HasPrefix(name, "assets/") {
		return "public, max-age=31536000, immutable"
	}
	return "no-cache"
}

func (h *spaHandler) fileExists(name string) bool {
	info, err := fs.Stat(h.fsys, name)
	return err == nil && !info.IsDir()
}

func (h *spaHandler) serveFSContent(w http.ResponseWriter, r *http.Request, storedName, originalName string) {
	var content io.ReadSeeker
	if assets, ok := h.fsys.(embeddedFrontend); ok {
		if file, err := assets.Open(storedName); err == nil {
			defer func() {
				if closeErr := file.Close(); closeErr != nil {
					slog.Warn("failed to close embedded frontend file", "file", storedName, "error", closeErr)
				}
			}()
			// embed.FS guarantees Seek for regular files. A directory is a failed read.
			if seeker, seekable := file.(io.ReadSeeker); seekable {
				content = seeker
			}
		}
	} else if data, err := fs.ReadFile(h.fsys, storedName); err == nil {
		// A filesystem read can fail after Open. Resolve it before committing headers.
		content = bytes.NewReader(data)
	}
	if content == nil {
		status := http.StatusNotFound
		if originalName == "index.html" {
			status = http.StatusServiceUnavailable
		}
		http.Error(w, http.StatusText(status), status)
		return
	}

	// Set only after the read succeeds: a 404 for a missing asset hash would otherwise be
	// cached for a year and outlive the deploy that restores it.
	w.Header().Set("Cache-Control", cacheControlFor(originalName))

	if contentType := mime.TypeByExtension(path.Ext(originalName)); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}

	http.ServeContent(w, r, originalName, time.Time{}, content)
}

func cleanFrontendPath(requestPath string) string {
	cleaned := path.Clean("/" + requestPath)
	return strings.TrimPrefix(cleaned, "/")
}

func looksLikeStaticAsset(name string) bool {
	return strings.Contains(path.Base(name), ".")
}

func clientAcceptsGzip(header string) bool {
	for part := range strings.SplitSeq(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		encoding, params, _ := strings.Cut(part, ";")
		encoding = strings.ToLower(strings.TrimSpace(encoding))
		if encoding != "gzip" && encoding != "*" {
			continue
		}

		if qualityValueAllowed(params) {
			return true
		}
	}
	return false
}

func qualityValueAllowed(params string) bool {
	params = strings.TrimSpace(params)
	if params == "" {
		return true
	}

	for param := range strings.SplitSeq(params, ";") {
		param = strings.TrimSpace(param)
		if param == "" {
			continue
		}

		key, value, ok := strings.Cut(param, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "q") {
			continue
		}

		quality, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil {
			return false
		}
		return quality > 0
	}

	return true
}

func setVary(header http.Header, value string) {
	if current := header.Values("Vary"); len(current) > 0 {
		for _, entry := range current {
			for item := range strings.SplitSeq(entry, ",") {
				if strings.EqualFold(strings.TrimSpace(item), value) {
					return
				}
			}
		}
	}
	header.Add("Vary", value)
}

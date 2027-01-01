package api

import (
	"crypto/sha256"
	"encoding/base64"
	"io/fs"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
)

// The documentation site (website/) is built for this path.
const manualPath = "/docs/latest/"

var scriptTag = regexp.MustCompile(`(?s)<script([^>]*)>(.*?)</script>`)

// manualCSP allows the scripts written into a page of the site by their hashes.
// The search of the site runs WebAssembly.
func manualCSP(page []byte) string {
	allowed := "script-src 'self' 'wasm-unsafe-eval'"
	for _, m := range scriptTag.FindAllSubmatch(page, -1) {
		if !strings.Contains(string(m[1]), "src=") {
			sum := sha256.Sum256(m[2])
			allowed += " 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
		}
	}
	return cspPolicy + "; " + allowed
}

func (s *server) hasManual() bool {
	if s.cfg.ManualDir == "" {
		return false
	}
	st, err := os.Stat(s.cfg.ManualDir + "/index.html")
	return err == nil && !st.IsDir()
}

func (s *server) handleManual(w http.ResponseWriter, r *http.Request) {
	if !s.hasManual() {
		http.Error(w, "the manual is not installed on this server (DOK3_MANUAL_DIR)", http.StatusNotFound)
		return
	}
	root, err := os.OpenRoot(s.cfg.ManualDir)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	files := root.FS()

	name := strings.TrimPrefix(path.Clean("/"+r.PathValue("path")), "/")
	if name == "" {
		name = "."
	}
	status := http.StatusOK
	st, err := fs.Stat(files, name)
	if err == nil && st.IsDir() {
		// Links within a page are relative to its directory.
		if name != "." && !strings.HasSuffix(r.URL.Path, "/") {
			http.Redirect(w, r, manualPath+name+"/", http.StatusFound)
			return
		}
		name = path.Join(name, "index.html")
		st, err = fs.Stat(files, name)
	}
	if err != nil || st.IsDir() {
		name, status = "404.html", http.StatusNotFound
	}
	if path.Ext(name) != ".html" {
		// The search runs in a worker, which follows the policy of its own file.
		w.Header().Set("Content-Security-Policy", manualCSP(nil))
		if strings.HasPrefix(name, "_astro/") { // names contain a hash
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		http.ServeFileFS(w, r, files, name)
		return
	}
	page, err := fs.ReadFile(files, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Security-Policy", manualCSP(page))
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(page)
}

// handleOldDocumentPage sends links to /docs/<document ID>, where the web UI
// showed documents before the manual took that place, to the new address.
func (s *server) handleOldDocumentPage(w http.ResponseWriter, r *http.Request) {
	to := manualPath
	if id := strings.TrimPrefix(r.URL.EscapedPath(), "/docs/"); r.URL.Path != "/docs" && id != "" && id != "latest" {
		to = "/documents/" + id
	}
	if r.URL.RawQuery != "" {
		to += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, to, http.StatusFound)
}

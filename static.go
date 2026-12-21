package frankenjhp

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// serveFile sends a static file, letting net/http handle Range, HEAD and
// If-Modified-Since. Templates never reach this path.
func (f *FrankenJHP) serveFile(w http.ResponseWriter, r *http.Request, name string) {
	file, err := os.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	// Explicit charset: ServeContent only infers the MIME type, and `.jhp`
	// assets (rare) or extensionless files would go out as octet-stream.
	if strings.HasSuffix(strings.ToLower(name), ".html") || strings.HasSuffix(strings.ToLower(name), ".htm") {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	}
	http.ServeContent(w, r, filepath.Base(name), info.ModTime(), file)
}

var (
	cssLinkPattern = regexp.MustCompile(`(?i)<link[^>]+href\s*=\s*["']([^"']+\.css(?:\?[^"']*)?)["']`)
	jsSrcPattern   = regexp.MustCompile(`(?i)<script[^>]+src\s*=\s*["']([^"']+\.js(?:\?[^"']*)?)["']`)
	// Only same-origin, path-absolute assets are worth a 103; anything else
	// (CDN, data:, protocol-relative) is either already cached or not ours.
	maxEarlyHints = 6
)

// discoverAssets extracts the CSS/JS references from rendered HTML and turns
// them into Link headers, which is what a 103 Early Hints response carries.
func discoverAssets(body []byte) []string {
	seen := map[string]bool{}
	var links []string

	add := func(match []string, as string) {
		if len(links) >= maxEarlyHints {
			return
		}
		href := strings.TrimSpace(match[1])
		if href == "" || seen[href] {
			return
		}
		if !strings.HasPrefix(href, "/") || strings.HasPrefix(href, "//") {
			return
		}
		seen[href] = true
		links = append(links, "<"+href+">; rel=preload; as="+as)
	}

	for _, match := range cssLinkPattern.FindAllStringSubmatch(string(body), maxEarlyHints) {
		add(match, "style")
	}
	for _, match := range jsSrcPattern.FindAllStringSubmatch(string(body), maxEarlyHints) {
		add(match, "script")
	}
	return links
}

type fileStamp struct {
	mod  time.Time
	size int64
}

// scanTree records the templates (and ini files) under root so the watcher can
// notice edits. Static assets are ignored: they cannot change behaviour.
func scanTree(root string) map[string]fileStamp {
	stamps := map[string]fileStamp{}
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			name := entry.Name()
			if name == "node_modules" || name == ".git" || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".jhp" && ext != ".ini" && ext != ".html" {
			return nil
		}
		info, statErr := entry.Info()
		if statErr != nil {
			return nil
		}
		stamps[path] = fileStamp{mod: info.ModTime(), size: info.Size()}
		return nil
	})
	return stamps
}

func equalTree(a, b map[string]fileStamp) bool {
	if len(a) != len(b) {
		return false
	}
	for name, stamp := range a {
		other, ok := b[name]
		if !ok || !other.mod.Equal(stamp.mod) || other.size != stamp.size {
			return false
		}
	}
	return true
}

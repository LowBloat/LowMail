package desktop

import (
	"crypto/sha256"
	"encoding/base64"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/LowBloat/LowMail/internal/webui"
)

// pagePolicy is the Content-Security-Policy of the page. Messages are shown in
// frames without scripts and may load images from the web, when the user lets
// them; the page reaches the app at its own origin. The scripts inside the
// page (the theme, set before the first paint) are allowed by their hashes.
func pagePolicy(files fs.FS) string {
	index, err := fs.ReadFile(files, "index.html")
	if err != nil {
		slog.Error("this build has no interface: run bun run build, then build again")
	}
	hashes := ""
	for _, script := range inlineScripts(string(index)) {
		// As the browser reads it.
		digest := sha256.Sum256([]byte(strings.ReplaceAll(script, "\r\n", "\n")))
		hashes += " 'sha256-" + base64.StdEncoding.EncodeToString(digest[:]) + "'"
	}
	return "default-src 'self'; script-src 'self'" + hashes + "; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob: https: http:; font-src 'self' data:; connect-src 'self'; " +
		"frame-src 'self' blob: data:; object-src 'none'; base-uri 'self'; form-action 'none'"
}

func inlineScripts(html string) (scripts []string) {
	for {
		_, rest, ok := strings.Cut(html, "<script")
		if !ok {
			return scripts
		}
		tag, rest, _ := strings.Cut(rest, ">")
		script, rest, ok := strings.Cut(rest, "</script>")
		if !ok {
			return scripts
		}
		if !strings.Contains(tag, "src=") {
			scripts = append(scripts, script)
		}
		html = rest
	}
}

// assets serves the interface to the window.
func assets(policy string) http.Handler {
	files := application.AssetFileServerFS(webui.Files())
	if fromDevServer() {
		return files // Vite needs scripts in the page and a WebSocket.
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", policy)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		files.ServeHTTP(w, r)
	})
}

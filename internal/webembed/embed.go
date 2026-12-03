package webembed

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed all:dist
var distFS embed.FS

const devFallbackHTML = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>Vernier Console (Dev)</title>
  <style>
    body { font-family: ui-sans-serif, system-ui, -apple-system, sans-serif; margin: 0; padding: 3rem 1.5rem; background: #0f1115; color: #e6e8ec; }
    .card { max-width: 560px; margin: 0 auto; padding: 1.75rem 2rem; border-radius: 14px; background: #181b22; border: 1px solid #282d38; }
    h1 { margin: 0 0 0.75rem; font-size: 1.25rem; }
    p { margin: 0.5rem 0; line-height: 1.6; color: #aeb4c0; }
    code { background: #111318; padding: 0.15rem 0.4rem; border-radius: 6px; color: #8ab4f8; }
  </style>
</head>
<body>
  <div class="card">
    <h1>Vernier Frontend Bundle Not Embedded</h1>
    <p>The embedded <code>internal/webembed/dist/index.html</code> artifact was not found.</p>
    <p>In development, run the Vite dev server or execute <code>make build-web</code> to build and embed the console assets.</p>
  </div>
</body>
</html>
`

// SPAHandler returns an http.Handler serving embedded frontend static files with SPA index.html fallback.
func SPAHandler() http.Handler {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return SPAHandlerFromFS(nil)
	}
	return SPAHandlerFromFS(sub)
}

// SPAHandlerFromFS constructs an SPA handler backed by an arbitrary fs.FS (useful for testing).
func SPAHandlerFromFS(staticFS fs.FS) http.Handler {
	var fileServer http.Handler
	if staticFS != nil {
		fileServer = http.FileServer(http.FS(staticFS))
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isReservedAPIPath(r.URL.Path) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","message":"endpoint not found"}`))
			return
		}

		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		cleaned := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")

		if staticFS != nil && cleaned != "" && cleaned != "." && cleaned != ".gitkeep" {
			if info, err := fs.Stat(staticFS, cleaned); err == nil && !info.IsDir() {
				if strings.HasPrefix(cleaned, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				fileServer.ServeHTTP(w, r)
				return
			}
		}

		if staticFS != nil {
			if indexBytes, err := fs.ReadFile(staticFS, "index.html"); err == nil {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Cache-Control", "no-cache")
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = w.Write(indexBytes)
				}
				return
			}
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte(devFallbackHTML))
		}
	})
}

func isReservedAPIPath(p string) bool {
	return p == "/api" || strings.HasPrefix(p, "/api/") ||
		p == "/v1" || strings.HasPrefix(p, "/v1/") ||
		p == "/v1beta" || strings.HasPrefix(p, "/v1beta/")
}

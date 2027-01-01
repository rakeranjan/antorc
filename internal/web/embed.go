package web

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed index.html app.css app.js agents.html agents.js docs.html docs.js markdown.js antorc-logo.jpg
var assets embed.FS

// Handler serves the embedded Phase 5 live 3-zone UI and assets.
func Handler() http.Handler {
	sub, err := fs.Sub(assets, ".")
	if err != nil {
		return http.FileServer(http.FS(assets))
	}
	return http.FileServer(http.FS(sub))
}

// AgentsHandler serves the dedicated Agents Observatory page (/agents).
func AgentsHandler() http.HandlerFunc {
	return serveEmbeddedHTML("agents.html", "agents page not found")
}

// DocsHandler serves the dedicated Docs & Progress page (/docs).
func DocsHandler() http.HandlerFunc {
	return serveEmbeddedHTML("docs.html", "docs page not found")
}

func serveEmbeddedHTML(filename, notFoundMsg string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := assets.ReadFile(filename)
		if err != nil {
			http.Error(w, notFoundMsg, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	}
}

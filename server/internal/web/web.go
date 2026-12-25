package web

import (
	"embed"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/JsonSong89/remote-mcp-hub/server/internal/hub"
)

//go:embed static/index.html
var staticFS embed.FS

// Handler serves the read-only public dashboard, redacted /api/clients, and /healthz.
type Handler struct {
	hub        *hub.Hub
	publicURL  string
	trustProxy bool
	indexHTML  []byte
}

// New creates a Web UI handler.
func New(h *hub.Hub, publicURL string, trustProxy bool) *Handler {
	htmlBytes, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		panic("embedded index.html missing: " + err.Error())
	}
	return &Handler{
		hub:        h,
		publicURL:  strings.TrimRight(strings.TrimSpace(publicURL), "/"),
		trustProxy: trustProxy,
		indexHTML:  htmlBytes,
	}
}

// RegisterRoutes mounts the Web UI and read-only public API endpoints onto mux.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", h.handleIndex)
	mux.HandleFunc("GET /api/clients", h.handleClients)
	mux.HandleFunc("GET /healthz", h.handleHealthz)
}

func (h *Handler) handleIndex(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(h.indexHTML)
}

func (h *Handler) handleClients(w http.ResponseWriter, r *http.Request) {
	clients := h.hub.ListPublicClients()
	resp := map[string]any{
		"server_url":     h.resolvePublicURL(r),
		"server_version": hub.ServerVersion,
		"online_count":   len(clients),
		"clients":        clients,
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = json.NewEncoder(w).Encode(resp)
}

func (h *Handler) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":         "ok",
		"online_clients": h.hub.Count(),
	})
}

func (h *Handler) resolvePublicURL(r *http.Request) string {
	if h.publicURL != "" {
		return h.publicURL
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	host := r.Host
	if h.trustProxy {
		if proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); proto != "" {
			if first, _, ok := strings.Cut(proto, ","); ok {
				scheme = strings.TrimSpace(first)
			} else {
				scheme = proto
			}
		}
		if fh := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); fh != "" {
			if first, _, ok := strings.Cut(fh, ","); ok {
				host = strings.TrimSpace(first)
			} else {
				host = fh
			}
		}
	}
	if host == "" {
		return "http://localhost:8080"
	}
	return scheme + "://" + host
}

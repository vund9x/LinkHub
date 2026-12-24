// Package server cung cấp HTTP API và giao diện cho LinkHub.
package server

import (
	"fmt"
	"net/http"
	"sync"
	"time"

	"linkhub/internal/store"
	"linkhub/internal/webui"
)

// Server gắn kết kho dữ liệu và HTTP client dùng chung.
type Server struct {
	store  *store.Store
	client *http.Client

	weatherMu    sync.Mutex
	weatherCache map[string]weatherCacheEntry

	faviconMu     sync.Mutex
	faviconCache  map[string]faviconEntry
	faviconClient *http.Client
}

func New(st *store.Store) *Server {
	return &Server{
		store: st,
		client: &http.Client{
			Timeout: 6 * time.Second,
		},
		weatherCache:  make(map[string]weatherCacheEntry),
		faviconCache:  make(map[string]faviconEntry),
		faviconClient: newFaviconClient(),
	}
}

// Handler trả về toàn bộ route API, tài nguyên tĩnh và trang chính.
func (s *Server) Handler() (http.Handler, error) {
	indexHTML, err := webui.Index()
	if err != nil {
		return nil, fmt.Errorf("nạp index.html: %w", err)
	}
	staticFS, err := webui.Static()
	if err != nil {
		return nil, fmt.Errorf("nạp tài nguyên tĩnh: %w", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/links", s.handleList)
	mux.HandleFunc("POST /api/links", s.handleCreate)
	mux.HandleFunc("PUT /api/links/{id}", s.handleUpdate)
	mux.HandleFunc("DELETE /api/links/{id}", s.handleDelete)
	mux.HandleFunc("POST /api/links/{id}/visit", s.handleVisit)
	mux.HandleFunc("GET /api/categories", s.handleListCategories)
	mux.HandleFunc("POST /api/categories", s.handleCreateCategory)
	mux.HandleFunc("PUT /api/categories/{id}", s.handleUpdateCategory)
	mux.HandleFunc("DELETE /api/categories/{id}", s.handleDeleteCategory)
	mux.HandleFunc("POST /api/reorder", s.handleReorder)
	mux.HandleFunc("GET /api/export", s.handleExport)
	mux.HandleFunc("POST /api/import", s.handleImport)
	mux.HandleFunc("GET /api/metadata", s.handleMetadata)
	mux.HandleFunc("GET /api/favicon", s.handleFavicon)
	mux.HandleFunc("POST /api/check", s.handleCheck)
	mux.HandleFunc("GET /api/settings", s.handleGetSettings)
	mux.HandleFunc("PUT /api/settings", s.handleUpdateSettings)
	mux.HandleFunc("GET /api/weather", s.handleWeather)
	mux.HandleFunc("GET /api/weather/search", s.handleWeatherSearch)

	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(staticFS)))
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(indexHTML)
	})

	return recoverer(logger(mux)), nil
}

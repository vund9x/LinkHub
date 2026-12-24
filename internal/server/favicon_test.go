package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

var testPNG = []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R'}

func newFaviconTestServer() *Server {
	return &Server{
		client:        &http.Client{Timeout: 3 * time.Second},
		faviconClient: newFaviconClient(),
		faviconCache:  make(map[string]faviconEntry),
	}
}

func fetchFaviconURL(t *testing.T, s *Server, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/favicon?url="+url.QueryEscape(target), nil)
	rec := httptest.NewRecorder()
	s.handleFavicon(rec, req)
	return rec
}

func TestHandleFaviconFromLinkTag(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<html><head><base href="/app/"><link rel="shortcut icon" href="assets/icon.png"></head></html>`))
		case "/app/assets/icon.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(testPNG)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	rec := fetchFaviconURL(t, newFaviconTestServer(), upstream.URL+"/page")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("content-type = %q, want image/png", ct)
	}
	if !bytes.Equal(rec.Body.Bytes(), testPNG) {
		t.Fatalf("body = %v, want %v", rec.Body.Bytes(), testPNG)
	}
}

func TestHandleFaviconFallbackToIco(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<html><head><title>Login</title></head></html>`))
		case "/favicon.ico":
			w.Header().Set("Content-Type", "image/x-icon")
			w.Write([]byte{0x00, 0x00, 0x01, 0x00, 0x01, 0x00})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	rec := fetchFaviconURL(t, newFaviconTestServer(), upstream.URL+"/login")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/x-icon" {
		t.Fatalf("content-type = %q, want image/x-icon", ct)
	}
}

func TestHandleFaviconRejectsNonImage(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<html><head><link rel="icon" href="/not-image"></head></html>`))
		case "/not-image":
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte(`<html>not an image</html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	rec := fetchFaviconURL(t, newFaviconTestServer(), upstream.URL+"/page")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestHandleFaviconDataURI(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><head><link rel="icon" href="data:image/svg+xml,%3Csvg%20xmlns%3D%22http%3A%2F%2Fwww.w3.org%2F2000%2Fsvg%22%3E%3C%2Fsvg%3E"></head></html>`))
	}))
	defer upstream.Close()

	rec := fetchFaviconURL(t, newFaviconTestServer(), upstream.URL+"/management.html")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/svg+xml" {
		t.Fatalf("content-type = %q, want image/svg+xml", ct)
	}
}

func TestHandleFaviconSelfSignedTLS(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<html><head><title>Cockpit</title></head></html>`))
		case "/favicon.ico":
			w.Write(testPNG)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	rec := fetchFaviconURL(t, newFaviconTestServer(), upstream.URL)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("content-type = %q, want image/png", ct)
	}
}

func TestHandleFaviconInvalidURL(t *testing.T) {
	rec := fetchFaviconURL(t, newFaviconTestServer(), "ftp://example.com/file")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

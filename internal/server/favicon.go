package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	maxFaviconBytes   = 1 << 20
	maxFaviconPage    = 512 << 10
	faviconTTL        = 24 * time.Hour
	faviconFailureTTL = 30 * time.Minute
	faviconCacheLimit = 256
)

var (
	linkTagRe = regexp.MustCompile(`(?is)<link\b[^>]*>`)
	baseTagRe = regexp.MustCompile(`(?is)<base\b[^>]*>`)
	attrRe    = regexp.MustCompile(`(?is)([a-z][a-z0-9:-]*)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'<>]+))`)
)

type faviconEntry struct {
	data        []byte
	contentType string
	at          time.Time
	ok          bool
}

// newFaviconClient chấp nhận chứng chỉ tự ký để lấy favicon từ các dịch vụ LAN qua HTTPS.
func newFaviconClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // #nosec G402
	return &http.Client{Timeout: 6 * time.Second, Transport: transport}
}

func (s *Server) faviconHTTPClient() *http.Client {
	if s.faviconClient != nil {
		return s.faviconClient
	}
	return s.client
}

func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	normalized, err := normalizeURL(r.URL.Query().Get("url"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	entry, found := s.cachedFavicon(normalized)
	if !found {
		entry = s.fetchFavicon(r.Context(), normalized)
		s.storeFavicon(normalized, entry)
	}
	if !entry.ok {
		http.Error(w, "Không tìm thấy biểu tượng", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", entry.contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(entry.data); err != nil {
		// Client đã đóng kết nối, không cần xử lý thêm.
		return
	}
}

func (s *Server) cachedFavicon(key string) (faviconEntry, bool) {
	s.faviconMu.Lock()
	defer s.faviconMu.Unlock()

	entry, ok := s.faviconCache[key]
	if !ok {
		return faviconEntry{}, false
	}
	ttl := faviconTTL
	if !entry.ok {
		ttl = faviconFailureTTL
	}
	if time.Since(entry.at) > ttl {
		return faviconEntry{}, false
	}
	return entry, true
}

func (s *Server) storeFavicon(key string, entry faviconEntry) {
	s.faviconMu.Lock()
	defer s.faviconMu.Unlock()

	if len(s.faviconCache) >= faviconCacheLimit {
		for k, v := range s.faviconCache {
			if time.Since(v.at) > faviconTTL {
				delete(s.faviconCache, k)
			}
		}
		if len(s.faviconCache) >= faviconCacheLimit {
			s.faviconCache = make(map[string]faviconEntry)
		}
	}
	s.faviconCache[key] = entry
}

// fetchFavicon thử lấy icon khai báo trong HTML trước, sau đó mới dự phòng /favicon.ico.
func (s *Server) fetchFavicon(parent context.Context, pageURL string) faviconEntry {
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()

	u, err := url.Parse(pageURL)
	if err != nil {
		return faviconEntry{at: time.Now()}
	}

	if page, ok := s.fetchHTML(ctx, pageURL); ok {
		if iconURL := findIconURL(page, u); iconURL != "" {
			var data []byte
			var ct string
			var err error
			if strings.HasPrefix(strings.ToLower(iconURL), "data:") {
				data, ct, err = decodeDataURI(iconURL)
			} else {
				data, ct, err = s.fetchImage(ctx, iconURL, pageURL)
			}
			if err == nil {
				return faviconEntry{data: data, contentType: ct, at: time.Now(), ok: true}
			}
		}
	}

	fallback := *u
	fallback.Path = "/favicon.ico"
	fallback.RawPath = ""
	fallback.RawQuery = ""
	fallback.Fragment = ""
	if data, ct, err := s.fetchImage(ctx, fallback.String(), pageURL); err == nil {
		return faviconEntry{data: data, contentType: ct, at: time.Now(), ok: true}
	}

	return faviconEntry{at: time.Now()}
}

func (s *Server) fetchHTML(ctx context.Context, target string) ([]byte, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; LinkHub/1.0)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")

	resp, err := s.faviconHTTPClient().Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFaviconPage))
	if err != nil && len(body) == 0 {
		return nil, false
	}
	return body, true
}

func (s *Server) fetchImage(ctx context.Context, target, referer string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; LinkHub/1.0)")
	req.Header.Set("Accept", "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8")
	if referer != "" {
		req.Header.Set("Referer", referer)
	}

	resp, err := s.faviconHTTPClient().Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", errors.New("không tải được biểu tượng")
	}
	if resp.ContentLength > maxFaviconBytes {
		return nil, "", errors.New("biểu tượng quá lớn")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFaviconBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) == 0 || len(data) > maxFaviconBytes {
		return nil, "", errors.New("biểu tượng không hợp lệ")
	}
	ct, ok := imageContentType(data)
	if !ok {
		return nil, "", errors.New("tệp tải về không phải ảnh")
	}
	return data, ct, nil
}

func imageContentType(data []byte) (string, bool) {
	// Ưu tiên nhận dạng nội dung thực tế, không tin Content-Type do upstream khai báo.
	if sniffed := strings.ToLower(strings.TrimSpace(strings.SplitN(http.DetectContentType(data), ";", 2)[0])); isSafeImageType(sniffed) {
		return sniffed, true
	}
	if len(data) >= 4 && data[0] == 0 && data[1] == 0 && (data[2] == 1 || data[2] == 2) && data[3] == 0 {
		return "image/x-icon", true
	}
	if looksLikeSVG(data) {
		return "image/svg+xml", true
	}
	if looksLikeAVIF(data) {
		return "image/avif", true
	}
	return "", false
}

func looksLikeAVIF(data []byte) bool {
	if len(data) < 12 || string(data[4:8]) != "ftyp" {
		return false
	}
	head := data[8:min(len(data), 32)]
	return bytes.Contains(head, []byte("avif")) || bytes.Contains(head, []byte("avis"))
}

func isSafeImageType(ct string) bool {
	switch ct {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/avif",
		"image/bmp", "image/x-icon", "image/vnd.microsoft.icon", "image/svg+xml":
		return true
	}
	return false
}

func looksLikeSVG(data []byte) bool {
	head := bytes.ToLower(bytes.TrimSpace(data[:min(len(data), 1024)]))
	return bytes.HasPrefix(head, []byte("<svg")) ||
		(bytes.HasPrefix(head, []byte("<?xml")) && bytes.Contains(head, []byte("<svg")))
}

func findIconURL(page []byte, pageURL *url.URL) string {
	text := string(page)
	base := pageURL
	if m := baseTagRe.FindString(text); m != "" {
		if href := strings.TrimSpace(parseAttrs(m)["href"]); href != "" {
			if ref, err := url.Parse(href); err == nil {
				base = pageURL.ResolveReference(ref)
			}
		}
	}

	best := ""
	bestScore := 10
	for _, tag := range linkTagRe.FindAllString(text, -1) {
		attrs := parseAttrs(tag)
		rel := strings.ToLower(strings.TrimSpace(attrs["rel"]))
		href := strings.TrimSpace(attrs["href"])
		if rel == "" || href == "" {
			continue
		}

		score := -1
		tokens := strings.Fields(rel)
		hasIcon := false
		for _, tok := range tokens {
			if tok == "icon" {
				hasIcon = true
				break
			}
		}
		switch {
		case hasIcon && len(tokens) == 1:
			score = 0
		case hasIcon:
			score = 1
		case strings.HasPrefix(rel, "apple-touch-icon"):
			score = 2
		}
		if score < 0 || score >= bestScore {
			continue
		}

		if strings.HasPrefix(strings.ToLower(href), "data:") {
			best = href
			bestScore = score
			continue
		}
		ref, err := url.Parse(href)
		if err != nil {
			continue
		}
		resolved := base.ResolveReference(ref)
		if resolved.Scheme != "http" && resolved.Scheme != "https" {
			continue
		}
		best = resolved.String()
		bestScore = score
	}
	return best
}

func parseAttrs(tag string) map[string]string {
	attrs := make(map[string]string)
	for _, m := range attrRe.FindAllStringSubmatch(tag, -1) {
		key := strings.ToLower(m[1])
		val := m[2]
		if val == "" {
			val = m[3]
		}
		if val == "" {
			val = m[4]
		}
		attrs[key] = html.UnescapeString(val)
	}
	return attrs
}

func decodeDataURI(raw string) ([]byte, string, error) {
	if !strings.HasPrefix(strings.ToLower(raw), "data:") {
		return nil, "", errors.New("không phải data URI")
	}
	rest := raw[len("data:"):]
	comma := strings.IndexByte(rest, ',')
	if comma < 0 {
		return nil, "", errors.New("data URI không hợp lệ")
	}
	meta := rest[:comma]
	payload := rest[comma+1:]

	isBase64 := strings.HasSuffix(strings.ToLower(meta), ";base64")
	var data []byte
	if isBase64 {
		decoded, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			return nil, "", err
		}
		data = decoded
	} else {
		decoded, err := url.PathUnescape(payload)
		if err != nil {
			decoded = payload
		}
		data = []byte(decoded)
	}
	if len(data) == 0 || len(data) > maxFaviconBytes {
		return nil, "", errors.New("biểu tượng không hợp lệ")
	}
	ct, ok := imageContentType(data)
	if !ok {
		return nil, "", errors.New("data URI không chứa ảnh")
	}
	return data, ct, nil
}

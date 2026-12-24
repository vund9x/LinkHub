package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"linkhub/internal/link"
)

const (
	geocodeEndpoint  = "https://geocoding-api.open-meteo.com/v1/search"
	forecastEndpoint = "https://api.open-meteo.com/v1/forecast"
	weatherTTL       = 10 * time.Minute
)

type weatherCacheEntry struct {
	report weatherReport
	at     time.Time
}

type weatherReport struct {
	Location   string         `json:"location"`
	Timezone   string         `json:"timezone"`
	ObservedAt string         `json:"observedAt"`
	Current    weatherCurrent `json:"current"`
	Day        weatherDay     `json:"day"`
}

type weatherCurrent struct {
	Temp     float64 `json:"temp"`
	Feels    float64 `json:"feels"`
	Humidity int     `json:"humidity"`
	Wind     float64 `json:"wind"`
	Code     int     `json:"code"`
	IsDay    bool    `json:"isDay"`
}

type weatherDay struct {
	Max float64 `json:"max"`
	Min float64 `json:"min"`
}

type geocodeResult struct {
	Name      string  `json:"name"`
	Label     string  `json:"label"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Country   string  `json:"country,omitempty"`
	Admin     string  `json:"admin,omitempty"`
	Timezone  string  `json:"timezone,omitempty"`
}

type forecastResponse struct {
	Timezone string `json:"timezone"`
	Current  struct {
		Time        string  `json:"time"`
		Temperature float64 `json:"temperature_2m"`
		Feels       float64 `json:"apparent_temperature"`
		Humidity    int     `json:"relative_humidity_2m"`
		IsDay       int     `json:"is_day"`
		Code        int     `json:"weather_code"`
		Wind        float64 `json:"wind_speed_10m"`
	} `json:"current"`
	Daily struct {
		Max []float64 `json:"temperature_2m_max"`
		Min []float64 `json:"temperature_2m_min"`
	} `json:"daily"`
}

type geocodeResponse struct {
	Results []struct {
		Name      string  `json:"name"`
		Latitude  float64 `json:"latitude"`
		Longitude float64 `json:"longitude"`
		Country   string  `json:"country"`
		Admin1    string  `json:"admin1"`
		Timezone  string  `json:"timezone"`
	} `json:"results"`
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.store.Settings())
}

type settingsInput struct {
	Weather weatherSettingsInput `json:"weather"`
}

type weatherSettingsInput struct {
	Enabled   bool    `json:"enabled"`
	Location  string  `json:"location"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

func (in *weatherSettingsInput) validate() error {
	in.Location = truncate(strings.TrimSpace(in.Location), 120)
	if math.IsNaN(in.Latitude) || math.IsInf(in.Latitude, 0) || in.Latitude < -90 || in.Latitude > 90 {
		return errors.New("Vĩ độ không hợp lệ")
	}
	if math.IsNaN(in.Longitude) || math.IsInf(in.Longitude, 0) || in.Longitude < -180 || in.Longitude > 180 {
		return errors.New("Kinh độ không hợp lệ")
	}
	if in.Enabled && in.Location == "" {
		return errors.New("Hãy chọn vị trí trước khi bật thời tiết")
	}
	if in.Location == "" {
		in.Latitude = 0
		in.Longitude = 0
	}
	return nil
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var in settingsInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := in.Weather.validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	next := s.store.Settings()
	next.Weather = link.WeatherSettings{
		Enabled:   in.Weather.Enabled,
		Location:  in.Weather.Location,
		Latitude:  in.Weather.Latitude,
		Longitude: in.Weather.Longitude,
	}
	saved, err := s.store.UpdateSettings(next)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Không thể lưu cài đặt")
		return
	}
	s.clearWeatherCache()
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) clearWeatherCache() {
	s.weatherMu.Lock()
	s.weatherCache = make(map[string]weatherCacheEntry)
	s.weatherMu.Unlock()
}

func (s *Server) handleWeatherSearch(w http.ResponseWriter, r *http.Request) {
	q := truncate(strings.TrimSpace(r.URL.Query().Get("q")), 80)
	if utf8.RuneCountInString(q) < 2 {
		writeJSON(w, http.StatusOK, []geocodeResult{})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()

	params := url.Values{}
	params.Set("name", q)
	params.Set("count", "6")
	params.Set("language", "vi")
	params.Set("format", "json")

	var body geocodeResponse
	if err := s.getUpstreamJSON(ctx, geocodeEndpoint, params, &body); err != nil {
		writeError(w, http.StatusBadGateway, "Không thể tìm vị trí")
		return
	}

	results := make([]geocodeResult, 0, len(body.Results))
	for _, it := range body.Results {
		label := it.Name
		if it.Admin1 != "" && it.Admin1 != it.Name {
			label += ", " + it.Admin1
		}
		if it.Country != "" {
			label += ", " + it.Country
		}
		results = append(results, geocodeResult{
			Name:      it.Name,
			Label:     label,
			Latitude:  it.Latitude,
			Longitude: it.Longitude,
			Country:   it.Country,
			Admin:     it.Admin1,
			Timezone:  it.Timezone,
		})
	}
	writeJSON(w, http.StatusOK, results)
}

func (s *Server) handleWeather(w http.ResponseWriter, r *http.Request) {
	cfg := s.store.Settings().Weather
	if !cfg.Enabled || cfg.Location == "" {
		writeError(w, http.StatusNotFound, "Chưa cấu hình vị trí thời tiết")
		return
	}

	key := fmt.Sprintf("%.4f,%.4f", cfg.Latitude, cfg.Longitude)
	s.weatherMu.Lock()
	entry, ok := s.weatherCache[key]
	s.weatherMu.Unlock()
	if ok && time.Since(entry.at) < weatherTTL {
		writeJSON(w, http.StatusOK, entry.report)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()

	params := url.Values{}
	params.Set("latitude", strconv.FormatFloat(cfg.Latitude, 'f', 4, 64))
	params.Set("longitude", strconv.FormatFloat(cfg.Longitude, 'f', 4, 64))
	params.Set("current", "temperature_2m,relative_humidity_2m,apparent_temperature,is_day,weather_code,wind_speed_10m")
	params.Set("daily", "temperature_2m_max,temperature_2m_min")
	params.Set("timezone", "auto")
	params.Set("forecast_days", "1")

	var fc forecastResponse
	if err := s.getUpstreamJSON(ctx, forecastEndpoint, params, &fc); err != nil {
		writeError(w, http.StatusBadGateway, "Không thể lấy dữ liệu thời tiết")
		return
	}

	report := weatherReport{
		Location:   cfg.Location,
		Timezone:   fc.Timezone,
		ObservedAt: fc.Current.Time,
		Current: weatherCurrent{
			Temp:     round1(fc.Current.Temperature),
			Feels:    round1(fc.Current.Feels),
			Humidity: fc.Current.Humidity,
			Wind:     round1(fc.Current.Wind),
			Code:     fc.Current.Code,
			IsDay:    fc.Current.IsDay == 1,
		},
	}
	if len(fc.Daily.Max) > 0 {
		report.Day.Max = round1(fc.Daily.Max[0])
	}
	if len(fc.Daily.Min) > 0 {
		report.Day.Min = round1(fc.Daily.Min[0])
	}

	s.weatherMu.Lock()
	s.weatherCache[key] = weatherCacheEntry{report: report, at: time.Now()}
	s.weatherMu.Unlock()

	writeJSON(w, http.StatusOK, report)
}

func (s *Server) getUpstreamJSON(ctx context.Context, endpoint string, params url.Values, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "LinkHub/1.0")

	resp, err := s.client.Do(req)
	if err != nil {
		log.Printf("Gọi upstream thất bại (%s): %v", endpoint, err)
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Printf("Upstream trả về %d (%s)", resp.StatusCode, endpoint)
		return fmt.Errorf("dịch vụ thời tiết trả về %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(dst)
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

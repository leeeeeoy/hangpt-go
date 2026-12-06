package main

import (
	"crypto/rand"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

const recentRequestLimit = 200

type requestEntry struct {
	Time       time.Time `json:"time"`
	ID         string    `json:"request_id"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Status     int       `json:"status"`
	DurationMS float64   `json:"duration_ms"`
}

type recentRequests struct {
	mu      sync.Mutex
	entries [recentRequestLimit]requestEntry
	next    int
	count   int
}

func (r *recentRequests) append(entry requestEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries[r.next] = entry
	r.next = (r.next + 1) % recentRequestLimit
	r.count = min(r.count+1, recentRequestLimit)
}

func (r *recentRequests) snapshot() []requestEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	entries := make([]requestEntry, r.count)
	for i := range entries {
		index := (r.next - 1 - i + recentRequestLimit) % recentRequestLimit
		entries[i] = r.entries[index]
	}
	return entries
}

func logRequests(next http.Handler, logger *slog.Logger, recent *recentRequests) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		id := rand.Text()
		w.Header().Set("X-Request-ID", id)
		response := &requestLogWriter{ResponseWriter: w}
		next.ServeHTTP(response, r)

		status := response.status
		if status == 0 {
			status = http.StatusOK
		}
		if r.Pattern == "GET /healthz" && status == http.StatusOK {
			return
		}
		completed := time.Now()
		entry := requestEntry{
			Time:       completed.UTC(),
			ID:         id,
			Method:     r.Method,
			Path:       logPath(r.Pattern),
			Status:     status,
			DurationMS: float64(completed.Sub(started).Microseconds()) / 1000,
		}
		recent.append(entry)
		logger.InfoContext(r.Context(), "http request",
			"request_id", entry.ID,
			"method", entry.Method,
			"path", entry.Path,
			"status", entry.Status,
			"duration_ms", entry.DurationMS,
		)
	})
}

func logPath(pattern string) string {
	if pattern == "" {
		return "unmatched"
	}
	if _, path, ok := strings.Cut(pattern, " "); ok {
		pattern = path
	}
	return strings.TrimSuffix(pattern, "{$}")
}

type requestLogWriter struct {
	http.ResponseWriter
	status int
}

func (w *requestLogWriter) WriteHeader(status int) {
	if w.status == 0 && (status >= 200 || status == http.StatusSwitchingProtocols) {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *requestLogWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(body)
}

func (w *requestLogWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

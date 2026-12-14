package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRequestLogs(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		if _, err := io.WriteString(w, "ok"); err != nil {
			t.Fatal(err)
		}
	})
	mux.HandleFunc("POST /auth/login", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("fail") {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		if _, err := io.WriteString(w, "ok"); err != nil {
			t.Fatal(err)
		}
	})

	for _, tc := range []struct {
		method string
		target string
		path   string
		status int
	}{
		{http.MethodGet, "/", "/", http.StatusOK},
		{http.MethodPost, "/auth/login?q=secret-marker", "/auth/login", http.StatusUnauthorized},
		{http.MethodGet, "/secret-marker", "unmatched", http.StatusNotFound},
		{http.MethodGet, "/healthz?fail=secret-marker", "/healthz", http.StatusServiceUnavailable},
		{http.MethodGet, "/healthz", "", http.StatusOK},
	} {
		t.Run(tc.target, func(t *testing.T) {
			var logs bytes.Buffer
			handler := logRequests(mux, slog.New(slog.NewJSONHandler(&logs, nil)), new(recentRequests))(mux)
			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.target, strings.NewReader("secret-marker"))
			req.Header.Set("Authorization", "Bearer secret-marker")
			req.Header.Set("X-Request-ID", "client-id")
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)

			id := res.Header().Get("X-Request-ID")
			if res.Code != tc.status || id == "" || id == "client-id" {
				t.Fatalf("got status %d and unexpected request ID %q", res.Code, id)
			}
			if tc.path == "" {
				if logs.Len() != 0 {
					t.Fatal("healthy probe generated a log")
				}
				return
			}
			if strings.Contains(logs.String(), "secret-marker") {
				t.Fatal("sensitive request data appeared in the log")
			}
			var entry struct {
				ID         string   `json:"request_id"`
				Method     string   `json:"method"`
				Path       string   `json:"path"`
				Status     int      `json:"status"`
				DurationMS *float64 `json:"duration_ms"`
			}
			if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
				t.Fatal(err)
			}
			if entry.ID != id || entry.Method != tc.method || entry.Path != tc.path || entry.Status != tc.status ||
				entry.DurationMS == nil ||
				*entry.DurationMS < 0 {
				t.Fatalf("unexpected log: %s", logs.String())
			}
		})
	}
}

func TestRequestLogContextOutcome(t *testing.T) {
	for _, tc := range []struct {
		name                string
		ctxError            error
		written, httpStatus int
		logStatus           int
		logContextError     string
	}{
		{"no explicit response", nil, 0, 200, 200, ""},
		{"canceled before response", context.Canceled, 0, 200, 499, "canceled"},
		{"deadline before response", context.DeadlineExceeded, 0, 503, 503, "deadline_exceeded"},
		{"DB timeout with active request", nil, 503, 503, 503, ""},
		{"canceled after writing status", context.Canceled, 201, 201, 201, "canceled"},
		{"deadline with committed status", context.DeadlineExceeded, 403, 403, 403, "deadline_exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if errors.Is(tc.ctxError, context.DeadlineExceeded) {
				var stopDeadline context.CancelFunc
				ctx, stopDeadline = context.WithDeadline(ctx, time.Unix(1, 0))
				defer stopDeadline()
			}
			mux := http.NewServeMux()
			mux.HandleFunc("POST /auth/login", func(w http.ResponseWriter, _ *http.Request) {
				if tc.written != 0 {
					w.WriteHeader(tc.written)
				}
				if errors.Is(tc.ctxError, context.Canceled) {
					cancel()
				}
			})
			var logs bytes.Buffer
			recent := new(recentRequests)
			handler := logRequests(mux, slog.New(slog.NewJSONHandler(&logs, nil)), recent)(mux)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodPost, "/auth/login", nil))

			var entry struct {
				requestEntry
				ContextError string `json:"request_context_error"`
			}
			if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
				t.Fatal(err)
			}
			entries := recent.snapshot()
			if response.Code != tc.httpStatus || entry.Status != tc.logStatus ||
				entry.ContextError != tc.logContextError ||
				entry.Path != "/auth/login" ||
				len(entries) != 1 ||
				entries[0].Status != tc.logStatus {
				t.Fatalf("HTTP %d, log %+v, recent %+v", response.Code, entry, entries)
			}
			if tc.written == 0 && errors.Is(tc.ctxError, context.DeadlineExceeded) &&
				(response.Body.String() != "request deadline exceeded\n" || response.Header().Get("Cache-Control") != "no-store") {
				t.Fatalf("unexpected deadline response: headers %v, body %q", response.Header(), response.Body.String())
			}
		})
	}
}

func TestRecentRequestsKeepsNewestEntries(t *testing.T) {
	recent := new(recentRequests)
	for i := range recentRequestLimit + 4 {
		recent.append(requestEntry{ID: strconv.Itoa(i)})
	}
	entries := recent.snapshot()
	if len(entries) != recentRequestLimit {
		t.Fatalf("stored %d entries", len(entries))
	}
	for i, entry := range entries {
		if expected := strconv.Itoa(recentRequestLimit + 3 - i); entry.ID != expected {
			t.Fatalf("entry %d is %s, want %s", i, entry.ID, expected)
		}
	}
}

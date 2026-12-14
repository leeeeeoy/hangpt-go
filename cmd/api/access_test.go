package main

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestDirectPeer(t *testing.T) {
	for _, tc := range []struct{ remote, expected string }{
		{"192.0.2.6:49152", "192.0.2.6"},
		{"[::ffff:192.0.2.6]:49152", "192.0.2.6"},
		{"[2001:db8::2]:49152", "2001:db8::2"},
		{"[fe80::1%eth0]:49152", "fe80::1"},
	} {
		t.Run(tc.remote, func(t *testing.T) {
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			request.RemoteAddr = tc.remote
			request.Header.Set("X-Forwarded-For", "198.51.100.10")
			request.Header.Set("CF-Connecting-IP", "198.51.100.10")
			if address := directPeer(request); address.String() != tc.expected {
				t.Fatalf("got %s, want %s", address, tc.expected)
			}
		})
	}
}

func TestHTTPSAtTrustedProxy(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := enforceAccess(nil, netip.MustParseAddr("172.31.245.2"), "public.example.com")(mux)
	for _, tc := range []struct {
		name, remote, protocol string
		status                 int
		location, hsts         string
	}{
		{"trusted HTTP", "172.31.245.2:443", "http", 308, "https://public.example.com/healthz?a=b", ""},
		{"trusted HTTPS", "172.31.245.2:443", "https", 200, "", "max-age=86400"},
		{"trusted unspecified protocol", "172.31.245.2:443", "", 400, "", ""},
		{"direct probe", "127.0.0.1:8080", "http", 200, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequestWithContext(
				t.Context(),
				http.MethodGet,
				"http://other.example.com/healthz?a=b",
				nil,
			)
			request.RemoteAddr = tc.remote
			request.Header.Set("X-Forwarded-Proto", tc.protocol)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tc.status || response.Header().Get("Location") != tc.location ||
				response.Header().Get("Strict-Transport-Security") != tc.hsts {
				t.Fatalf("got status %d, headers %v", response.Code, response.Header())
			}
		})
	}
}

func TestRequestClientIPTrustsOnlyConfiguredProxy(t *testing.T) {
	trustedProxy := netip.MustParseAddr("172.31.245.2")
	for _, tc := range []struct {
		name, remote, expected string
		headers                []string
	}{
		{"untrusted peer", "172.31.245.3:443", "172.31.245.3", []string{"192.0.2.5"}},
		{"invalid peer", "invalid", "", []string{"192.0.2.5"}},
		{"trusted IPv6", "172.31.245.2:443", "2001:db8::2", []string{"2001:db8::2"}},
		{"trusted mapped IPv4", "[::ffff:172.31.245.2]:443", "192.0.2.5", []string{"::ffff:192.0.2.5"}},
		{"trusted without header", "172.31.245.2:443", "", nil},
		{"trusted repeated header", "172.31.245.2:443", "", []string{"192.0.2.5", "192.0.2.6"}},
		{"trusted invalid header", "172.31.245.2:443", "", []string{"192.0.2.5, 192.0.2.6"}},
		{"trusted zoned IPv6", "172.31.245.2:443", "", []string{"fe80::1%eth0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			r.RemoteAddr = tc.remote
			for _, value := range tc.headers {
				r.Header.Add("CF-Connecting-IP", value)
			}
			peer := directPeer(r)
			ip, err := requestClientIP(r, peer, trustedProxy)
			if tc.expected == "" {
				if err == nil {
					t.Fatal("accepted invalid proxy headers")
				}
			} else if err != nil || ip.String() != tc.expected {
				t.Fatalf("got %s, %v; want %s", ip, err, tc.expected)
			}
		})
	}
}

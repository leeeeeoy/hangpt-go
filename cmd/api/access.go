package main

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/hangpt/internal/db"
	"github.com/hangpt/internal/requestctx"
)

func directPeer(r *http.Request) netip.Addr {
	address, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	return address.Addr().WithZone("").Unmap()
}

func requestClientIP(r *http.Request, peer, trustedProxy netip.Addr) (netip.Addr, error) {
	if !peer.IsValid() {
		return netip.Addr{}, errors.New("invalid connection peer IP")
	}
	if peer != trustedProxy {
		return peer, nil
	}
	headers := r.Header.Values("CF-Connecting-IP")
	if len(headers) != 1 {
		return netip.Addr{}, errors.New("missing or repeated Cloudflare client IP")
	}
	address, err := netip.ParseAddr(strings.TrimSpace(headers[0]))
	if err != nil || address.Zone() != "" {
		return netip.Addr{}, errors.New("invalid Cloudflare client IP")
	}
	return address.Unmap(), nil
}

func enforceAccess(queries *db.Queries, trustedProxy netip.Addr, publicHost string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			peer := directPeer(r)
			if publicHost != "" && peer.IsValid() && peer == trustedProxy {
				switch r.Header.Get("X-Forwarded-Proto") {
				case "https":
					w.Header().Set("Strict-Transport-Security", "max-age=86400")
				case "http":
					target := url.URL{
						Scheme:   "https",
						Host:     publicHost,
						Path:     r.URL.Path,
						RawPath:  r.URL.RawPath,
						RawQuery: r.URL.RawQuery,
					}
					http.Redirect(w, r, target.String(), http.StatusPermanentRedirect)
					return
				default:
					writeAccessError(w, http.StatusBadRequest, "invalid forwarded protocol")
					return
				}
			}

			// Keep the local readiness probe available to check the database itself.
			if r.URL.Path == "/healthz" {
				next.ServeHTTP(w, r)
				return
			}

			ip, err := requestClientIP(r, peer, trustedProxy)
			if err != nil {
				writeAccessError(w, http.StatusServiceUnavailable, "access policy unavailable")
				return
			}

			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			blocked, err := queries.IsAddressBlocked(ctx, ip.String())
			cancel()
			if err != nil {
				writeAccessError(w, http.StatusServiceUnavailable, "access policy unavailable")
				return
			}
			if blocked {
				writeAccessError(w, http.StatusForbidden, "connection blocked")
				return
			}
			next.ServeHTTP(w, r.WithContext(requestctx.WithClientIP(r.Context(), ip)))
		})
	}
}

func writeAccessError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, message, status)
}

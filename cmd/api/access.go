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
)

func directPeer(r *http.Request) (netip.Addr, error) {
	address, err := netip.ParseAddrPort(r.RemoteAddr)
	return address.Addr().WithZone("").Unmap(), err
}

func requestClientIP(r *http.Request, trustedProxy netip.Addr) (netip.Addr, error) {
	peer, err := directPeer(r)
	if err != nil || !trustedProxy.IsValid() || peer != trustedProxy {
		return peer, err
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

func enforceAccess(mux *http.ServeMux, queries *db.Queries, trustedProxy netip.Addr, publicHost string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if peer, _ := directPeer(r); publicHost != "" && peer == trustedProxy {
			switch r.Header.Get("X-Forwarded-Proto") {
			case "https":
				w.Header().Set("Strict-Transport-Security", "max-age=86400")
			case "http":
				_, r.Pattern = mux.Handler(r)
				target := url.URL{Scheme: "https", Host: publicHost, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
				http.Redirect(w, r, target.String(), http.StatusPermanentRedirect)
				return
			default:
				writeAccessError(mux, w, r, http.StatusBadRequest, "invalid forwarded protocol")
				return
			}
		}
		// Keep the local readiness probe available to check the database itself.
		if r.URL.Path == "/healthz" {
			mux.ServeHTTP(w, r)
			return
		}
		peer, err := requestClientIP(r, trustedProxy)
		if err != nil {
			writeAccessError(mux, w, r, http.StatusServiceUnavailable, "access policy unavailable")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		blocked, err := queries.IsAddressBlocked(ctx, peer.String())
		cancel()
		if err != nil {
			writeAccessError(mux, w, r, http.StatusServiceUnavailable, "access policy unavailable")
			return
		}
		if blocked {
			writeAccessError(mux, w, r, http.StatusForbidden, "connection blocked")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func writeAccessError(mux *http.ServeMux, w http.ResponseWriter, r *http.Request, status int, message string) {
	_, r.Pattern = mux.Handler(r)
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, message, status)
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/hangpt/internal/auth"
	"github.com/hangpt/internal/db"
	"github.com/jackc/pgx/v5"
)

type adminAPI struct {
	queries      *db.Queries
	recent       *recentRequests
	logger       *slog.Logger
	trustedProxy netip.Addr
}

type accessRule struct {
	ID   int64  `json:"id"`
	CIDR string `json:"cidr"`
}

func (a adminAPI) register(mux *http.ServeMux, authAPI *auth.API) {
	mux.HandleFunc("GET /admin/requests", authAPI.RequireAdmin(a.listRequests))
	mux.HandleFunc("GET /admin/access-rules", authAPI.RequireAdmin(a.listRules))
	mux.HandleFunc("POST /admin/access-rules", authAPI.RequireAdmin(a.createRule))
	mux.HandleFunc("DELETE /admin/access-rules/{id}", authAPI.RequireAdmin(a.deleteRule))
}

func (a adminAPI) listRequests(w http.ResponseWriter, _ *http.Request, _ int64) {
	writeAdminJSON(w, http.StatusOK, a.recent.snapshot())
}

func (a adminAPI) listRules(w http.ResponseWriter, r *http.Request, _ int64) {
	peer, err := requestClientIP(r, a.trustedProxy)
	if err != nil {
		http.Error(w, "access policy unavailable", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	rows, err := a.queries.ListAccessRules(ctx)
	if err != nil {
		http.Error(w, "access rules unavailable", http.StatusServiceUnavailable)
		return
	}
	rules := make([]accessRule, 0, len(rows))
	for _, row := range rows {
		rules = append(rules, accessRule{ID: row.ID, CIDR: row.Cidr})
	}
	writeAdminJSON(w, http.StatusOK, struct {
		ClientIP string       `json:"client_ip"`
		Rules    []accessRule `json:"rules"`
	}{ClientIP: peer.String(), Rules: rules})
}

func (a adminAPI) createRule(w http.ResponseWriter, r *http.Request, actorID int64) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		http.Error(w, "application/json required", http.StatusUnsupportedMediaType)
		return
	}
	var input struct {
		CIDR string `json:"cidr"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid access rule", http.StatusBadRequest)
		return
	}
	network, err := netip.ParsePrefix(strings.TrimSpace(input.CIDR))
	if err != nil || network.Addr().Is4In6() {
		http.Error(w, "valid IPv4 or IPv6 CIDR required", http.StatusBadRequest)
		return
	}
	peer, err := requestClientIP(r, a.trustedProxy)
	if err != nil {
		http.Error(w, "access policy unavailable", http.StatusServiceUnavailable)
		return
	}
	if network.Contains(peer) {
		http.Error(w, "rule would block your connection", http.StatusUnprocessableEntity)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	row, err := a.queries.CreateAccessRule(ctx, network.Masked().String())
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "access rule already exists", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "access rules unavailable", http.StatusServiceUnavailable)
		return
	}
	a.logger.InfoContext(r.Context(), "access rule created", "actor_id", actorID, "rule_id", row.ID, "request_id", w.Header().Get("X-Request-ID"))
	writeAdminJSON(w, http.StatusCreated, accessRule{ID: row.ID, CIDR: row.Cidr})
}

func (a adminAPI) deleteRule(w http.ResponseWriter, r *http.Request, actorID int64) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.Error(w, "invalid access rule ID", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	deletedID, err := a.queries.DeleteAccessRule(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "access rule not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "access rules unavailable", http.StatusServiceUnavailable)
		return
	}
	a.logger.InfoContext(r.Context(), "access rule deleted", "actor_id", actorID, "rule_id", deletedID, "request_id", w.Header().Get("X-Request-ID"))
	w.WriteHeader(http.StatusNoContent)
}

func writeAdminJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

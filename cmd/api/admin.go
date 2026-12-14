package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hangpt/internal/auth"
	"github.com/hangpt/internal/db"
	"github.com/hangpt/internal/httpx"
	"github.com/hangpt/internal/requestctx"
)

type adminAPI struct {
	queries *db.Queries
	recent  *recentRequests
	logger  *slog.Logger
}

type accessRule struct {
	ID   int64  `json:"id"`
	CIDR string `json:"cidr"`
}

func (a adminAPI) register(mux *http.ServeMux, authAPI *auth.API) {
	for _, route := range []struct {
		pattern string
		handler http.HandlerFunc
	}{
		{"GET /admin/requests", a.listRequests},
		{"GET /admin/access-rules", a.listRules},
		{"POST /admin/access-rules", a.createRule},
		{"DELETE /admin/access-rules/{id}", a.deleteRule},
	} {
		mux.Handle(route.pattern, authAPI.Authenticate(auth.RequireAdmin(route.handler)))
	}
}

func (a adminAPI) listRequests(w http.ResponseWriter, _ *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, a.recent.snapshot())
}

func (a adminAPI) listRules(w http.ResponseWriter, r *http.Request) {
	ip, ok := requestctx.ClientIP(r.Context())
	if !ok {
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
	httpx.WriteJSON(w, http.StatusOK, struct {
		ClientIP string       `json:"client_ip"`
		Rules    []accessRule `json:"rules"`
	}{ClientIP: ip.String(), Rules: rules})
}

func (a adminAPI) createRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := auth.UserFromContext(r.Context())
	if !ok {
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	var input struct {
		CIDR string `json:"cidr"`
	}
	switch httpx.DecodeJSON(w, r, 1024, &input) {
	case http.StatusUnsupportedMediaType:
		http.Error(w, "application/json required", http.StatusUnsupportedMediaType)
		return
	case http.StatusBadRequest:
		http.Error(w, "invalid access rule", http.StatusBadRequest)
		return
	}
	network, err := netip.ParsePrefix(strings.TrimSpace(input.CIDR))
	if err != nil || network.Addr().Is4In6() {
		http.Error(w, "valid IPv4 or IPv6 CIDR required", http.StatusBadRequest)
		return
	}
	ip, ok := requestctx.ClientIP(r.Context())
	if !ok {
		http.Error(w, "access policy unavailable", http.StatusServiceUnavailable)
		return
	}
	if network.Contains(ip) {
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
	a.logger.InfoContext(
		r.Context(),
		"access rule created",
		"actor_id", actor.ID,
		"rule_id", row.ID,
		"request_id", requestctx.ID(r.Context()),
	)
	httpx.WriteJSON(w, http.StatusCreated, accessRule{ID: row.ID, CIDR: row.Cidr})
}

func (a adminAPI) deleteRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := auth.UserFromContext(r.Context())
	if !ok {
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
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
	a.logger.InfoContext(
		r.Context(),
		"access rule deleted",
		"actor_id", actor.ID,
		"rule_id", deletedID,
		"request_id", requestctx.ID(r.Context()),
	)
	w.WriteHeader(http.StatusNoContent)
}

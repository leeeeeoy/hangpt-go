package main

import (
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"

	"github.com/hangpt/internal/access"
	"github.com/hangpt/internal/auth"
	"github.com/hangpt/internal/httpx"
	"github.com/hangpt/internal/requestctx"
)

type adminAPI struct {
	access *access.Service
	recent *recentRequests
	logger *slog.Logger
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
	rows, err := a.access.List(r.Context())
	if err != nil {
		http.Error(w, "access rules unavailable", http.StatusServiceUnavailable)
		return
	}
	rules := make([]accessRule, 0, len(rows))
	for _, row := range rows {
		rules = append(rules, accessRule(row))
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
	ip, ok := requestctx.ClientIP(r.Context())
	if !ok {
		ip = netip.Addr{}
	}

	rule, err := a.access.Create(r.Context(), input.CIDR, ip)
	switch {
	case errors.Is(err, access.ErrInvalidCIDR):
		http.Error(w, "valid IPv4 or IPv6 CIDR required", http.StatusBadRequest)
		return
	case errors.Is(err, access.ErrInvalidIP):
		http.Error(w, "access policy unavailable", http.StatusServiceUnavailable)
		return
	case errors.Is(err, access.ErrSelfBlock):
		http.Error(w, "rule would block your connection", http.StatusUnprocessableEntity)
		return
	case errors.Is(err, access.ErrRuleExists):
		http.Error(w, "access rule already exists", http.StatusConflict)
		return
	case err != nil:
		http.Error(w, "access rules unavailable", http.StatusServiceUnavailable)
		return
	}
	a.logger.InfoContext(
		r.Context(),
		"access rule created",
		"actor_id", actor.ID,
		"rule_id", rule.ID,
		"request_id", requestctx.ID(r.Context()),
	)
	httpx.WriteJSON(w, http.StatusCreated, accessRule(rule))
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
	deletedID, err := a.access.Delete(r.Context(), id)
	if errors.Is(err, access.ErrRuleNotFound) {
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

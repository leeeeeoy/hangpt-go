package postgres

import (
	"context"
	"errors"
	"net/netip"

	"github.com/jackc/pgx/v5"

	"github.com/hangpt/internal/access"
	"github.com/hangpt/internal/db"
)

type Store struct {
	queries *db.Queries
}

func New(queries *db.Queries) *Store {
	return &Store{queries: queries}
}

func (s *Store) IsBlocked(ctx context.Context, ip netip.Addr) (bool, error) {
	return s.queries.IsAddressBlocked(ctx, ip.String())
}

func (s *Store) List(ctx context.Context) ([]access.Rule, error) {
	rows, err := s.queries.ListAccessRules(ctx)
	if err != nil {
		return nil, err
	}
	rules := make([]access.Rule, 0, len(rows))
	for _, row := range rows {
		rules = append(rules, access.Rule{ID: row.ID, CIDR: row.Cidr})
	}
	return rules, nil
}

func (s *Store) Create(ctx context.Context, network netip.Prefix) (access.Rule, error) {
	row, err := s.queries.CreateAccessRule(ctx, network.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return access.Rule{}, access.ErrRuleExists
	}
	if err != nil {
		return access.Rule{}, err
	}
	return access.Rule{ID: row.ID, CIDR: row.Cidr}, nil
}

func (s *Store) Delete(ctx context.Context, id int64) (int64, error) {
	deletedID, err := s.queries.DeleteAccessRule(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, access.ErrRuleNotFound
	}
	return deletedID, err
}

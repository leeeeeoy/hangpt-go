package auth

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/hangpt/internal/db"
)

type sqlcLoginUserStore struct {
	queries *db.Queries
}

func (s sqlcLoginUserStore) findLoginUser(ctx context.Context, username string) (loginUser, bool, error) {
	user, err := s.queries.GetLoginUser(ctx, username)
	if errors.Is(err, pgx.ErrNoRows) {
		return loginUser{}, false, nil
	}
	if err != nil {
		return loginUser{}, false, err
	}
	return loginUser{id: user.ID, passwordHash: user.PasswordHash}, true, nil
}

package auth

import (
	"errors"
	"strconv"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	tokenTTL      = 15 * time.Minute
	tokenIssuer   = "hangpt"
	tokenAudience = "hangpt-api"
	tokenType     = "hangpt-access+jwt"
)

var tokenParser = jwt.NewParser(
	jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
	jwt.WithIssuer(tokenIssuer),
	jwt.WithAudience(tokenAudience),
	jwt.WithExpirationRequired(),
	jwt.WithIssuedAt(),
	jwt.WithStrictDecoding(),
)

func signToken(key []byte, userID int64, now time.Time) (string, error) {
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
		Issuer:    tokenIssuer,
		Audience:  jwt.ClaimStrings{tokenAudience},
		Subject:   strconv.FormatInt(userID, 10),
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(tokenTTL)),
	})
	token.Header["typ"] = tokenType
	return token.SignedString(key)
}

func verifyToken(key []byte, raw string) (int64, error) {
	var claims jwt.RegisteredClaims
	_, err := tokenParser.ParseWithClaims(raw, &claims, func(token *jwt.Token) (any, error) {
		if token.Header["typ"] != tokenType {
			return nil, errors.New("invalid token type")
		}
		return key, nil
	})
	if err != nil {
		return 0, err
	}
	id, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil || id < 1 || claims.IssuedAt == nil {
		return 0, errors.New("invalid access token claims")
	}
	return id, nil
}

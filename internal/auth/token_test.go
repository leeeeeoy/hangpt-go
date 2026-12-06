package auth

import (
	"bytes"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestVerifyToken(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	now := time.Now()
	token, err := signToken(key, 42, now)
	if err != nil {
		t.Fatal(err)
	}
	id, err := verifyToken(key, token)
	if err != nil || id != 42 {
		t.Fatalf("verifyToken() = %d, %v", id, err)
	}
	if _, err := verifyToken(bytes.Repeat([]byte{2}, 32), token); err == nil {
		t.Fatal("accepted a token signed with a different key")
	}

	for _, test := range []struct {
		name   string
		change func(*jwt.Token, *jwt.RegisteredClaims)
	}{
		{"expired", func(_ *jwt.Token, c *jwt.RegisteredClaims) { c.ExpiresAt = jwt.NewNumericDate(now.Add(-time.Second)) }},
		{"missing expiration", func(_ *jwt.Token, c *jwt.RegisteredClaims) { c.ExpiresAt = nil }},
		{"wrong issuer", func(_ *jwt.Token, c *jwt.RegisteredClaims) { c.Issuer = "other" }},
		{"wrong audience", func(_ *jwt.Token, c *jwt.RegisteredClaims) { c.Audience = jwt.ClaimStrings{"other"} }},
		{"wrong type", func(tok *jwt.Token, _ *jwt.RegisteredClaims) { tok.Header["typ"] = "JWT" }},
		{"wrong algorithm", func(tok *jwt.Token, _ *jwt.RegisteredClaims) {
			tok.Method = jwt.SigningMethodHS384
			tok.Header["alg"] = tok.Method.Alg()
		}},
		{"invalid subject", func(_ *jwt.Token, c *jwt.RegisteredClaims) { c.Subject = "0" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			claims := &jwt.RegisteredClaims{
				Issuer:    tokenIssuer,
				Audience:  jwt.ClaimStrings{tokenAudience},
				Subject:   "42",
				IssuedAt:  jwt.NewNumericDate(now.Add(-time.Minute)),
				ExpiresAt: jwt.NewNumericDate(now.Add(tokenTTL)),
			}
			tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
			tok.Header["typ"] = tokenType
			test.change(tok, claims)
			raw, err := tok.SignedString(key)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := verifyToken(key, raw); err == nil {
				t.Fatalf("accepted token with %s", test.name)
			}
		})
	}
}

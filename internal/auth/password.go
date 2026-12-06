package auth

import (
	"errors"
	"unicode/utf8"

	"github.com/alexedwards/argon2id"
)

const MaxPasswordBytes = 1024

var passwordParams = argon2id.Params{
	Memory:      19 * 1024,
	Iterations:  2,
	Parallelism: 1,
	SaltLength:  16,
	KeyLength:   32,
}

func HashPassword(password string) (string, error) {
	if len(password) > MaxPasswordBytes || !utf8.ValidString(password) || utf8.RuneCountInString(password) < 15 {
		return "", errors.New("password must be valid UTF-8, at least 15 characters and at most 1024 bytes")
	}
	return argon2id.CreateHash(password, &passwordParams)
}

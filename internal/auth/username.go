package auth

import (
	"regexp"
	"strings"
)

var usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{2,63}$`)

// NormalizeUsername applies the same canonical account name rules to login
// and account creation.
func NormalizeUsername(username string) (string, bool) {
	username = strings.ToLower(username)
	return username, ValidUsername(username)
}

// ValidUsername reports whether a name is already in the accepted form.
func ValidUsername(username string) bool {
	return usernamePattern.MatchString(username)
}

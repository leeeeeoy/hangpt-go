package auth

import (
	"testing"

	"github.com/alexedwards/argon2id"
)

func BenchmarkArgon2idVerification(b *testing.B) {
	const password = "hangpt-benchmark-fixture-password"
	hash, err := HashPassword(password)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		match, err := argon2id.ComparePasswordAndHash(password, hash)
		if err != nil || !match {
			b.Fatalf("password verification failed: match=%v, err=%v", match, err)
		}
	}
}

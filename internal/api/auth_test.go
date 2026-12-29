package api

import "testing"

func TestHashAPIKey(t *testing.T) {
h1 := HashAPIKey("barta_dev_key_123")
h2 := HashAPIKey("barta_dev_key_123")
h3 := HashAPIKey("different_key")

if len(h1) != 64 {
t.Fatalf("expected 64-char hex SHA-256 digest, got length %d", len(h1))
}
if h1 != h2 {
t.Fatal("expected HashAPIKey to be deterministic")
}
if h1 == h3 {
t.Fatal("expected distinct keys to produce distinct hashes")
}
}
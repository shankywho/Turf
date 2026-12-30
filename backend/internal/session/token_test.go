package session

import "testing"

func TestGenerateAndHashToken(t *testing.T) {
	raw1, hash1, err := GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken() error: %v", err)
	}
	raw2, hash2, err := GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken() second call error: %v", err)
	}

	if raw1 == "" || hash1 == "" {
		t.Fatal("expected non-empty raw token and hash")
	}
	if raw1 == hash1 {
		t.Fatal("raw token must never equal its hash")
	}
	if raw1 == raw2 {
		t.Fatal("expected unique raw tokens")
	}
	if hash1 == hash2 {
		t.Fatal("expected unique hashes")
	}
	if len(hash1) != 64 {
		t.Fatalf("expected 64-char hex SHA-256 hash, got len %d", len(hash1))
	}
	if got := HashToken(raw1); got != hash1 {
		t.Fatalf("HashToken is not deterministic: got %s, want %s", got, hash1)
	}
}

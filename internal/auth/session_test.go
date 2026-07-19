package auth

import (
	"testing"
	"time"
)

func TestSessionCodecRoundTrip(t *testing.T) {
	c, err := newSessionCodec("a-secret", nil)
	if err != nil {
		t.Fatalf("newSessionCodec: %v", err)
	}
	in := session{Subject: "sub-1", Email: "a@b", Groups: []string{"g1"}, Role: RoleAdmin, Expiry: time.Now().Add(time.Hour).Unix()}
	sealed, err := c.seal(in)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	got, err := c.decodeSession(sealed, time.Now())
	if err != nil {
		t.Fatalf("decodeSession: %v", err)
	}
	if got.Subject != in.Subject || got.Email != in.Email || got.Role != in.Role {
		t.Fatalf("roundtrip mismatch: %+v vs %+v", got, in)
	}
}

func TestSessionCodecRejectsExpired(t *testing.T) {
	c, _ := newSessionCodec("k", nil)
	sealed, _ := c.seal(session{Role: RoleViewer, Expiry: time.Now().Add(-time.Second).Unix()})
	if _, err := c.decodeSession(sealed, time.Now()); err == nil {
		t.Fatal("expected expired session to be rejected")
	}
}

func TestSessionCodecRejectsTamperAndWrongKey(t *testing.T) {
	c1, _ := newSessionCodec("key-one", nil)
	c2, _ := newSessionCodec("key-two", nil)
	sealed, _ := c1.seal(session{Role: RoleAdmin, Expiry: time.Now().Add(time.Hour).Unix()})

	// A different key cannot open it (AES-GCM authentication fails).
	if _, err := c2.decodeSession(sealed, time.Now()); err == nil {
		t.Fatal("expected wrong-key open to fail")
	}

	// A flipped byte fails authentication.
	b := []byte(sealed)
	b[len(b)-1] ^= 0x01
	if _, err := c1.decodeSession(string(b), time.Now()); err == nil {
		t.Fatal("expected tampered cookie to fail")
	}
}

func TestNewSessionCodecEmptySecretGeneratesKey(t *testing.T) {
	// An empty secret must still yield a working codec (random key + warning).
	c, err := newSessionCodec("", nil)
	if err != nil {
		t.Fatalf("newSessionCodec(\"\"): %v", err)
	}
	sealed, err := c.seal(session{Role: RoleAdmin, Expiry: time.Now().Add(time.Hour).Unix()})
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if _, err := c.decodeSession(sealed, time.Now()); err != nil {
		t.Fatalf("decode with generated key: %v", err)
	}
}

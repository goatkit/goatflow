package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/goatkit/goatflow/internal/platform/push"
)

func TestGenerateProducesValidP256Pair(t *testing.T) {
	pubB64, privB64, err := generate()
	if err != nil {
		t.Fatalf("generate() error: %v", err)
	}

	// Public key decodes as an uncompressed point: 65 bytes, 0x04 prefix.
	pubBytes, err := base64.RawURLEncoding.DecodeString(pubB64)
	if err != nil {
		t.Fatalf("decode public key: %v", err)
	}
	if len(pubBytes) != 65 {
		t.Fatalf("public key length = %d, want 65 (uncompressed point)", len(pubBytes))
	}
	if pubBytes[0] != 0x04 {
		t.Fatalf("public key prefix = %#x, want 0x04", pubBytes[0])
	}
	x, y := elliptic.Unmarshal(elliptic.P256(), pubBytes)
	if x == nil || y == nil {
		t.Fatal("public key is not a valid P-256 point")
	}

	// Private key decodes and derives the same public point (round-trip).
	priv, err := push.DecodeVAPIDPrivateKey(privB64)
	if err != nil {
		t.Fatalf("decode private key: %v", err)
	}
	if priv.Curve != elliptic.P256() {
		t.Fatal("private key is not on P-256")
	}
	if priv.PublicKey.X.Cmp(x) != 0 || priv.PublicKey.Y.Cmp(y) != 0 {
		t.Fatal("private key does not derive the public key")
	}
}

func TestPrivateKeySignsJWTVerifiesWithPublicKey(t *testing.T) {
	pubB64, privB64, err := generate()
	if err != nil {
		t.Fatalf("generate() error: %v", err)
	}

	priv, err := push.DecodeVAPIDPrivateKey(privB64)
	if err != nil {
		t.Fatalf("decode private key: %v", err)
	}

	pubBytes, err := base64.RawURLEncoding.DecodeString(pubB64)
	if err != nil {
		t.Fatalf("decode public key: %v", err)
	}
	x, y := elliptic.Unmarshal(elliptic.P256(), pubBytes)
	pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}

	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"aud":  "https://push.example.com",
		"exp":  time.Now().Add(time.Hour).Unix(),
		"sub":  "mailto:you@example.com",
	})
	signed, err := token.SignedString(priv)
	if err != nil {
		t.Fatalf("sign JWT: %v", err)
	}

	parsed, err := jwt.Parse(signed, func(tk *jwt.Token) (any, error) {
		if tk.Method != jwt.SigningMethodES256 {
			t.Fatalf("unexpected signing method: %v", tk.Method)
		}
		return pub, nil
	})
	if err != nil {
		t.Fatalf("verify JWT: %v", err)
	}
	if !parsed.Valid {
		t.Fatal("JWT did not verify against the public key")
	}

	// Sanity: ecdsa sign/verify round-trip over a digest.
	digest := sha256.Sum256([]byte("vapid"))
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	if !ecdsa.Verify(pub, digest[:], r, s) {
		t.Fatal("ecdsa verify failed")
	}
}

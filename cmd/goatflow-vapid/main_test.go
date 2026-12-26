package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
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

func TestRunWritesEnvBlockAndTightensExistingFileMode(t *testing.T) {
	dir := t.TempDir()
	outPath := filepath.Join(dir, "vapid.env")
	// Pre-create with permissive mode 0644 to prove run() tightens to 0600.
	if err := os.WriteFile(outPath, []byte("old"), 0o644); err != nil {
		t.Fatalf("seed existing file: %v", err)
	}

	var stdout, stderr bytes.Buffer
	if code := run([]string{"-out", outPath}, &stdout, &stderr); code != 0 {
		t.Fatalf("run(-out) exit=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "GOATFLOW_PUSH_VAPID_PUBLIC_KEY=") ||
		!strings.Contains(stdout.String(), "GOATFLOW_PUSH_VAPID_PRIVATE_KEY=") {
		t.Fatalf("stdout missing env keys: %s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "WARNING:") || !strings.Contains(stderr.String(), "mode 0600") {
		t.Fatalf("stderr missing warning/confirmation: %s", stderr.String())
	}
	info, err := os.Stat(outPath)
	if err != nil {
		t.Fatalf("stat output: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("output permissions = %04o, want 0600", got)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	if !strings.Contains(string(raw), "GOATFLOW_PUSH_VAPID_PRIVATE_KEY=") {
		t.Fatalf("output file missing private key: %s", string(raw))
	}
}

func TestRunFlagsAndErrorPaths(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-h"}, &stdout, &stderr); code != 0 {
		t.Fatalf("-h exit=%d, want 0", code)
	}
	if !strings.Contains(stderr.String(), "Usage: goatflow-vapid") {
		t.Fatalf("-h did not print usage: %s", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"-bogus-flag"}, &stdout, &stderr); code != 2 {
		t.Fatalf("unknown flag exit=%d, want 2", code)
	}

	stdout.Reset()
	stderr.Reset()
	badOut := filepath.Join(t.TempDir(), "missing-dir", "vapid.env")
	if code := run([]string{"-out", badOut}, &stdout, &stderr); code != 1 {
		t.Fatalf("unwritable -out exit=%d, want 1", code)
	}
}

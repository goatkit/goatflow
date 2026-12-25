package loader

import (
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/goatkit/goatflow/internal/platform/plugin"
	"github.com/goatkit/goatflow/internal/platform/plugin/signing"
)

// readVerified must verify the exact bytes it returns: a file whose
// signature matches different bytes is refused, and a signed file
// returns its own bytes unchanged.
func TestReadVerifiedVerifiesReturnedBytes(t *testing.T) {
	pub, priv, err := signing.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	l := NewLoader(t.TempDir(), plugin.NewManager(nil), nil, WithVerifier(signing.Verifier{Required: true, Keys: []ed25519.PublicKey{pub}}))

	path := filepath.Join(t.TempDir(), "plug.wasm")
	if err := os.WriteFile(path, []byte("good bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := signing.SignBinary(path, path+".sig", priv); err != nil {
		t.Fatal(err)
	}
	got, err := l.readVerified(path)
	if err != nil {
		t.Fatalf("readVerified signed file: %v", err)
	}
	if string(got) != "good bytes" {
		t.Fatalf("readVerified returned %q, want the signed bytes", got)
	}

	// Replace the file after signing: the stale signature must not
	// validate the new bytes.
	if err := os.WriteFile(path, []byte("tampered bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := l.readVerified(path); !errors.Is(err, signing.ErrUntrusted) {
		t.Fatalf("readVerified tampered file: err = %v, want ErrUntrusted", err)
	}
}

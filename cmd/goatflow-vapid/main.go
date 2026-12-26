// Command goatflow-vapid generates a fresh VAPID key pair for GoatFlow's
// Web Push notifications and prints a ready-to-paste environment block.
//
// What VAPID is (RFC 8292): Web Push requires the sending server to prove
// its identity to push services. VAPID ("Application Server keys for Web
// Push") does that with an ECDSA P-256 key pair. The PUBLIC key is served
// to browsers at GET /api/push/vapid-key and embedded in push
// subscriptions; the PRIVATE key signs each push request's VAPID JWT so
// the push service can verify the sender. The keys identify your
// deployment, not individual users: generate ONE pair per deployment and
// keep it stable. Rotating the private key invalidates existing browser
// subscriptions (browsers re-subscribe on their next visit).
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/goatkit/goatflow/internal/platform/push"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("goatflow-vapid", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "also write the environment block to this file (created 0600); by default nothing is written to disk")
	fs.Usage = func() { writeUsage(stderr) }
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}

	pub, priv, err := generate()
	if err != nil {
		fmt.Fprintln(stderr, "goatflow-vapid: generate key pair:", err)
		return 1
	}

	block := fmt.Sprintf(`GOATFLOW_PUSH_VAPID_PUBLIC_KEY=%s
GOATFLOW_PUSH_VAPID_PRIVATE_KEY=%s
GOATFLOW_PUSH_VAPID_CONTACT=mailto:you@example.com
`, pub, priv)

	fmt.Fprintln(stdout, "Public key  (served to browsers):")
	fmt.Fprintln(stdout, " ", pub)
	fmt.Fprintln(stdout, "Private key (signs push requests — SECRET):")
	fmt.Fprintln(stdout, " ", priv)
	fmt.Fprintln(stdout, "Environment block (edit the contact, then set these in .env / your deployment secrets):")
	fmt.Fprintln(stdout, block)
	fmt.Fprintln(stderr,
		"WARNING: the private key is a secret. Never commit it to git or bake it into images;")
	fmt.Fprintln(stderr,
		"set it only via .env / deployment secrets. These keys are generated once per deployment;")
	fmt.Fprintln(stderr,
		"rotating the private key invalidates existing browser push subscriptions.")

	if *out != "" {
		if err := writeSecretFile(*out, []byte(block)); err != nil {
			fmt.Fprintln(stderr, "goatflow-vapid: write", *out+":", err)
			return 1
		}
		fmt.Fprintf(stderr, "Wrote env block to %s (mode 0600).\n", *out)
	}
	return 0
}

// writeSecretFile writes data to path and ensures mode 0600 even if path
// already existed with broader permissions.
func writeSecretFile(path string, data []byte) error {
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

func generate() (publicKey, privateKey string, err error) {
	return push.GenerateVAPIDKeys()
}

func writeUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: goatflow-vapid [-out FILE]

Generates a fresh VAPID key pair (ECDSA P-256 / ES256, per RFC 8292) for
GoatFlow's Web Push notifications and prints it as a GOATFLOW_* env block.

VAPID is how a Web Push server proves its identity to push services:

  - Public key:  served to browsers at GET /api/push/vapid-key and embedded
                 in every push subscription (browser PushManager.subscribe).
  - Private key: signs the VAPID JWT sent with each push request so the push
                 service can verify the sender. This is a SECRET.

The keys identify your deployment, not individual users. Generate ONE pair
per deployment (goatflow-vapid) and keep it stable across restarts;
GoatFlow auto-generates an ephemeral pair with a warning when none is set,
which loses all subscriptions on every restart.

Rotation: replacing the private key invalidates existing browser
subscriptions; browsers re-subscribe on their next visit.

Set the printed variables in .env / deployment secrets (never commit them):

  GOATFLOW_PUSH_VAPID_PUBLIC_KEY=...
  GOATFLOW_PUSH_VAPID_PRIVATE_KEY=...
  GOATFLOW_PUSH_VAPID_CONTACT=mailto:you@example.com

Flags:
  -out FILE   also write the env block to FILE (created with mode 0600).
              By default nothing is written to disk.`)
}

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
	"os"

	"github.com/goatkit/goatflow/internal/platform/push"
)

func main() {
	out := flag.String("out", "", "also write the environment block to this file (created 0600); by default nothing is written to disk")
	flag.Usage = usage
	flag.Parse()

	pub, priv, err := generate()
	if err != nil {
		fmt.Fprintln(os.Stderr, "goatflow-vapid: generate key pair:", err)
		os.Exit(1)
	}

	block := fmt.Sprintf(`GOATFLOW_PUSH_VAPID_PUBLIC_KEY=%s
GOATFLOW_PUSH_VAPID_PRIVATE_KEY=%s
GOATFLOW_PUSH_VAPID_CONTACT=mailto:you@example.com
`, pub, priv)

	fmt.Println("Public key  (served to browsers):")
	fmt.Println(" ", pub)
	fmt.Println("Private key (signs push requests — SECRET):")
	fmt.Println(" ", priv)
	fmt.Println("Environment block (edit the contact, then set these in .env / your deployment secrets):")
	fmt.Println(block)
	fmt.Fprintln(os.Stderr,
		"WARNING: the private key is a secret. Never commit it to git or bake it into images;")
	fmt.Fprintln(os.Stderr,
		"set it only via .env / deployment secrets. These keys are generated once per deployment;")
	fmt.Fprintln(os.Stderr,
		"rotating the private key invalidates existing browser push subscriptions.")

	if *out != "" {
		if err := os.WriteFile(*out, []byte(block), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "goatflow-vapid: write", *out+":", err)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "Wrote env block to %s (mode 0600).\n", *out)
	}
}

func generate() (publicKey, privateKey string, err error) {
	return push.GenerateVAPIDKeys()
}

func usage() {
	fmt.Fprintln(os.Stderr, `Usage: goatflow-vapid [-out FILE]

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

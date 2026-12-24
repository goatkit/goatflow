package notifications

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/goatkit/goatflow/internal/platform/circuitbreaker"
	"github.com/goatkit/goatflow/internal/platform/config"
)

// smtpDialTimeout bounds establishing the TCP/TLS connection.
const smtpDialTimeout = 10 * time.Second

// smtpOpTimeout bounds a whole SMTP session when the caller's context
// carries no deadline of its own.
const smtpOpTimeout = 30 * time.Second

type EmailMessage struct {
	To      []string
	Subject string
	Body    string
	HTML    bool
}

type EmailProvider interface {
	Send(ctx context.Context, msg EmailMessage) error
}

type SMTPProvider struct {
	cfg     *config.EmailConfig
	breaker *circuitbreaker.Breaker
}

func NewSMTPProvider(cfg *config.EmailConfig) EmailProvider {
	var br *circuitbreaker.Breaker
	if cfg != nil {
		br = circuitbreaker.New(circuitbreaker.Config{
			Dependency: "smtp",
			Name:       "smtp:" + cfg.SMTP.Host + ":" + strconv.Itoa(cfg.SMTP.Port),
		})
	}
	return &SMTPProvider{cfg: cfg, breaker: br}
}

func (s *SMTPProvider) Send(ctx context.Context, msg EmailMessage) error {
	if s == nil || s.cfg == nil || !s.cfg.Enabled {
		return fmt.Errorf("smtp provider is disabled")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(msg.To) == 0 {
		return fmt.Errorf("no recipients specified")
	}
	if err := validateEmailHeaders(s, msg); err != nil {
		return err
	}

	done := func(error) {}
	if s.breaker != nil {
		var cbErr error
		done, cbErr = s.breaker.Allow()
		if cbErr != nil {
			return fmt.Errorf("smtp unavailable: %w", cbErr)
		}
	}

	err := s.sendMail(ctx, msg)
	done(err)
	return err
}

// validateEmailHeaders rejects CR/LF in any header-bound value, which would
// allow injecting arbitrary headers or body content into the message.
func validateEmailHeaders(s *SMTPProvider, msg EmailMessage) error {
	if err := validateHeaderValue("Subject", msg.Subject); err != nil {
		return err
	}
	for _, to := range msg.To {
		if to == "" {
			return fmt.Errorf("empty recipient address")
		}
		if err := validateHeaderValue("To", to); err != nil {
			return err
		}
	}
	from := s.fromHeader()
	if err := validateHeaderValue("From", from); err != nil {
		return err
	}
	return nil
}

func validateHeaderValue(name, value string) error {
	if strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("invalid %s header: CR/LF not allowed", name)
	}
	return nil
}

// encodeSubject returns subject as-is when it is printable ASCII, otherwise
// an RFC 2047 encoded-word (UTF-8, Base64) so non-ASCII subjects survive
// the 7-bit SMTP transport without header injection.
func encodeSubject(subject string) string {
	if subject == "" || isPrintableASCII(subject) {
		return subject
	}
	var parts []string
	// Encode in 30-byte (multiple-of-3) UTF-8 chunks so each encoded-word
	// stays well under the 75-octet limit.
	for len(subject) > 0 {
		n := 30
		if n > len(subject) {
			n = len(subject)
		}
		for n > 0 && n < len(subject) && !utf8.RuneStart(subject[n]) {
			n--
		}
		if n == 0 {
			n = 1
		}
		parts = append(parts, "=?UTF-8?B?"+base64.StdEncoding.EncodeToString([]byte(subject[:n]))+"?=")
		subject = subject[n:]
	}
	return strings.Join(parts, " ")
}

func isPrintableASCII(s string) bool {
	for _, r := range s {
		if r < 0x20 || r > 0x7e {
			return false
		}
	}
	return true
}

func (s *SMTPProvider) fromHeader() string {
	if s.cfg.From != "" {
		return s.cfg.From
	}
	return s.cfg.SMTP.User
}

func (s *SMTPProvider) sendMail(ctx context.Context, msg EmailMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	recipientsHeader := strings.Join(msg.To, ", ")
	fromHeader := s.fromHeader()

	var headers []string
	headers = append(headers, fmt.Sprintf("From: %s", fromHeader))
	headers = append(headers, fmt.Sprintf("To: %s", recipientsHeader))
	headers = append(headers, fmt.Sprintf("Subject: %s", encodeSubject(msg.Subject)))

	if msg.HTML {
		headers = append(headers, "MIME-Version: 1.0")
		headers = append(headers, "Content-Type: text/html; charset=UTF-8")
	} else {
		headers = append(headers, "Content-Type: text/plain; charset=UTF-8")
	}

	message := strings.Join(headers, "\r\n") + "\r\n\r\n" + msg.Body

	client, cleanup, err := s.dialSMTPClient(ctx)
	if err != nil {
		return err
	}
	defer cleanup()
	defer client.Close()

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.authenticate(client); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	sender := fromHeader
	if sender == "" {
		sender = "noreply@localhost"
	}
	if err := client.Mail(sender); err != nil {
		return fmt.Errorf("failed to set sender: %w", err)
	}

	for _, to := range msg.To {
		if err := client.Rcpt(to); err != nil {
			return fmt.Errorf("failed to set recipient %s: %w", to, err)
		}
	}

	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("failed to initiate data transfer: %w", err)
	}
	if _, err := w.Write([]byte(message)); err != nil {
		return fmt.Errorf("failed to write message: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("failed to close data transfer: %w", err)
	}

	if err := client.Quit(); err != nil {
		return fmt.Errorf("failed to quit SMTP session: %w", err)
	}

	return nil
}

// dialSMTPClient dials with a bounded dialer and a session deadline, and
// returns a cleanup that stops the context watcher. Cancelling ctx closes
// the underlying connection so a blocked SMTP read/write unblocks promptly.
func (s *SMTPProvider) dialSMTPClient(ctx context.Context) (*smtp.Client, func(), error) {
	noop := func() {}
	if err := ctx.Err(); err != nil {
		return nil, noop, err
	}
	mode := s.cfg.EffectiveTLSMode()
	addr := s.cfg.SMTP.Host + ":" + strconv.Itoa(s.cfg.SMTP.Port)
	tlsConfig := &tls.Config{
		ServerName:         s.cfg.SMTP.Host,
		InsecureSkipVerify: s.cfg.SMTP.SkipVerify, // #nosec G402 -- explicit operator opt-out (email.smtp.skip_verify, default false) for self-signed relays
	}

	dialer := &net.Dialer{Timeout: smtpDialTimeout}
	rawConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, noop, fmt.Errorf("failed to connect to SMTP server: %w", err)
	}
	// Session deadline: ctx deadline if present, else a fixed bound.
	deadline := time.Now().Add(smtpOpTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = rawConn.SetDeadline(deadline)

	// Watch ctx: close the raw conn on cancellation to unblock I/O.
	stop := make(chan struct{})
	var once sync.Once
	cleanup := func() { once.Do(func() { close(stop) }) }
	go func() {
		select {
		case <-ctx.Done():
			_ = rawConn.Close()
		case <-stop:
		}
	}()

	var conn net.Conn = rawConn
	if mode == "smtps" {
		tlsConn := tls.Client(rawConn, tlsConfig)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = rawConn.Close()
			cleanup()
			return nil, noop, fmt.Errorf("failed to connect via SMTPS: %w", err)
		}
		_ = tlsConn.SetDeadline(deadline)
		conn = tlsConn
	}
	client, err := smtp.NewClient(conn, s.cfg.SMTP.Host)
	if err != nil {
		_ = conn.Close()
		cleanup()
		return nil, noop, fmt.Errorf("failed to create SMTP client: %w", err)
	}
	if mode == "starttls" {
		if err := client.StartTLS(tlsConfig); err != nil {
			_ = client.Close()
			cleanup()
			return nil, noop, fmt.Errorf("failed to start TLS: %w", err)
		}
	}
	return client, cleanup, nil
}

func (s *SMTPProvider) authenticate(client *smtp.Client) error {
	if s.cfg.SMTP.User == "" || s.cfg.SMTP.Password == "" {
		return nil
	}

	authType := strings.ToLower(strings.TrimSpace(s.cfg.SMTP.AuthType))
	var auth smtp.Auth
	switch authType {
	case "", "plain":
		auth = smtp.PlainAuth("", s.cfg.SMTP.User, s.cfg.SMTP.Password, s.cfg.SMTP.Host)
	case "none":
		// Explicitly unauthenticated: never fall through to PlainAuth.
		return nil
	case "login":
		if s.cfg.EffectiveTLSMode() == "none" {
			return fmt.Errorf("SMTP LOGIN authentication requires TLS")
		}
		auth = &loginAuth{username: s.cfg.SMTP.User, password: s.cfg.SMTP.Password}
	case "cram-md5":
		auth = smtp.CRAMMD5Auth(s.cfg.SMTP.User, s.cfg.SMTP.Password)
	default:
		return fmt.Errorf("unsupported SMTP auth type %q", s.cfg.SMTP.AuthType)
	}

	if auth == nil {
		return nil
	}

	if err := client.Auth(auth); err != nil {
		return fmt.Errorf("SMTP authentication failed: %w", err)
	}
	return nil
}

// loginAuth implements SMTP LOGIN authentication.
type loginAuth struct {
	username, password string
}

func (a *loginAuth) Start(info *smtp.ServerInfo) (string, []byte, error) {
	// LOGIN sends the password in cleartext; only ever use it over TLS.
	// (PlainAuth and the authenticate() gate have the same rule, but a
	// directly-constructed loginAuth must not bypass it.)
	if info == nil || !info.TLS {
		return "", nil, fmt.Errorf("LOGIN authentication requires a TLS connection")
	}
	return "LOGIN", []byte{}, nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if more {
		switch string(fromServer) {
		case "Username:":
			return []byte(a.username), nil
		case "Password:":
			return []byte(a.password), nil
		default:
			return nil, fmt.Errorf("unexpected server challenge: %s", fromServer)
		}
	}
	return nil, nil
}

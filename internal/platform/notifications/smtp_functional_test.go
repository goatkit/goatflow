package notifications

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/goatkit/goatflow/internal/platform/config"
)

// capturedSMTP records what a fake server actually received so tests assert
// wire behaviour (headers, auth attempts), not just error/no-error.
type capturedSMTP struct {
	authCommands []string
	data         string
	mailFrom     string
	rcpts        []string
}

func startCapturingSMTP(t *testing.T, advertiseAuth bool) (string, int, *capturedSMTP) {
	t.Helper()
	cap := &capturedSMTP{}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				w := bufio.NewWriter(c)
				write := func(s string) { _, _ = w.WriteString(s); _ = w.Flush() }
				write("220 localhost ESMTP\r\n")
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					cmd := strings.ToUpper(strings.TrimSpace(line))
					switch {
					case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
						if advertiseAuth {
							write("250-localhost\r\n250 AUTH PLAIN LOGIN CRAM-MD5\r\n")
						} else {
							write("250-localhost\r\n250 OK\r\n")
						}
					case strings.HasPrefix(cmd, "AUTH "):
						cap.authCommands = append(cap.authCommands, cmd)
						write("235 Authentication successful\r\n")
					case strings.HasPrefix(cmd, "MAIL FROM:"):
						cap.mailFrom = strings.TrimSpace(strings.TrimPrefix(cmd, "MAIL FROM:"))
						write("250 OK\r\n")
					case strings.HasPrefix(cmd, "RCPT TO:"):
						cap.rcpts = append(cap.rcpts, strings.TrimSpace(strings.TrimPrefix(cmd, "RCPT TO:")))
						write("250 OK\r\n")
					case strings.HasPrefix(cmd, "DATA"):
						write("354 End data\r\n")
						var sb strings.Builder
						for {
							dl, err := r.ReadString('\n')
							if err != nil {
								return
							}
							if dl == ".\r\n" {
								break
							}
							sb.WriteString(dl)
						}
						cap.data = sb.String()
						write("250 OK\r\n")
					case strings.HasPrefix(cmd, "QUIT"):
						write("221 Bye\r\n")
						return
					default:
						write("250 OK\r\n")
					}
				}
			}(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	return "127.0.0.1", port, cap
}

func smtpCfg(host string, port int) *config.EmailConfig {
	cfg := &config.EmailConfig{Enabled: true, From: "sender@example.com"}
	cfg.SMTP.Host = host
	cfg.SMTP.Port = port
	cfg.SMTP.TLSMode = "none"
	return cfg
}

func TestSendWritesHeadersBodyAndContentType(t *testing.T) {
	host, port, cap := startCapturingSMTP(t, false)
	p := NewSMTPProvider(smtpCfg(host, port))
	if err := p.Send(context.Background(), EmailMessage{
		To: []string{"a@example.com", "b@example.com"}, Subject: "Hi there", Body: "line1\r\nline2", HTML: true,
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !strings.Contains(cap.data, "From: sender@example.com") {
		t.Errorf("data missing From header: %q", cap.data)
	}
	if !strings.Contains(cap.data, "To: a@example.com, b@example.com") {
		t.Errorf("data missing To header: %q", cap.data)
	}
	if !strings.Contains(cap.data, "Subject: Hi there") {
		t.Errorf("data missing Subject header: %q", cap.data)
	}
	if !strings.Contains(cap.data, "Content-Type: text/html; charset=UTF-8") {
		t.Errorf("HTML content type missing: %q", cap.data)
	}
	if !strings.Contains(cap.data, "line1\r\nline2") {
		t.Errorf("body not preserved verbatim: %q", cap.data)
	}
	if len(cap.rcpts) != 2 {
		t.Fatalf("Rcpt count = %d, want 2 (%v)", len(cap.rcpts), cap.rcpts)
	}
}

// TestSendPlainAuthRefusedOverPlaintextToNonLoopback pins the stdlib
// PlainAuth boundary: credentials go over plaintext only to loopback
// addresses; a dialable non-loopback host is refused before AUTH.
func TestSendPlainAuthRefusedOverPlaintextToNonLoopback(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skipf("interface addresses unavailable: %v", err)
	}
	var host string
	for _, a := range addrs {
		ip, _, err := net.ParseCIDR(a.String())
		if err == nil && ip.To4() != nil && !ip.IsLoopback() {
			host = ip.String()
			break
		}
	}
	if host == "" {
		t.Skip("no non-loopback IPv4 address on this host")
	}
	// The client refuses before sending AUTH once dialed to a non-loopback
	// name, so use a plain accept-and-drain listener and assert the
	// client never sends AUTH.
	var gotAuth bool
	ln2, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Skipf("cannot listen on %s: %v", host, err)
	}
	defer ln2.Close()
	go func() {
		conn, err := ln2.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		r := bufio.NewReader(conn)
		w := bufio.NewWriter(conn)
		_, _ = w.WriteString("220 localhost ESMTP\r\n")
		_ = w.Flush()
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if strings.HasPrefix(strings.ToUpper(line), "AUTH") {
				gotAuth = true
			}
			_, _ = w.WriteString("250-localhost\r\n250 AUTH PLAIN LOGIN\r\n")
			_ = w.Flush()
		}
	}()
	_, portStr, _ := net.SplitHostPort(ln2.Addr().String())
	port, _ := strconv.Atoi(portStr)
	cfg := smtpCfg(host, port)
	cfg.SMTP.User = "user"
	cfg.SMTP.Password = "secret"
	cfg.SMTP.AuthType = "plain"
	p := NewSMTPProvider(cfg)
	if err := p.Send(context.Background(), EmailMessage{To: []string{"a@example.com"}, Subject: "s", Body: "b"}); err == nil {
		t.Fatal("PLAIN auth over plaintext to a non-loopback host must fail")
	}
	if gotAuth {
		t.Fatal("AUTH was sent to a non-loopback plaintext server")
	}
}

func TestSendPlainAuthAllowedToLoopback(t *testing.T) {
	host, port, cap := startCapturingSMTP(t, true)
	cfg := smtpCfg(host, port)
	cfg.SMTP.User = "user"
	cfg.SMTP.Password = "secret"
	cfg.SMTP.AuthType = "plain"
	p := NewSMTPProvider(cfg)
	if err := p.Send(context.Background(), EmailMessage{To: []string{"a@example.com"}, Subject: "s", Body: "b"}); err != nil {
		t.Fatalf("PLAIN auth to loopback local relay: %v", err)
	}
	if len(cap.authCommands) == 0 || !strings.HasPrefix(cap.authCommands[0], "AUTH PLAIN") {
		t.Fatalf("expected AUTH PLAIN to local relay, got %v", cap.authCommands)
	}
}

func TestSendLoginRefusedBeforeAuthOverPlaintext(t *testing.T) {
	host, port, cap := startCapturingSMTP(t, true)
	cfg := smtpCfg(host, port)
	cfg.SMTP.User = "user"
	cfg.SMTP.Password = "secret"
	cfg.SMTP.AuthType = "login"
	p := NewSMTPProvider(cfg)
	err := p.Send(context.Background(), EmailMessage{To: []string{"a@example.com"}, Subject: "s", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "requires TLS") {
		t.Fatalf("LOGIN over plaintext: err = %v, want TLS requirement", err)
	}
	if len(cap.authCommands) != 0 {
		t.Fatalf("AUTH attempted over plaintext: %v", cap.authCommands)
	}
}

func TestSendRejectsHeaderInjectionInFromAndRecipients(t *testing.T) {
	for name, mutate := range map[string]func(*config.EmailConfig){
		"from": func(c *config.EmailConfig) { c.From = "a@example.com\r\nBcc: evil@example.com" },
		"from via user fallback": func(c *config.EmailConfig) {
			c.From = ""
			c.SMTP.User = "u@example.com\nBcc: evil@example.com"
		},
		"recipient": func(c *config.EmailConfig) { /* mutated in message below */ },
	} {
		t.Run(name, func(t *testing.T) {
			host, port, _ := startCapturingSMTP(t, false)
			cfg := smtpCfg(host, port)
			mutate(cfg)
			p := NewSMTPProvider(cfg)
			msg := EmailMessage{To: []string{"a@example.com"}, Subject: "s", Body: "b"}
			if name == "recipient" {
				msg.To = []string{"a@example.com\r\nBcc: evil@example.com"}
			}
			if err := p.Send(context.Background(), msg); err == nil {
				t.Fatal("header injection must be rejected before dialing")
			}
		})
	}
}

func TestSendInvalidHostAndPort(t *testing.T) {
	msg := EmailMessage{To: []string{"a@example.com"}, Subject: "s", Body: "b"}
	for _, tc := range []struct {
		name, host string
		port       int
	}{
		{"empty host", "", 25},
		{"port zero", "127.0.0.1", 0},
		{"port too large", "127.0.0.1", 99999},
		{"unreachable", "127.0.0.1", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewSMTPProvider(smtpCfg(tc.host, tc.port))
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := p.Send(ctx, msg); err == nil {
				t.Fatal("Send succeeded against invalid host/port")
			}
		})
	}
	// Nil context must not panic; it falls back to Background and fails on dial.
	p := NewSMTPProvider(smtpCfg("127.0.0.1", 1))
	if err := p.Send(nil, msg); err == nil {
		t.Fatal("Send with nil ctx to dead port succeeded")
	}
}

func TestEncodeSubjectChunksLongNonASCII(t *testing.T) {
	subject := strings.Repeat("Grüße aus Zürich — ", 20)
	enc := encodeSubject(subject)
	for _, word := range strings.Fields(enc) {
		if len(word) > 75 {
			t.Fatalf("encoded-word %d octets exceeds 75: %q", len(word), word)
		}
		if !strings.HasPrefix(word, "=?UTF-8?B?") || !strings.HasSuffix(word, "?=") {
			t.Fatalf("bad encoded-word: %q", word)
		}
		// Each word must decode to whole runes (no split UTF-8 sequences).
		raw, err := base64.StdEncoding.DecodeString(word[len("=?UTF-8?B?") : len(word)-2])
		if err != nil {
			t.Fatalf("encoded-word not base64: %v", err)
		}
		if !isValidUTF8(string(raw)) {
			t.Fatalf("encoded-word splits a rune: %q", string(raw))
		}
	}
	if strings.ContainsAny(enc, "\r\n") {
		t.Fatalf("encoded subject contains CRLF: %q", enc)
	}
	if got := encodeSubject(""); got != "" {
		t.Fatalf("empty subject changed: %q", got)
	}
	if got := encodeSubject("Hello\x7fWorld"); !strings.HasPrefix(got, "=?UTF-8?B?") {
		t.Fatalf("DEL-containing subject must be encoded, got %q", got)
	}
}

func isValidUTF8(s string) bool {
	for _, r := range s {
		if r == 0xFFFD {
			return false
		}
	}
	return true
}

func TestLoginAuthNextPrompts(t *testing.T) {
	a := &loginAuth{username: "alice", password: "wonderland"}
	if got, err := a.Next([]byte("Username:"), true); err != nil || string(got) != "alice" {
		t.Fatalf("Username prompt = (%q, %v)", got, err)
	}
	if got, err := a.Next([]byte("Password:"), true); err != nil || string(got) != "wonderland" {
		t.Fatalf("Password prompt = (%q, %v)", got, err)
	}
	if _, err := a.Next([]byte("Challenge:"), true); err == nil {
		t.Fatal("unexpected challenge must be rejected")
	}
	if got, err := a.Next(nil, false); err != nil || got != nil {
		t.Fatalf("final Next = (%v, %v), want (nil, nil)", got, err)
	}
}

func TestAuthenticateAuthTypeCaseInsensitive(t *testing.T) {
	cfg := smtpCfg("127.0.0.1", 1)
	cfg.SMTP.User = "u"
	cfg.SMTP.Password = "p"
	p := NewSMTPProvider(cfg).(*SMTPProvider)
	cfg.SMTP.AuthType = "NoNe"
	if err := p.authenticate(nil); err != nil {
		t.Fatalf("mixed-case none must skip auth: %v", err)
	}
	cfg.SMTP.AuthType = "  LOGIN  "
	if err := p.authenticate(nil); err == nil || !strings.Contains(err.Error(), "requires TLS") {
		t.Fatalf("mixed-case LOGIN over plaintext: err = %v", err)
	}
	var _ smtp.ServerInfo
	_ = fmt.Sprintf
}

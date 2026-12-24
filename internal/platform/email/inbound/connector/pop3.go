package connector

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/knadh/go-pop3"

	"github.com/goatkit/goatflow/internal/platform/circuitbreaker"
)

type pop3Connection interface {
	Auth(user, password string) error
	Quit() error
	Uidl(msgID int) ([]pop3.MessageID, error)
	List(msgID int) ([]pop3.MessageID, error)
	RetrRaw(msgID int) (*bytes.Buffer, error)
	Dele(msgID ...int) error
}

// authNoopSkipper wraps a POP3 connection and ignores servers that don't support NOOP.
type authNoopSkipper struct{ *pop3.Conn }

func (c *authNoopSkipper) Auth(user, password string) error {
	if err := c.Conn.User(user); err != nil {
		return err
	}
	if err := c.Conn.Pass(password); err != nil {
		return err
	}
	if err := c.Conn.Noop(); err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "unknown command") {
			return nil
		}
		return err
	}
	return nil
}

type pop3ConnFactory func(Account) (pop3Connection, error)

// DefaultPOP3MaxMessageSize bounds a single message body.
const DefaultPOP3MaxMessageSize = int64(10 << 20) // 10 MiB

// POP3Fetcher streams POP3/POP3S mailboxes into the inbound pipeline.
type POP3Fetcher struct {
	deleteAfterFetch bool
	dialTimeout      time.Duration
	fetchTimeout     time.Duration
	maxMessageSize   int64
	now              func() time.Time
	logger           *log.Logger
	newConn          pop3ConnFactory
	breakers         *circuitbreaker.Registry
}

// POP3FetcherOption customizes fetcher behavior.
type POP3FetcherOption func(*POP3Fetcher)

// NewPOP3Fetcher returns a POP3 connector ready for dispatch polling.
func NewPOP3Fetcher(opts ...POP3FetcherOption) *POP3Fetcher {
	f := &POP3Fetcher{
		deleteAfterFetch: true,
		dialTimeout:      5 * time.Second,
		fetchTimeout:     2 * time.Minute,
		maxMessageSize:   DefaultPOP3MaxMessageSize,
		now:              func() time.Time { return time.Now().UTC() },
		logger:           log.Default(),
		breakers:         circuitbreaker.NewRegistry(),
	}
	f.newConn = f.defaultConnFactory
	for _, opt := range opts {
		opt(f)
	}
	if f.newConn == nil {
		f.newConn = f.defaultConnFactory
	}
	return f
}

// WithPOP3DeleteAfterFetch toggles destructive POP3 behavior.
func WithPOP3DeleteAfterFetch(delete bool) POP3FetcherOption {
	return func(f *POP3Fetcher) {
		f.deleteAfterFetch = delete
	}
}

// WithPOP3Logger overrides the logger used for connector diagnostics.
func WithPOP3Logger(logger *log.Logger) POP3FetcherOption {
	return func(f *POP3Fetcher) {
		if logger != nil {
			f.logger = logger
		}
	}
}

// WithPOP3DialTimeout overrides the socket dial timeout.
func WithPOP3DialTimeout(timeout time.Duration) POP3FetcherOption {
	return func(f *POP3Fetcher) {
		if timeout > 0 {
			f.dialTimeout = timeout
		}
	}
}

// WithPOP3MaxMessageSize bounds a single message body (<=0 disables).
func WithPOP3MaxMessageSize(n int64) POP3FetcherOption {
	return func(f *POP3Fetcher) { f.maxMessageSize = n }
}

// WithPOP3FetchTimeout bounds the whole Fetch operation (<=0 disables).
func WithPOP3FetchTimeout(timeout time.Duration) POP3FetcherOption {
	return func(f *POP3Fetcher) {
		if timeout > 0 {
			f.fetchTimeout = timeout
		}
	}
}

func withPOP3ConnFactory(factory pop3ConnFactory) POP3FetcherOption {
	return func(f *POP3Fetcher) {
		f.newConn = factory
	}
}

// WithPOP3Clock overrides the wall clock, primarily for tests.
func WithPOP3Clock(now func() time.Time) POP3FetcherOption {
	return func(f *POP3Fetcher) {
		if now != nil {
			f.now = now
		}
	}
}

// Name returns the connector identifier.
func (f *POP3Fetcher) Name() string {
	return "pop3"
}

// Fetch drains a POP3 mailbox and hands each message to the provided handler.
func (f *POP3Fetcher) Fetch(ctx context.Context, account Account, handler Handler) error {
	if handler == nil {
		return errors.New("pop3 fetcher requires a handler")
	}
	if err := validateAccount(account); err != nil {
		return err
	}

	breakers := f.breakers
	if breakers == nil {
		breakers = circuitbreaker.DefaultRegistry()
	}
	done, cbErr := breakers.Get("pop3", fmt.Sprintf("%s:%d", account.Host, account.Port)).Allow()
	if cbErr != nil {
		return fmt.Errorf("pop3 connect: %w", cbErr)
	}
	var protoErr error
	defer func() {
		done(protoErr)
	}()

	conn, err := f.newConn(account)
	if err != nil {
		protoErr = fmt.Errorf("pop3 connect: %w", err)
		return protoErr
	}
	defer f.safeQuit(conn)

	if err := conn.Auth(account.Username, string(account.Password)); err != nil {
		protoErr = fmt.Errorf("pop3 auth: %w", err)
		return protoErr
	}

	msgs, err := conn.Uidl(0)
	if err != nil || len(msgs) == 0 {
		fallback, listErr := conn.List(0)
		if listErr != nil {
			protoErr = fmt.Errorf("pop3 list: %w", listErr)
			return protoErr
		}
		msgs = fallback
	}
	if len(msgs) == 0 {
		done(nil)
		return nil
	}

	// Bound the whole fetch; the underlying connection has no ctx, so the
	// deadline is enforced before/after each network call and the dialer
	// sets a connection deadline (see defaultConnFactory).
	fetchCtx := ctx
	if f.fetchTimeout > 0 {
		var cancel context.CancelFunc
		fetchCtx, cancel = context.WithTimeout(ctx, f.fetchTimeout)
		defer cancel()
	}

	for _, meta := range msgs {
		if err := fetchCtx.Err(); err != nil {
			return err
		}
		// Reject on the server-reported size before loading the body.
		if f.maxMessageSize > 0 && int64(meta.Size) > f.maxMessageSize {
			protoErr = fmt.Errorf("pop3 message %d exceeds max size %d bytes (reported %d)", meta.ID, f.maxMessageSize, meta.Size)
			return protoErr
		}

		payload, err := conn.RetrRaw(meta.ID)
		if err != nil {
			if fetchCtx.Err() != nil {
				return fetchCtx.Err()
			}
			if isMissingPOP3Message(err) {
				if f.logger != nil {
					f.logger.Printf("pop3 retr skipped %d: %v", meta.ID, err)
				}
				continue
			}
			protoErr = fmt.Errorf("pop3 retr %d: %w", meta.ID, err)
			return protoErr
		}

		// Servers can lie about size: re-check the actual payload.
		if f.maxMessageSize > 0 && int64(payload.Len()) > f.maxMessageSize {
			protoErr = fmt.Errorf("pop3 message %d exceeds max size %d bytes (actual %d)", meta.ID, f.maxMessageSize, payload.Len())
			return protoErr
		}

		uid := meta.UID
		if uid == "" {
			uid = strconv.Itoa(meta.ID)
		}
		raw := append([]byte(nil), payload.Bytes()...)
		msg := &FetchedMessage{
			Connector:  f.Name(),
			UID:        uid,
			RemoteID:   buildRemoteID(account, uid),
			ReceivedAt: f.now(),
			SizeBytes:  int64(len(raw)),
			Raw:        raw,
			Metadata: map[string]string{
				"uidl":    uid,
				"pop3_id": strconv.Itoa(meta.ID),
			},
		}
		if meta.Size > 0 {
			msg.Metadata["reported_size"] = strconv.Itoa(meta.Size)
		}
		msg.WithAccount(account)

		if err := handler.Handle(fetchCtx, msg); err != nil {
			return fmt.Errorf("postmaster handler failed for %s: %w", uid, err)
		}
		if f.deleteAfterFetch {
			if err := conn.Dele(meta.ID); err != nil {
				protoErr = fmt.Errorf("pop3 delete %d: %w", meta.ID, err)
				return protoErr
			}
		}
	}
	return nil
}

func (f *POP3Fetcher) safeQuit(conn pop3Connection) {
	if conn == nil {
		return
	}
	if err := conn.Quit(); err != nil && f.logger != nil {
		f.logger.Printf("pop3 quit error: %v", err)
	}
}

func (f *POP3Fetcher) defaultConnFactory(account Account) (pop3Connection, error) {
	if account.Host == "" {
		return nil, errors.New("pop3 account missing host")
	}
	port := account.Port
	if port == 0 {
		if usePOP3TLS(account.Type) {
			port = 995
		} else {
			port = 110
		}
	}
	opt := pop3.Opt{
		Host:        account.Host,
		Port:        port,
		DialTimeout: f.dialTimeout,
		TLSEnabled:  usePOP3TLS(account.Type),
	}
	// pop3.Dialer has no ctx: wrap the dialer so a fresh connection gets
	// an absolute deadline, bounding a hung server mid-fetch.
	if f.fetchTimeout > 0 {
		opt.Dialer = &pop3DeadlineDialer{
			dialer: &net.Dialer{Timeout: f.dialTimeout},
			// fetchTimeout is an upper bound for the whole Fetch, so a
			// connection deadline of the same length never fires early
			// for a single in-flight command in practice, and does fire
			// for a server that stalls indefinitely.
			deadline: f.fetchTimeout,
		}
	}
	client := pop3.New(opt)
	conn, err := client.NewConn()
	if err != nil {
		return nil, err
	}
	return &authNoopSkipper{Conn: conn}, nil
}

type pop3DeadlineDialer struct {
	dialer   *net.Dialer
	deadline time.Duration
}

func (d *pop3DeadlineDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := d.dialer.Dial(network, address)
	if err != nil {
		return nil, err
	}
	if d.deadline > 0 {
		_ = conn.SetDeadline(time.Now().Add(d.deadline))
	}
	return conn, nil
}

func validateAccount(account Account) error {
	if account.Username == "" {
		return errors.New("pop3 account missing username")
	}
	if len(account.Password) == 0 {
		return errors.New("pop3 account missing password")
	}
	if !supportsPOP3(account.Type) {
		return fmt.Errorf("account type %s not supported by POP3 connector", account.Type)
	}
	return nil
}

func supportsPOP3(t string) bool {
	switch strings.ToLower(t) {
	case "pop3", "pop3s", "pop3_tls", "pop3s_tls":
		return true
	default:
		return false
	}
}

func usePOP3TLS(t string) bool {
	switch strings.ToLower(t) {
	case "pop3s", "pop3_tls", "pop3s_tls":
		return true
	default:
		return false
	}
}

func isMissingPOP3Message(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such message") || strings.Contains(msg, "message not found")
}

func buildRemoteID(account Account, uid string) string {
	if account.Username == "" {
		return fmt.Sprintf("%s:%s", account.Host, uid)
	}
	return fmt.Sprintf("%s@%s:%s", account.Username, account.Host, uid)
}

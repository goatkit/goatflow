package connector

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/goatkit/goatflow/internal/platform/circuitbreaker"
)

type imapClient interface {
	Login(username, password string) commandWaiter
	Logout() commandWaiter
	Close() error
	Select(mailbox string, options *imap.SelectOptions) selectWaiter
	UIDSearch(criteria *imap.SearchCriteria, options *imap.SearchOptions) searchWaiter
	Fetch(numSet imap.NumSet, options *imap.FetchOptions) fetchWaiter
	Store(numSet imap.NumSet, store *imap.StoreFlags, options *imap.StoreOptions) fetchWaiter
	UIDExpunge(uids imap.UIDSet) expungeWaiter
}

type commandWaiter interface{ Wait() error }
type selectWaiter interface {
	Wait() (*imap.SelectData, error)
}
type searchWaiter interface {
	Wait() (*imap.SearchData, error)
}
type fetchWaiter interface {
	Collect() ([]*imapclient.FetchMessageBuffer, error)
	Close() error
}
type expungeWaiter interface{ Close() error }

// DefaultIMAPFetchBatchSize bounds how many UIDs one FETCH loads, so a
// large mailbox is not pulled into memory in one go.
const DefaultIMAPFetchBatchSize = 25

// DefaultIMAPMaxMessageSize bounds a single message body.
const DefaultIMAPMaxMessageSize = int64(10 << 20) // 10 MiB

// DefaultIMAPMaxTotalSize bounds the total body bytes delivered per Fetch.
const DefaultIMAPMaxTotalSize = int64(50 << 20) // 50 MiB

// IMAPFetcher streams IMAP/IMAPS mailboxes into the inbound pipeline.
type IMAPFetcher struct {
	deleteAfterFetch bool
	dialTimeout      time.Duration
	fetchTimeout     time.Duration
	fetchBatchSize   int
	maxMessageSize   int64
	maxTotalSize     int64
	now              func() time.Time
	logger           *log.Logger
	newClient        func(Account) (imapClient, error)
	breakers         *circuitbreaker.Registry
}

// IMAPFetcherOption customizes fetcher behavior.
type IMAPFetcherOption func(*IMAPFetcher)

// NewIMAPFetcher returns an IMAP connector ready for dispatch polling.
func NewIMAPFetcher(opts ...IMAPFetcherOption) *IMAPFetcher {
	f := &IMAPFetcher{
		deleteAfterFetch: true,
		dialTimeout:      5 * time.Second,
		fetchTimeout:     2 * time.Minute,
		fetchBatchSize:   DefaultIMAPFetchBatchSize,
		maxMessageSize:   DefaultIMAPMaxMessageSize,
		maxTotalSize:     DefaultIMAPMaxTotalSize,
		now:              func() time.Time { return time.Now().UTC() },
		logger:           log.Default(),
		breakers:         circuitbreaker.NewRegistry(),
	}
	f.newClient = f.defaultClientFactory
	for _, opt := range opts {
		opt(f)
	}
	if f.newClient == nil {
		f.newClient = f.defaultClientFactory
	}
	return f
}

// WithIMAPDeleteAfterFetch toggles destructive IMAP behavior.
func WithIMAPDeleteAfterFetch(delete bool) IMAPFetcherOption {
	return func(f *IMAPFetcher) {
		f.deleteAfterFetch = delete
	}
}

// WithIMAPLogger overrides the logger used for connector diagnostics.
func WithIMAPLogger(logger *log.Logger) IMAPFetcherOption {
	return func(f *IMAPFetcher) {
		if logger != nil {
			f.logger = logger
		}
	}
}

// WithIMAPDialTimeout overrides the socket dial timeout.
func WithIMAPDialTimeout(timeout time.Duration) IMAPFetcherOption {
	return func(f *IMAPFetcher) {
		if timeout > 0 {
			f.dialTimeout = timeout
		}
	}
}

func withIMAPClientFactory(factory func(Account) (imapClient, error)) IMAPFetcherOption {
	return func(f *IMAPFetcher) {
		f.newClient = factory
	}
}

// WithIMAPFetchBatchSize bounds UIDs fetched per FETCH command.
func WithIMAPFetchBatchSize(n int) IMAPFetcherOption {
	return func(f *IMAPFetcher) {
		if n > 0 {
			f.fetchBatchSize = n
		}
	}
}

// WithIMAPMaxMessageSize bounds a single message body (<=0 disables).
func WithIMAPMaxMessageSize(n int64) IMAPFetcherOption {
	return func(f *IMAPFetcher) { f.maxMessageSize = n }
}

// WithIMAPMaxTotalSize bounds total body bytes delivered per Fetch (<=0 disables).
func WithIMAPMaxTotalSize(n int64) IMAPFetcherOption {
	return func(f *IMAPFetcher) { f.maxTotalSize = n }
}

// WithIMAPFetchTimeout bounds the whole Fetch operation (<=0 disables).
func WithIMAPFetchTimeout(timeout time.Duration) IMAPFetcherOption {
	return func(f *IMAPFetcher) {
		if timeout > 0 {
			f.fetchTimeout = timeout
		}
	}
}

// WithIMAPClock overrides the wall clock, primarily for tests.
func WithIMAPClock(now func() time.Time) IMAPFetcherOption {
	return func(f *IMAPFetcher) {
		if now != nil {
			f.now = now
		}
	}
}

// Name returns the connector identifier.
func (f *IMAPFetcher) Name() string {
	return "imap"
}

// Fetch drains an IMAP mailbox and hands each message to the provided handler.
func (f *IMAPFetcher) Fetch(ctx context.Context, account Account, handler Handler) error {
	if handler == nil {
		return errors.New("imap fetcher requires a handler")
	}
	if err := validateIMAPAccount(account); err != nil {
		return err
	}

	breakers := f.breakers
	if breakers == nil {
		breakers = circuitbreaker.DefaultRegistry()
	}
	done, cbErr := breakers.Get("imap", fmt.Sprintf("%s:%d", account.Host, account.Port)).Allow()
	if cbErr != nil {
		return fmt.Errorf("imap connect: %w", cbErr)
	}
	var protoErr error
	defer func() {
		done(protoErr)
	}()

	client, err := f.newClient(account)
	if err != nil {
		protoErr = fmt.Errorf("imap connect: %w", err)
		return protoErr
	}
	defer f.safeClose(client)

	if err := client.Login(account.Username, string(account.Password)).Wait(); err != nil {
		protoErr = fmt.Errorf("imap auth: %w", err)
		return protoErr
	}

	mailbox := account.IMAPFolder
	if mailbox == "" {
		mailbox = "INBOX"
	}
	if _, err := client.Select(mailbox, nil).Wait(); err != nil {
		protoErr = fmt.Errorf("imap select %s: %w", mailbox, err)
		return protoErr
	}

	searchData, err := client.UIDSearch(&imap.SearchCriteria{}, nil).Wait()
	if err != nil {
		protoErr = fmt.Errorf("imap search: %w", err)
		return protoErr
	}
	uids := searchData.AllUIDs()
	if len(uids) == 0 {
		done(nil)
		return nil
	}

	// Bound the whole fetch; the underlying client has no ctx, so the
	// deadline is enforced between batches and before each handler call.
	fetchCtx := ctx
	if f.fetchTimeout > 0 {
		var cancel context.CancelFunc
		fetchCtx, cancel = context.WithTimeout(ctx, f.fetchTimeout)
		defer cancel()
	}

	batchSize := f.fetchBatchSize
	if batchSize <= 0 {
		batchSize = DefaultIMAPFetchBatchSize
	}
	fetchOpts := &imap.FetchOptions{
		UID:          true,
		InternalDate: true,
		BodySection:  []*imap.FetchItemBodySection{{}},
	}

	var delivered []imap.UID
	var totalBytes int64
batchLoop:
	for start := 0; start < len(uids); start += batchSize {
		if err := fetchCtx.Err(); err != nil {
			return err
		}
		end := start + batchSize
		if end > len(uids) {
			end = len(uids)
		}
		batchSet := imap.UIDSetNum(uids[start:end]...)
		fetchBuffers, err := client.Fetch(batchSet, fetchOpts).Collect()
		if err != nil {
			protoErr = fmt.Errorf("imap fetch: %w", err)
			return protoErr
		}
		for _, buf := range fetchBuffers {
			if err := fetchCtx.Err(); err != nil {
				return err
			}
			body := buf.FindBodySection(&imap.FetchItemBodySection{})
			if body == nil {
				continue
			}
			uidStr := fmt.Sprintf("%d", buf.UID)
			if f.maxMessageSize > 0 && int64(len(body)) > f.maxMessageSize {
				if f.logger != nil {
					f.logger.Printf("imap fetch: skipping oversized message %s (%d bytes > %d)", uidStr, len(body), f.maxMessageSize)
				}
				continue
			}
			if f.maxTotalSize > 0 && totalBytes+int64(len(body)) > f.maxTotalSize {
				if f.logger != nil {
					f.logger.Printf("imap fetch: total size cap reached, stopping fetch")
				}
				break batchLoop
			}
			totalBytes += int64(len(body))
			received := buf.InternalDate
			if received.IsZero() {
				received = f.now()
			}
			msg := &FetchedMessage{
				Connector:  f.Name(),
				UID:        uidStr,
				RemoteID:   buildRemoteID(account, uidStr),
				ReceivedAt: received,
				SizeBytes:  int64(len(body)),
				Raw:        append([]byte(nil), body...),
				Metadata: map[string]string{
					"imap_uid":    uidStr,
					"imap_folder": mailbox,
				},
			}
			msg.WithAccount(account)
			if err := handler.Handle(fetchCtx, msg); err != nil {
				return fmt.Errorf("postmaster handler failed for %s: %w", uidStr, err)
			}
			delivered = append(delivered, buf.UID)
		}
	}
	// Downstream postmaster handler errors must not trip the IMAP circuit breaker.
	done(nil)

	if f.deleteAfterFetch && len(delivered) > 0 {
		// Only delete what was actually delivered; oversized / capped-out
		// messages stay in the mailbox for a later poll.
		deliveredSet := imap.UIDSetNum(delivered...)
		store := &imap.StoreFlags{Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagDeleted}}
		if err := client.Store(deliveredSet, store, nil).Close(); err != nil {
			return fmt.Errorf("imap store delete: %w", err)
		}
		if err := client.UIDExpunge(deliveredSet).Close(); err != nil {
			return fmt.Errorf("imap expunge: %w", err)
		}
	}

	if err := client.Logout().Wait(); err != nil {
		return fmt.Errorf("imap logout: %w", err)
	}

	return nil
}

func (f *IMAPFetcher) safeClose(client imapClient) {
	if client == nil {
		return
	}
	if err := client.Close(); err != nil && f.logger != nil {
		f.logger.Printf("imap close error: %v", err)
	}
}

func (f *IMAPFetcher) defaultClientFactory(account Account) (imapClient, error) {
	if account.Host == "" {
		return nil, errors.New("imap account missing host")
	}
	port := account.Port
	if port == 0 {
		if useIMAPTLS(account.Type) {
			port = 993
		} else {
			port = 143
		}
	}
	opts := &imapclient.Options{Dialer: &net.Dialer{Timeout: f.dialTimeout}}
	addr := fmt.Sprintf("%s:%d", account.Host, port)
	var client *imapclient.Client
	var err error
	if useIMAPTLS(account.Type) {
		client, err = imapclient.DialTLS(addr, opts)
	} else {
		client, err = imapclient.DialInsecure(addr, opts)
	}
	if err != nil {
		return nil, err
	}
	return &imapClientWrapper{Client: client}, nil
}

type imapClientWrapper struct{ *imapclient.Client }

func (w *imapClientWrapper) Login(username, password string) commandWaiter {
	return w.Client.Login(username, password)
}
func (w *imapClientWrapper) Logout() commandWaiter { return w.Client.Logout() }
func (w *imapClientWrapper) Select(mailbox string, options *imap.SelectOptions) selectWaiter {
	return w.Client.Select(mailbox, options)
}
func (w *imapClientWrapper) UIDSearch(criteria *imap.SearchCriteria, options *imap.SearchOptions) searchWaiter {
	return w.Client.UIDSearch(criteria, options)
}
func (w *imapClientWrapper) Fetch(numSet imap.NumSet, options *imap.FetchOptions) fetchWaiter {
	return w.Client.Fetch(numSet, options)
}
func (w *imapClientWrapper) Store(numSet imap.NumSet, store *imap.StoreFlags, options *imap.StoreOptions) fetchWaiter {
	return w.Client.Store(numSet, store, options)
}
func (w *imapClientWrapper) UIDExpunge(uids imap.UIDSet) expungeWaiter {
	return w.Client.UIDExpunge(uids)
}

func validateIMAPAccount(account Account) error {
	if account.Username == "" {
		return errors.New("imap account missing username")
	}
	if len(account.Password) == 0 {
		return errors.New("imap account missing password")
	}
	if !supportsIMAP(account.Type) {
		return fmt.Errorf("account type %s not supported by IMAP connector", account.Type)
	}
	return nil
}

func supportsIMAP(t string) bool {
	switch strings.ToLower(t) {
	case "imap", "imaps", "imap_tls", "imaps_tls", "imaptls":
		return true
	default:
		return false
	}
}

func useIMAPTLS(t string) bool {
	switch strings.ToLower(t) {
	case "imaps", "imap_tls", "imaps_tls", "imaptls":
		return true
	default:
		return false
	}
}

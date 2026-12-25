package connector

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/knadh/go-pop3"
	"github.com/stretchr/testify/require"
)

var imapAcc = Account{ID: 1, Type: "imap", Host: "mail.example", Username: "u", Password: []byte("p")}

func TestIMAPFetchStageErrors(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*fakeIMAPClient)
		want string
	}{
		{"fetch", func(c *fakeIMAPClient) { c.fetchErr = errors.New("boom") }, "imap fetch"},
		{"store delete", func(c *fakeIMAPClient) { c.storeErr = errors.New("boom") }, "imap store delete"},
		{"expunge", func(c *fakeIMAPClient) { c.expungeErr = errors.New("boom") }, "imap expunge"},
		{"logout", func(c *fakeIMAPClient) { c.logoutErr = errors.New("boom") }, "imap logout"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &fakeIMAPClient{uids: []imap.UID{11}, bodies: map[imap.UID][]byte{11: []byte("x")}}
			tc.mut(c)
			f := NewIMAPFetcher(withIMAPClientFactory(func(Account) (imapClient, error) { return c, nil }))
			err := f.Fetch(context.Background(), imapAcc, &recordingHandler{})
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestIMAPSkipsMessageWithoutBodySection(t *testing.T) {
	c := &fakeIMAPClient{
		uids:   []imap.UID{11, 12},
		bodies: map[imap.UID][]byte{12: []byte("real")},
		noBody: map[imap.UID]bool{11: true},
	}
	h := &recordingHandler{}
	f := NewIMAPFetcher(withIMAPClientFactory(func(Account) (imapClient, error) { return c, nil }))
	require.NoError(t, f.Fetch(context.Background(), imapAcc, h))
	require.Len(t, h.messages, 1)
	require.Equal(t, "12", h.messages[0].UID)
	// Only the delivered message is flagged for deletion.
	require.Equal(t, []imap.UID{12}, c.storeUIDs)
}

func TestIMAPCancelledContextStopsBeforeBatch(t *testing.T) {
	c := &fakeIMAPClient{uids: []imap.UID{11}, bodies: map[imap.UID][]byte{11: []byte("x")}}
	f := NewIMAPFetcher(withIMAPClientFactory(func(Account) (imapClient, error) { return c, nil }))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h := &recordingHandler{}
	require.ErrorIs(t, f.Fetch(ctx, imapAcc, h), context.Canceled)
	require.Empty(t, h.messages)
	require.Zero(t, c.fetchCalls)
}

func TestIMAPDefaultFactoryRequiresHost(t *testing.T) {
	f := NewIMAPFetcher()
	acc := imapAcc
	acc.Host = ""
	_, err := f.defaultClientFactory(acc)
	require.ErrorContains(t, err, "missing host")
	// End-to-end: Fetch surfaces the same failure as a connect error.
	require.ErrorContains(t, f.Fetch(context.Background(), acc, &recordingHandler{}), "imap connect")
}

func TestIMAPOptionGuards(t *testing.T) {
	f := NewIMAPFetcher(
		WithIMAPDialTimeout(0), WithIMAPDialTimeout(-time.Second),
		WithIMAPFetchTimeout(0), WithIMAPFetchBatchSize(0),
		WithIMAPLogger(nil), WithIMAPClock(nil),
	)
	require.Equal(t, 5*time.Second, f.dialTimeout)
	require.Equal(t, 2*time.Minute, f.fetchTimeout)
	require.Equal(t, DefaultIMAPFetchBatchSize, f.fetchBatchSize)
	require.NotNil(t, f.logger)
	require.NotNil(t, f.now)
	f2 := NewIMAPFetcher(WithIMAPDialTimeout(time.Second), WithIMAPFetchTimeout(time.Minute), WithIMAPFetchBatchSize(3))
	require.Equal(t, time.Second, f2.dialTimeout)
	require.Equal(t, time.Minute, f2.fetchTimeout)
	require.Equal(t, 3, f2.fetchBatchSize)
	var buf bytes.Buffer
	f3 := NewIMAPFetcher(WithIMAPLogger(log.New(&buf, "", 0)))
	require.Equal(t, &buf, f3.logger.Writer())
}

func TestPOP3RetrAndDeleteErrors(t *testing.T) {
	acc := Account{ID: 1, Type: "pop3", Host: "pop.example", Username: "u", Password: []byte("p")}
	newConn := func() *fakePOP3Conn {
		return &fakePOP3Conn{
			uidl: []pop3.MessageID{{ID: 1, UID: "u1", Size: 3}},
			raw:  map[int][]byte{1: []byte("abc")},
		}
	}
	f := NewPOP3Fetcher(withPOP3ConnFactory(func(Account) (pop3Connection, error) {
		c := newConn()
		c.retrErr = map[int]error{1: errors.New("connection reset")}
		return c, nil
	}))
	require.ErrorContains(t, f.Fetch(context.Background(), acc, &recordingHandler{}), "pop3 retr 1")

	f = NewPOP3Fetcher(withPOP3ConnFactory(func(Account) (pop3Connection, error) {
		c := newConn()
		c.deleErr = errors.New("no delete")
		return c, nil
	}))
	require.ErrorContains(t, f.Fetch(context.Background(), acc, &recordingHandler{}), "pop3 delete 1")
}

func TestPOP3CancelledContextAndEmptyMailbox(t *testing.T) {
	acc := Account{ID: 1, Type: "pop3", Host: "pop.example", Username: "u", Password: []byte("p")}
	f := NewPOP3Fetcher(withPOP3ConnFactory(func(Account) (pop3Connection, error) {
		return &fakePOP3Conn{uidl: []pop3.MessageID{{ID: 1, UID: "u1", Size: 3}}, raw: map[int][]byte{1: []byte("abc")}}, nil
	}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, f.Fetch(ctx, acc, &recordingHandler{}), context.Canceled)

	// Uidl and List both empty: clean no-op, handler never invoked.
	empty := NewPOP3Fetcher(withPOP3ConnFactory(func(Account) (pop3Connection, error) {
		return &fakePOP3Conn{}, nil
	}))
	h := &recordingHandler{}
	require.NoError(t, empty.Fetch(context.Background(), acc, h))
	require.Empty(t, h.messages)
}

func TestPOP3DefaultFactoryRequiresHostAndOptionGuards(t *testing.T) {
	f := NewPOP3Fetcher()
	acc := Account{Type: "pop3", Username: "u", Password: []byte("p")}
	_, err := f.defaultConnFactory(acc)
	require.ErrorContains(t, err, "missing host")

	f2 := NewPOP3Fetcher(WithPOP3DialTimeout(0), WithPOP3FetchTimeout(0), WithPOP3Logger(nil), WithPOP3Clock(nil))
	require.Equal(t, 5*time.Second, f2.dialTimeout)
	require.Equal(t, 2*time.Minute, f2.fetchTimeout)
	require.NotNil(t, f2.logger)
	require.NotNil(t, f2.now)
	f3 := NewPOP3Fetcher(WithPOP3DialTimeout(time.Second), WithPOP3FetchTimeout(time.Minute))
	require.Equal(t, time.Second, f3.dialTimeout)
	require.Equal(t, time.Minute, f3.fetchTimeout)
}

func TestPOP3DeadlineDialerAppliesDeadline(t *testing.T) {
	// A dial to a closed loopback port fails fast; the deadline wrapper must
	// not swallow or mask the underlying error.
	d := &pop3DeadlineDialer{dialer: &net.Dialer{Timeout: time.Second}, deadline: time.Minute}
	_, err := d.Dial("tcp", "127.0.0.1:1")
	require.Error(t, err)
}

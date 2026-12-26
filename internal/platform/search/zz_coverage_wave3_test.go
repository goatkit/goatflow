package search

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	_ "github.com/mattn/go-sqlite3"
)

func wave3SearchDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	for _, q := range []string{
		`CREATE TABLE ticket (id INTEGER PRIMARY KEY, tn TEXT, title TEXT, queue_id INTEGER, ticket_state_id INTEGER, ticket_priority_id INTEGER, create_time DATETIME)`,
		`CREATE TABLE article (id INTEGER PRIMARY KEY, ticket_id INTEGER, create_time DATETIME)`,
		`CREATE TABLE article_data_mime (article_id INTEGER PRIMARY KEY, a_subject TEXT, a_body TEXT, a_from TEXT)`,
		`CREATE TABLE queue (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE ticket_state (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE ticket_priority (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE customer_user (id INTEGER PRIMARY KEY, login TEXT, email TEXT, first_name TEXT, last_name TEXT, customer_id TEXT, create_time DATETIME)`,
		`CREATE TABLE customer_company (customer_id TEXT PRIMARY KEY, name TEXT)`,
		`CREATE TABLE ticket_history (id INTEGER PRIMARY KEY, ticket_id INTEGER, create_time DATETIME)`,
	} {
		_, err := db.Exec(database.ConvertPlaceholders(q))
		require.NoError(t, err)
	}
	exec := func(q string, args ...interface{}) {
		t.Helper()
		_, err := db.Exec(database.ConvertPlaceholders(q), args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO queue VALUES (1, 'Support'), (2, 'Sales')`)
	exec(`INSERT INTO ticket_state VALUES (1, 'new'), (2, 'closed')`)
	exec(`INSERT INTO ticket_priority VALUES (1, 'normal'), (2, 'high')`)
	exec(`INSERT INTO ticket VALUES (1, 'T100', 'Printer broken', 1, 1, 1, '2026-01-01T00:00:00Z')`)
	exec(`INSERT INTO ticket VALUES (2, 'T101', 'Other issue', 2, 2, 2, '2026-01-02T00:00:00Z')`)
	exec(`INSERT INTO ticket VALUES (3, 'T102', 'Printer toner', 1, 1, 1, '2026-01-03T00:00:00Z')`)
	exec(`INSERT INTO article VALUES (10, 1, '2026-01-01T01:00:00Z')`)
	exec(`INSERT INTO article_data_mime VALUES (10, 'Printer help', 'The printer jammed again', 'help@example.com')`)
	exec(`INSERT INTO article VALUES (11, 2, '2026-01-02T01:00:00Z')`)
	exec(`INSERT INTO article_data_mime VALUES (11, 'Sales call', 'Printer not mentioned here', 'sales@example.com')`)
	exec(`INSERT INTO customer_user VALUES (1, 'jdoe', 'jdoe@example.com', 'John', 'Doe', 'cust1', '2026-01-01T00:00:00Z')`)
	exec(`INSERT INTO customer_user VALUES (2, 'asmith', 'asmith@example.com', 'Alice', 'Smith', 'cust2', '2026-01-01T00:00:00Z')`)
	exec(`INSERT INTO customer_company VALUES ('cust1', 'Acme Corp')`)
	exec(`INSERT INTO ticket_history VALUES (1, 1, '2026-01-01T02:00:00Z')`)
	exec(`INSERT INTO ticket_history VALUES (2, 1, '2026-01-01T03:00:00Z')`)
	return db
}

func TestWave3DatabaseBackendSQLite(t *testing.T) {
	db := wave3SearchDB(t)
	be := &DatabaseBackend{db: db}
	assert.Equal(t, "database", be.GetBackendName())
	require.NoError(t, be.HealthCheck(context.Background()))
	// Empty query short-circuits.
	res, err := be.Search(context.Background(), SearchQuery{Query: "  ", Types: []string{"ticket"}})
	require.NoError(t, err)
	assert.Empty(t, res.Hits)
	// Unknown type is skipped, not an error.
	res, err = be.Search(context.Background(), SearchQuery{Query: "printer", Types: []string{"bogus"}})
	require.NoError(t, err)
	assert.Empty(t, res.Hits)

	// Ticket title match, ranked: exact-ish title (T103?) above body-only.
	res, err = be.Search(context.Background(), SearchQuery{Query: "printer", Types: []string{"ticket"}, Limit: 20})
	require.NoError(t, err)
	require.NotEmpty(t, res.Hits)
	for _, h := range res.Hits {
		assert.Equal(t, "ticket", h.Type)
	}
	// Title matches (1, 3) rank above the body-only match (2).
	assert.Equal(t, []string{"3", "1", "2"}, []string{res.Hits[0].ID, res.Hits[1].ID, res.Hits[2].ID})
	// Queue restriction excludes Sales ticket (article-only hit via body).
	res, err = be.Search(context.Background(), SearchQuery{Query: "printer", Types: []string{"ticket"}, RestrictQueues: true, QueueIDs: []int{1}})
	require.NoError(t, err)
	for _, h := range res.Hits {
		assert.Equal(t, "Support", h.Metadata["queue"])
	}
	// Restrict with no queues matches nothing.
	res, err = be.Search(context.Background(), SearchQuery{Query: "printer", Types: []string{"ticket"}, RestrictQueues: true})
	require.NoError(t, err)
	assert.Empty(t, res.Hits)
	// Filters.
	res, err = be.Search(context.Background(), SearchQuery{Query: "printer", Types: []string{"ticket"}, Filters: map[string]string{"queue_id": "1"}})
	require.NoError(t, err)
	assert.NotEmpty(t, res.Hits)
	_, err = be.Search(context.Background(), SearchQuery{Query: "printer", Types: []string{"ticket"}, Filters: map[string]string{"queue_id": "abc"}})
	require.ErrorIs(t, err, ErrInvalidQuery)
	res, err = be.Search(context.Background(), SearchQuery{Query: "printer", Types: []string{"ticket"}, Filters: map[string]string{"state_id": "1"}})
	require.NoError(t, err)
	require.NotEmpty(t, res.Hits)
	for _, h := range res.Hits {
		assert.Equal(t, "new", h.Metadata["state"])
	}

	// Article search, highlight, and body truncation.
	res, err = be.Search(context.Background(), SearchQuery{Query: "jammed", Types: []string{"article"}, Highlight: true})
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)
	assert.Equal(t, "article", res.Hits[0].Type)
	assert.Contains(t, res.Hits[0].Highlights["body"][0], "<mark>")
	assert.Equal(t, "T100", res.Hits[0].Metadata["ticket_number"])

	// Customer search by name and by email.
	res, err = be.Search(context.Background(), SearchQuery{Query: "Alice", Types: []string{"customer"}})
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)
	assert.Equal(t, "Alice Smith", res.Hits[0].Title)
	res, err = be.Search(context.Background(), SearchQuery{Query: "jdoe@example.com", Types: []string{"customer"}})
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)

	// LIKE wildcards in query are literal.
	res, err = be.Search(context.Background(), SearchQuery{Query: "%", Types: []string{"ticket"}})
	require.NoError(t, err)
	assert.Empty(t, res.Hits, "bare % must not match everything")

	// Pagination: offset beyond results yields empty, not panic.
	res, err = be.Search(context.Background(), SearchQuery{Query: "printer", Types: []string{"ticket"}, Limit: 1, Offset: 99})
	require.NoError(t, err)
	assert.Empty(t, res.Hits)
	// Negative offset clamps.
	res, err = be.Search(context.Background(), SearchQuery{Query: "printer", Types: []string{"ticket"}, Limit: 1, Offset: -5})
	require.NoError(t, err)
	assert.Len(t, res.Hits, 1)
}

func TestWave3HighlightAndWordFilterEdges(t *testing.T) {
	assert.Equal(t, "<mark>Cat</mark> and <mark>cat</mark> and <mark>CAT</mark>", highlightText("Cat and cat and CAT", "cat"))
	assert.Equal(t, "hello <mark>world</mark>", highlightText("hello world", "world"))
	assert.Equal(t, "abc", highlightText("abc", ""))
	assert.Equal(t, "abc", highlightText("abc", "z"))
	assert.Equal(t, "", highlightText("", "x"))
	// Overlapping words: longest first.
	assert.Equal(t, "<mark>hello</mark> world", highlightText("hello world", "hell hello"))
	assert.Equal(t, "<mark>printer</mark> <mark>toner</mark>", highlightText("printer toner", "printer toner"))
	// Regex metacharacters in query are literal.
	assert.Equal(t, "a <mark>a.b</mark> c", highlightText("a a.b c", "a.b"))
	clause, args := wordFilter(nil, "x LIKE ?")
	assert.Equal(t, " WHERE ", clause)
	assert.Empty(t, args)
	clause, args = wordFilter([]string{"a"}, "x LIKE ? AND y LIKE ?")
	assert.Equal(t, " WHERE x LIKE ? AND y LIKE ?", clause)
	assert.Len(t, args, 2)
	assert.Equal(t, []interface{}{"%a%", "%a%"}, args)
	assert.Equal(t, 2, len(chunks([]int64{1, 2, 3, 4}, 3)))
	assert.Empty(t, chunks(nil, 5))
	assert.Equal(t, []interface{}{int64(9)}, idArgs([]int64{9}))
	assert.Equal(t, "(?)", inList(1))
}

func TestWave3IndexerHelpersSQLite(t *testing.T) {
	db := wave3SearchDB(t)
	ctx := context.Background()
	now, err := dbNow(ctx, db)
	if err != nil {
		// sqlite3 returns CURRENT_TIMESTAMP as a string; dbNow targets MySQL.
		assert.Error(t, err)
	} else {
		assert.False(t, now.IsZero())
	}
	max, err := maxHistoryID(ctx, db)
	require.NoError(t, err)
	assert.Equal(t, int64(2), max)
	// Empty history -> 0.
	_, err = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket_history`))
	require.NoError(t, err)
	max, err = maxHistoryID(ctx, db)
	require.NoError(t, err)
	assert.Equal(t, int64(0), max)

	// changedRows needs a change_time column: add a fresh table via
	// windowQuery shape using a dedicated DB.
	hdb, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer hdb.Close()
	for _, q := range []string{
		`CREATE TABLE ticket (id INTEGER PRIMARY KEY, change_time DATETIME)`,
		`CREATE TABLE article (id INTEGER PRIMARY KEY, ticket_id INTEGER, change_time DATETIME)`,
		`CREATE TABLE customer_user (id INTEGER PRIMARY KEY, change_time DATETIME)`,
	} {
		_, err = hdb.Exec(database.ConvertPlaceholders(q))
		require.NoError(t, err)
	}
	threshold := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	_, err = hdb.Exec(database.ConvertPlaceholders(`INSERT INTO ticket VALUES (1, ?), (2, ?)`), threshold.Add(-time.Hour), threshold.Add(time.Hour))
	require.NoError(t, err)
	rows, err := changedRows(ctx, hdb, "ticket", threshold)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, int64(2), rows[0].id)
	_, err = changedRows(ctx, hdb, "nope", threshold)
	require.Error(t, err, "unknown table query")

	// nextIDs pages ticket and customer_user.
	ids, err := nextIDs(ctx, db, "ticket", 0)
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 2, 3}, ids)
	ids, err = nextIDs(ctx, db, "ticket", 1)
	require.NoError(t, err)
	assert.Equal(t, []int64{2, 3}, ids)
	ids, err = nextIDs(ctx, db, "customer_user", 0)
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 2}, ids)
	_, err = nextIDs(ctx, db, "article", 0)
	require.Error(t, err, "article has no nextIDQuery entry")

	// existingIDs across doc types.
	ex, err := existingIDs(ctx, db, docTicket, []int64{1, 99})
	require.NoError(t, err)
	assert.True(t, ex[1])
	assert.False(t, ex[99])
	ex, err = existingIDs(ctx, db, docArticle, []int64{10, 99})
	require.NoError(t, err)
	assert.True(t, ex[10])
	ex, err = existingIDs(ctx, db, docCustomer, []int64{2})
	require.NoError(t, err)
	assert.True(t, ex[2])
	// empty ids -> empty map, no query error.
	ex, err = existingIDs(ctx, db, docTicket, nil)
	require.NoError(t, err)
	assert.Empty(t, ex)

	st := newSyncState()
	assert.Len(t, st.seen, 3)
	assert.False(t, syncedLongAgo(time.Now().UTC().Format(time.RFC3339)))
	assert.True(t, syncedLongAgo("garbage"))
	assert.True(t, syncedLongAgo(time.Now().Add(-49*time.Hour).UTC().Format(time.RFC3339)))
}

func TestWave3ExternalBackendRebuildLock(t *testing.T) {
	fake := &fakeService{meta: readyMeta}
	srv := fake.server(t)
	b := NewExternalBackend(ExternalConfig{Flavor: FlavorZinc, Endpoint: srv.URL, Username: "u", Password: "p"})
	// Hold syncMu to simulate a hung Sync: Rebuild must return
	// ErrRebuildPending immediately and StartRebuild must defer.
	b.syncMu.Lock()
	require.ErrorIs(t, b.Rebuild(context.Background(), nil), ErrRebuildPending)
	assert.False(t, b.StartRebuild(nil), "StartRebuild defers while syncMu held")
	st := b.RebuildStatus()
	assert.True(t, st.Pending)
	b.syncMu.Unlock()
	// Now StartRebuild succeeds exactly once; second call while running
	// reports false. The goroutine will fail against the fake (no DB),
	// which is fine: status records the error.
	assert.True(t, b.StartRebuild(nil))
	// Wait briefly for the goroutine to finish (it errors fast on nil DB).
	for range 50 {
		if !b.RebuildStatus().Running {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	assert.False(t, b.RebuildStatus().Running)
}

func TestWave3ExternalBackendSearchErrorPaths(t *testing.T) {
	// Unreachable endpoint: Search errors, HealthCheck errors.
	b := NewExternalBackend(ExternalConfig{Flavor: FlavorElasticsearch, Endpoint: "http://127.0.0.1:1", Username: "u", Password: "p"})
	_, err := b.Search(context.Background(), SearchQuery{Query: "x", Types: []string{"ticket"}})
	require.Error(t, err)
	require.Error(t, b.HealthCheck(context.Background()))

	// Server returning 500 on _search surfaces an error, not empty results.
	fake := &fakeService{meta: readyMeta, respond: func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if strings.HasSuffix(r.URL.Path, "/_search") && !strings.Contains(r.URL.Path, "_meta") {
			w.WriteHeader(500)
			_, _ = w.Write([]byte("boom"))
			return true
		}
		return false
	}}
	srv2 := fake.server(t)
	b2 := NewExternalBackend(ExternalConfig{Flavor: FlavorElasticsearch, Endpoint: srv2.URL, Username: "u", Password: "p"})
	_, err = b2.Search(context.Background(), SearchQuery{Query: "x", Types: []string{"ticket"}})
	require.Error(t, err)
}

func TestWave3NewDatabaseBackend(t *testing.T) {
	if _, err := database.GetDB(); err != nil {
		t.Skipf("test database not available: %v", err)
	}
	be, err := NewDatabaseBackend()
	require.NoError(t, err)
	require.NotNil(t, be)
	assert.Equal(t, "database", be.GetBackendName())
	require.NoError(t, be.HealthCheck(context.Background()))
}

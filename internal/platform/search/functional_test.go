package search

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	_ "github.com/mattn/go-sqlite3"
)

func newSearchDB(t *testing.T) *DatabaseBackend {
	t.Helper()
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	stmts := []string{
		`CREATE TABLE ticket (id INTEGER PRIMARY KEY, tn TEXT, title TEXT, queue_id INTEGER, ticket_state_id INTEGER, ticket_priority_id INTEGER, create_time DATETIME)`,
		`CREATE TABLE queue (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE ticket_state (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE ticket_priority (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE article (id INTEGER PRIMARY KEY, ticket_id INTEGER)`,
		`CREATE TABLE article_data_mime (article_id INTEGER, a_subject TEXT, a_body TEXT)`,
		`CREATE TABLE customer_user (id INTEGER PRIMARY KEY, login TEXT, email TEXT, first_name TEXT, last_name TEXT, create_time DATETIME, customer_id TEXT)`,
		`CREATE TABLE customer_company (customer_id TEXT PRIMARY KEY, name TEXT)`,
		`INSERT INTO queue VALUES (1,'Support'),(2,'Sales')`,
		`INSERT INTO ticket_state VALUES (1,'Open')`,
		`INSERT INTO ticket_priority VALUES (1,'Normal')`,
		`INSERT INTO ticket VALUES (1,'202601010001','Printer broken',1,1,1,'2026-01-01 10:00:00'),(2,'202601010002','printer jam',2,1,1,'2026-01-01 11:00:00'),(3,'202601010003','100% coverage report',1,1,1,'2026-01-01 12:00:00')`,
		`INSERT INTO article VALUES (10, 3)`,
		`INSERT INTO article_data_mime VALUES (10,'Quarterly numbers','all covered')`,
		`INSERT INTO customer_user VALUES (1,'alice','alice@example.test','Alice','A','2026-01-01 10:00:00','acme'),(2,'bob','bob@example.test','Bob','B','2026-01-01 10:00:00','beta')`,
		`INSERT INTO customer_company VALUES ('acme','Acme'),('beta','Beta')`,
	}
	for _, s := range stmts {
		// sql-converted: statements are static literals from the slice above
		_, err := db.Exec(database.ConvertPlaceholders(s))
		require.NoError(t, err, s)
	}
	return &DatabaseBackend{db: db}
}

func TestDatabaseBackendTicketSearchRankingAndFilters(t *testing.T) {
	be := newSearchDB(t)
	ctx := context.Background()
	res, err := be.Search(ctx, SearchQuery{Query: "printer", Types: []string{"ticket"}})
	require.NoError(t, err)
	require.Len(t, res.Hits, 2)
	// Exact-title match ("printer jam" is a title substring; both rank by
	// score then id desc) — the important observable: both found, total 2.
	assert.Equal(t, 2, res.TotalHits)
	assert.Equal(t, "ticket", res.Hits[0].Type)

	// Queue restriction excludes Sales tickets.
	res, err = be.Search(ctx, SearchQuery{Query: "printer", Types: []string{"ticket"}, RestrictQueues: true, QueueIDs: []int{1}})
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)
	assert.Equal(t, "202601010001", res.Hits[0].Metadata["ticket_number"])

	// Restricted with no queues matches nothing, not everything.
	res, err = be.Search(ctx, SearchQuery{Query: "printer", Types: []string{"ticket"}, RestrictQueues: true})
	require.NoError(t, err)
	assert.Empty(t, res.Hits)

	// queue_id filter.
	res, err = be.Search(ctx, SearchQuery{Query: "printer", Types: []string{"ticket"}, Filters: map[string]string{"queue_id": "2"}})
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)
	assert.Equal(t, "202601010002", res.Hits[0].Metadata["ticket_number"])
	_, err = be.Search(ctx, SearchQuery{Query: "printer", Types: []string{"ticket"}, Filters: map[string]string{"queue_id": "x"}})
	require.ErrorIs(t, err, ErrInvalidQuery)

	// Empty query returns no hits without erroring.
	res, err = be.Search(ctx, SearchQuery{Query: "  ", Types: []string{"ticket"}})
	require.NoError(t, err)
	assert.Empty(t, res.Hits)

	// '%' in the query is a literal, not a wildcard: only the 100% ticket.
	res, err = be.Search(ctx, SearchQuery{Query: "100%", Types: []string{"ticket"}})
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)
	assert.Equal(t, "202601010003", res.Hits[0].Metadata["ticket_number"])

	require.NoError(t, be.HealthCheck(ctx))
	assert.Equal(t, "database", be.GetBackendName())
}

func TestSearchHelpers(t *testing.T) {
	assert.Equal(t, "(?, ?, ?)", inList(3))
	assert.Equal(t, "(?)", inList(1))
	assert.Equal(t, []interface{}{int64(1), int64(2)}, idArgs([]int64{1, 2}))
	assert.Equal(t, "42", idString(42))
	assert.Equal(t, [][]int64{{1, 2}, {3}}, chunks([]int64{1, 2, 3}, 2))
	assert.Empty(t, chunks(nil, 2))
	assert.Equal(t, "%50!%!_x%", containsPattern("50%_x"))
	// wordFilter binds one copy of the pattern per '?' in the clause.
	clause, args := wordFilter([]string{"a", "b"}, "LOWER(x) LIKE ?")
	assert.Equal(t, " WHERE LOWER(x) LIKE ? AND LOWER(x) LIKE ?", clause)
	assert.Equal(t, []interface{}{"%a%", "%b%"}, args)
	_, args = queueFilter(SearchQuery{})
	assert.Nil(t, args)
	clause, args = queueFilter(SearchQuery{RestrictQueues: true})
	assert.Equal(t, " AND 1 = 0", clause)
	assert.Nil(t, args)
	clause, args = queueFilter(SearchQuery{RestrictQueues: true, QueueIDs: []int{1, 2}})
	assert.Contains(t, clause, "IN (?, ?)")
	assert.Equal(t, []interface{}{1, 2}, args)
	assert.Contains(t, highlightText("Hello hello", "hello"), "<mark>hello</mark>")
	assert.Equal(t, "ab...", truncate("abcdef", 2))
	assert.Equal(t, "abc", truncate("abc", 5))
	assert.True(t, (&ServiceError{Backend: "zinc", Reason: "down", Err: context.Canceled}).Unwrap() == context.Canceled)
}

func TestConfigFromEnvFunctional(t *testing.T) {
	t.Setenv("SEARCH_BACKEND", "")
	cfg, err := ConfigFromEnv()
	require.NoError(t, err)
	assert.Nil(t, cfg)
	t.Setenv("SEARCH_BACKEND", "bogus")
	_, err = ConfigFromEnv()
	require.ErrorContains(t, err, "not supported")
	t.Setenv("SEARCH_BACKEND", "zinc")
	_, err = ConfigFromEnv()
	require.ErrorContains(t, err, "ZINC_ENDPOINT")
	t.Setenv("ZINC_ENDPOINT", "http://zinc.example:9200/")
	t.Setenv("ZINC_USER", "admin")
	cfg, err = ConfigFromEnv()
	require.NoError(t, err)
	assert.Equal(t, "http://zinc.example:9200", cfg.Endpoint)
	assert.Equal(t, "zinc", cfg.Flavor)
}

// An unbuilt index (no meta document) must report ErrIndexNotReady, and a
// meta document with a different schema version must not be trusted.
func TestExternalHealthCheckRequiresReadyMeta(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// indexExists probe for the meta index: HEAD-style request.
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req map[string]interface{}
		_ = json.Unmarshal(body, &req)
		if _, ok := req["query"].(map[string]interface{})["ids"]; ok {
			// Meta doc found but schema 99, not current.
			_, _ = w.Write([]byte(`{"hits":{"total":{"value":1},"hits":[{"_id":"state","_source":{"schema_version":99,"ready":"true"}}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"hits":{"total":{"value":0},"hits":[]}}`))
	}))
	defer srv.Close()

	b := NewExternalBackend(ExternalConfig{Flavor: "zinc", Endpoint: srv.URL})
	assert.Equal(t, "zinc", b.GetBackendName())
	require.ErrorIs(t, b.HealthCheck(context.Background()), ErrIndexNotReady)

	// Oversized result window is rejected before any backend call.
	_, err := b.Search(context.Background(), SearchQuery{Query: "x", Limit: 10001})
	require.ErrorIs(t, err, ErrInvalidQuery)
	_, err = b.Search(context.Background(), SearchQuery{Query: "x", Filters: map[string]string{"queue_id": "x"}})
	require.ErrorIs(t, err, ErrInvalidQuery)

	filters, err := ticketFilters(map[string]string{"state_id": "2"})
	require.NoError(t, err)
	assert.Len(t, filters, 1)
	assert.True(t, (&metaState{Ready: "true", SchemaVersion: schemaVersion}).usable())
	assert.False(t, (&metaState{Ready: "false", SchemaVersion: schemaVersion}).usable())
	assert.False(t, (*metaState)(nil).usable())
	qJSON, _ := json.Marshal(buildQuery("ticket", []string{"printer"}, nil, 10))
	assert.Contains(t, string(qJSON), `"query":"printer"`)
	assert.Contains(t, string(qJSON), `"boost":4`)
}

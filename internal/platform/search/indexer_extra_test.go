package search

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	_ "github.com/mattn/go-sqlite3"
)

func newIndexerDB(t *testing.T) *sql.DB {
	t.Helper()
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	for _, s := range []string{
		`CREATE TABLE ticket (id INTEGER PRIMARY KEY, tn TEXT, title TEXT, queue_id INTEGER, ticket_state_id INTEGER, ticket_priority_id INTEGER, create_time DATETIME, change_time DATETIME)`,
		`CREATE TABLE queue (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE ticket_state (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE ticket_priority (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE article (id INTEGER PRIMARY KEY, ticket_id INTEGER, create_time DATETIME, change_time DATETIME)`,
		`CREATE TABLE article_data_mime (article_id INTEGER, a_subject TEXT, a_body TEXT, a_from TEXT)`,
		`CREATE TABLE customer_user (id INTEGER PRIMARY KEY, login TEXT, email TEXT, first_name TEXT, last_name TEXT, create_time DATETIME, customer_id TEXT, change_time DATETIME)`,
		`CREATE TABLE customer_company (customer_id TEXT PRIMARY KEY, name TEXT)`,
		`CREATE TABLE ticket_history (id INTEGER PRIMARY KEY, create_time DATETIME)`,
		`INSERT INTO queue VALUES (1,'Support')`,
		`INSERT INTO ticket_state VALUES (1,'Open')`,
		`INSERT INTO ticket_priority VALUES (1,'Normal')`,
		`INSERT INTO ticket VALUES (1,'T-1','Printer',1,1,1,'2026-01-01 10:00:00','2026-01-01 10:00:00'),(2,'T-2','Toner',1,1,1,'2026-01-01 11:00:00','2026-01-01 11:00:00')`,
		`INSERT INTO article VALUES (10,1,'2026-01-01 10:01:00','2026-01-01 10:01:00'),(11,1,'2026-01-01 10:02:00','2026-01-01 10:02:00')`,
		`INSERT INTO article_data_mime VALUES (10,'Subj','Body text','a@x.test'),(11,'Subj2','Body2','b@x.test')`,
		`INSERT INTO customer_user VALUES (1,'alice','a@x.test','Alice','A','2026-01-01 10:00:00','acme','2026-01-01 10:00:00')`,
		`INSERT INTO customer_company VALUES ('acme','Acme Inc')`,
		`INSERT INTO ticket_history VALUES (1,'2026-01-01 10:00:00'),(5,'2026-01-02 10:00:00')`,
	} {
		// sql-converted: statements are static literals from the slice above
		_, err := db.Exec(database.ConvertPlaceholders(s))
		require.NoError(t, err, s)
	}
	return db
}

func TestLoadTicketsAssemblesArticlesText(t *testing.T) {
	db := newIndexerDB(t)
	tickets, articles, err := loadTickets(context.Background(), db, []int64{1, 99})
	require.NoError(t, err)
	require.Len(t, tickets, 1)
	assert.Equal(t, "Support", tickets[1].Queue)
	assert.Contains(t, tickets[1].Articles, "Subj\nBody text\n")
	assert.Len(t, articles, 2)
	assert.Equal(t, int64(1), articles[0].TicketID)
	assert.Equal(t, "T-1", articles[0].TicketNumber)
	assert.Equal(t, "Printer", articles[0].TicketTitle)
	// Missing ids are simply absent, not errors.
	_, articles, err = loadTickets(context.Background(), db, []int64{99})
	require.NoError(t, err)
	assert.Empty(t, articles)
}

func TestIndexerRowHelpers(t *testing.T) {
	db := newIndexerDB(t)
	ctx := context.Background()

	rows, err := changedRows(ctx, db, "ticket", time.Date(2026, 1, 1, 10, 30, 0, 0, time.UTC))
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, int64(2), rows[0].id)
	_, err = changedRows(ctx, db, "unknown_table", time.Now())
	require.Error(t, err, "unknown table key must error, not silently return empty")

	maxID, err := maxHistoryID(ctx, db)
	require.NoError(t, err)
	assert.Equal(t, int64(5), maxID)

	ids, err := nextIDs(ctx, db, "ticket", 1)
	require.NoError(t, err)
	assert.Equal(t, []int64{2}, ids)
	ids, err = nextIDs(ctx, db, "ticket", 0)
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 2}, ids)

	existing, err := existingIDs(ctx, db, "ticket", []int64{1, 99})
	require.NoError(t, err)
	assert.True(t, existing[1])
	assert.False(t, existing[99])
	existing, err = existingIDs(ctx, db, "article", []int64{10, 99})
	require.NoError(t, err)
	assert.True(t, existing[10])

	b := &ExternalBackend{}
	require.NoError(t, b.initHistoryCursor(ctx, db, time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)))
	assert.Equal(t, int64(4), b.sync.historyCursor, "first entry at/after threshold is 5, cursor sits before it")
	require.NoError(t, b.initHistoryCursor(ctx, db, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)))
	assert.Equal(t, int64(5), b.sync.historyCursor, "no entries in window: cursor at max id")

	assert.False(t, syncedLongAgo(time.Now().UTC().Format(time.RFC3339)))
	assert.True(t, syncedLongAgo("not-a-time"))
	assert.True(t, syncedLongAgo(time.Now().Add(-48*time.Hour).UTC().Format(time.RFC3339)))

	assert.Equal(t, [][]int64{{1, 2}, {3}}, chunks([]int64{1, 2, 3}, 2))
	assert.Equal(t, "(?, ?, ?)", inList(3))
}

func TestDBNowScansDatabaseClock(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	want := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	mock.ExpectQuery("SELECT CURRENT_TIMESTAMP").WillReturnRows(sqlmock.NewRows([]string{"CURRENT_TIMESTAMP"}).AddRow(want))
	got, err := dbNow(context.Background(), db)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestBulkToItemFailureAndSuccess(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		if strings.Contains(string(raw), `"_id":"bad"`) {
			_, _ = io.WriteString(w, `{"errors":true,"items":[{"index":{"_id":"bad","status":400,"error":"bad doc"}}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"errors":false,"items":[]}`)
	}))
	defer srv.Close()
	b := NewExternalBackend(ExternalConfig{Flavor: FlavorZinc, Endpoint: srv.URL})
	require.NoError(t, b.bulk(context.Background(), []bulkOp{
		{docType: docTicket, id: "1", doc: map[string]string{"title": "ok"}},
		{docType: docTicket, id: "2"}, // nil doc: delete
	}))
	require.Len(t, bodies, 1)
	assert.Contains(t, bodies[0], `"delete"`)
	assert.Contains(t, bodies[0], `"goatflow_ticket"`)

	err := b.bulk(context.Background(), []bulkOp{{docType: docTicket, id: "bad", doc: map[string]string{"x": "y"}}})
	require.Error(t, err)
	assert.ErrorIs(t, err, errBulk)
	assert.Contains(t, err.Error(), "indexing failed")
}

func TestScanIDsPagesByGt(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]interface{}
		_ = json.Unmarshal(raw, &body)
		filter := body["query"].(map[string]interface{})["bool"].(map[string]interface{})["filter"].([]interface{})[0].(map[string]interface{})
		gt := filter["range"].(map[string]interface{})["ticket_id"].(map[string]interface{})["gt"].(float64)
		requests++
		if gt < 0 {
			_, _ = io.WriteString(w, `{"hits":{"total":{"value":2},"hits":[
				{"_id":"5","_source":{"ticket_id":5}},
				{"_id":"7","_source":{"ticket_id":7}}]}}`)
			return
		}
		_, _ = io.WriteString(w, `{"hits":{"total":{"value":0},"hits":[]}}`)
	}))
	defer srv.Close()
	b := NewExternalBackend(ExternalConfig{Flavor: FlavorZinc, Endpoint: srv.URL})
	var got []indexedDoc
	require.NoError(t, b.scanIDs(context.Background(), docTicket, nil, func(page []indexedDoc) error {
		got = append(got, page...)
		return nil
	}))
	assert.Equal(t, []indexedDoc{{id: 5, ticketID: 5}, {id: 7, ticketID: 7}}, got)
	assert.Equal(t, 1, requests, "a page smaller than dbBatch ends the scan")
}

func TestReconcileDeletesStaleDocuments(t *testing.T) {
	db := newIndexerDB(t)
	var bulkBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/_search") {
			// One stale document (id 99, no DB row) then an empty page.
			if !strings.Contains(string(raw), `"gt":-1`) && !strings.Contains(string(raw), `"gt": -1`) {
				_, _ = io.WriteString(w, `{"hits":{"total":{"value":0},"hits":[]}}`)
				return
			}
			_, _ = io.WriteString(w, `{"hits":{"total":{"value":1},"hits":[{"_id":"99","_source":{"ticket_id":99}}]}}`)
			return
		}
		bulkBody = string(raw)
		_, _ = io.WriteString(w, `{"errors":false,"items":[]}`)
	}))
	defer srv.Close()
	b := NewExternalBackend(ExternalConfig{Flavor: FlavorZinc, Endpoint: srv.URL})
	require.NoError(t, b.reconcile(context.Background(), db, docTicket))
	assert.Contains(t, bulkBody, `"delete"`)
	assert.Contains(t, bulkBody, `"goatflow_ticket"`)
	assert.Contains(t, bulkBody, `"99"`)
}

func TestIndexCustomersIndexesAndDeletesMissing(t *testing.T) {
	db := newIndexerDB(t)
	var bulkBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bulkBody = string(raw)
		_, _ = io.WriteString(w, `{"errors":false,"items":[]}`)
	}))
	defer srv.Close()
	b := NewExternalBackend(ExternalConfig{Flavor: FlavorZinc, Endpoint: srv.URL})
	require.NoError(t, b.indexCustomers(context.Background(), db, []int64{1, 99}))
	assert.Contains(t, bulkBody, `"index"`)
	assert.Contains(t, bulkBody, `"delete"`)
	assert.Contains(t, bulkBody, `"goatflow_customer"`)
	assert.Contains(t, bulkBody, `"company":"Acme Inc"`)
}

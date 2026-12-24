package search

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRebuildDuringStuckSyncReturnsPending(t *testing.T) {
	b := NewExternalBackend(ExternalConfig{Flavor: FlavorZinc, Endpoint: "http://127.0.0.1:1"})
	// Simulate a hung Sync holding syncMu.
	b.syncMu.Lock()
	defer b.syncMu.Unlock()

	err := b.Rebuild(context.Background(), nil)
	require.ErrorIs(t, err, ErrRebuildPending)

	assert.False(t, b.StartRebuild(nil), "StartRebuild must not spawn a goroutine blocked on syncMu")
	st := b.RebuildStatus()
	assert.True(t, st.Pending)
	assert.False(t, st.Running)
}

// TestReconcileIfNeededDuplicateMimeRowsDoNotMaskZombie: one article
// with two article_data_mime rows and two article documents (one
// zombie) must trigger reconciliation, because the article count is
// distinct article_id (1), not mime rows (2).
func TestReconcileIfNeededDuplicateMimeRowsDoNotMaskZombie(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	// ticket: 1 row, 1 doc -> no reconcile.
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM ticket")).
		WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1))
	// article: distinct count 1 (duplicate mime rows for one article).
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(DISTINCT article_id) FROM article_data_mime")).
		WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1))
	// reconcile then asks which scanned article ids still exist.
	mock.ExpectQuery("SELECT a.id FROM article a JOIN article_data_mime").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	// The zombie's ticket is reindexed: no ticket row remains.
	mock.ExpectQuery("FROM ticket t LEFT JOIN queue").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	// customer: 1 row, 1 doc -> no reconcile.
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM customer_user")).
		WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1))

	var bulkBodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/_bulk") {
			body, _ := io.ReadAll(r.Body)
			bulkBodies = append(bulkBodies, body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"errors":false,"items":[]}`))
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req map[string]interface{}
		_ = json.Unmarshal(body, &req)
		w.Header().Set("Content-Type", "application/json")
		// countDocs queries carry match_all and size 0.
		if _, ok := req["query"].(map[string]interface{})["match_all"]; ok {
			total := 1
			if strings.Contains(r.URL.Path, "article") {
				total = 2 // one real doc + one zombie
			}
			_, _ = w.Write([]byte(`{"hits":{"total":{"value":` + itoa(total) + `},"hits":[]}}`))
			return
		}
		// scanIDs for the article index: ids 1 (exists) and 99 (zombie).
		_, _ = w.Write([]byte(`{"hits":{"total":{"value":2},"hits":[
			{"_id":"1","_source":{"article_id":1,"ticket_id":1}},
			{"_id":"99","_source":{"article_id":99,"ticket_id":1}}]}}`))
	}))
	defer srv.Close()

	b := NewExternalBackend(ExternalConfig{Flavor: FlavorZinc, Endpoint: srv.URL})
	require.NoError(t, b.reconcileIfNeeded(context.Background(), db))

	require.NotEmpty(t, bulkBodies, "zombie article doc must be deleted via _bulk")
	foundDelete := false
	for _, body := range bulkBodies {
		if strings.Contains(string(body), `"delete"`) && strings.Contains(string(body), `"99"`) {
			foundDelete = true
		}
	}
	assert.True(t, foundDelete, "no _bulk delete for zombie doc 99 in %q", bulkBodies)
	require.NoError(t, mock.ExpectationsWereMet())
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := []byte{}
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

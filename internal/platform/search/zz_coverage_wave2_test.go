package search

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWave2PureHelpers(t *testing.T) {
	assert.Equal(t, "%hello%", containsPattern("hello"))
	assert.Equal(t, "%100!%%", containsPattern("100%"))
	assert.Equal(t, "%a!_b!!c%", containsPattern("a_b!c"))

	clause, args := wordFilter([]string{"one", "two"}, "name LIKE LOWER(?) ESCAPE '!'")
	assert.Equal(t, " WHERE name LIKE LOWER(?) ESCAPE '!' AND name LIKE LOWER(?) ESCAPE '!'", clause)
	assert.Equal(t, []interface{}{"%one%", "%two%"}, args)

	clause, args = queueFilter(SearchQuery{RestrictQueues: false, QueueIDs: []int{1}})
	assert.Equal(t, "", clause)
	assert.Nil(t, args)
	clause, args = queueFilter(SearchQuery{RestrictQueues: true})
	assert.Equal(t, " AND 1 = 0", clause)
	clause, args = queueFilter(SearchQuery{RestrictQueues: true, QueueIDs: []int{1, 2}})
	assert.Equal(t, " AND t.queue_id IN (?, ?)", clause)
	assert.Equal(t, []interface{}{1, 2}, args)

	assert.Equal(t, "Hello <mark>World</mark>!", highlightText("Hello World!", "world"))
	assert.Equal(t, "plain", highlightText("plain", ""))
	assert.Equal(t, "plain", highlightText("plain", "absent"))
	assert.Equal(t, "", highlightText("", "x"))

	assert.Equal(t, "(?)", inList(1))
	assert.Equal(t, "(?, ?, ?)", inList(3))
	assert.Equal(t, []interface{}{int64(1), int64(2)}, idArgs([]int64{1, 2}))
	assert.Equal(t, "42", idString(42))
	ch := chunks([]int64{1, 2, 3, 4, 5}, 2)
	require.Len(t, ch, 3)
	assert.Equal(t, []int64{5}, ch[2])
	assert.Empty(t, chunks(nil, 3))

	assert.False(t, syncedLongAgo(time.Now().UTC().Format(time.RFC3339)))
	assert.True(t, syncedLongAgo("not-a-time"))
	assert.True(t, syncedLongAgo(time.Now().Add(-48*time.Hour).UTC().Format(time.RFC3339)))
}

func TestWave2QueryBuilders(t *testing.T) {
	filters, err := ticketFilters(map[string]string{"queue_id": "3", "state_id": "4"})
	require.NoError(t, err)
	require.Len(t, filters, 2)
	_, err = ticketFilters(map[string]string{"queue_id": "abc"})
	require.ErrorIs(t, err, ErrInvalidQuery)

	q := buildQuery(docTicket, []string{"alpha"}, filters, 10)
	assert.Equal(t, 10, q["size"])
	assert.Equal(t, 0, q["from"])
	boolQuery := q["query"].(map[string]interface{})["bool"].(map[string]interface{})
	must := boolQuery["must"].([]interface{})
	require.Len(t, must, 1)
	assert.NotNil(t, boolQuery["filter"])

	q = buildQuery(docCustomer, nil, nil, 5)
	boolQuery = q["query"].(map[string]interface{})["bool"].(map[string]interface{})
	assert.Empty(t, boolQuery["must"])
	_, hasFilter := boolQuery["filter"]
	assert.False(t, hasFilter)

	assert.Equal(t, "v", srcString(map[string]interface{}{"k": "v"}, "k"))
	assert.Equal(t, "", srcString(map[string]interface{}{"k": 1}, "k"))
	assert.Equal(t, "", srcString(nil, "k"))

	score := 1.5
	hit := toSearchHit(docTicket, esHit{ID: "7", Score: &score, Source: map[string]interface{}{
		"title": "Ticket title", "tn": "202601", "queue": "Support", "created_at": "2026-01-01",
	}}, SearchQuery{Highlight: true, Query: "title"})
	assert.Equal(t, "7", hit.ID)
	assert.Equal(t, docTicket, hit.Type)
	assert.Equal(t, "Ticket title", hit.Title)
	assert.Equal(t, 1.5, hit.Score)
	assert.Equal(t, "202601", hit.Metadata["ticket_number"])
	assert.Contains(t, hit.Highlights["title"][0], "<mark>")

	cust := toSearchHit(docCustomer, esHit{ID: "9", Source: map[string]interface{}{
		"login": "terry", "email": "t@example.com",
	}}, SearchQuery{})
	assert.Equal(t, "terry", cust.Title)
	assert.Equal(t, "Email: t@example.com", cust.Content)
}

func TestWave2ExternalMetaRoundTrip(t *testing.T) {
	f := &fakeService{meta: readyMeta, respond: func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if strings.HasSuffix(r.URL.Path, "_bulk") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"errors":false,"items":[]}`))
			return true
		}
		return false
	}}
	srv := f.server(t)
	defer srv.Close()
	b := NewExternalBackend(ExternalConfig{Flavor: FlavorZinc, Endpoint: srv.URL, Username: "u", Password: "p"})

	require.NoError(t, b.writeMeta(context.Background(), metaState{SchemaVersion: schemaVersion, Ready: "true", LastSync: "2026-01-01T00:00:00Z"}))
	meta, err := b.readMeta(context.Background())
	require.NoError(t, err)
	assert.True(t, meta.usable())
	assert.Equal(t, "2026-01-01T00:00:00Z", meta.LastSync)

	// A meta document with the wrong schema version is unusable.
	assert.False(t, (&metaState{Ready: "true", SchemaVersion: 999}).usable())
	var nilMeta *metaState
	assert.False(t, nilMeta.usable())

	assert.Equal(t, "zinc", b.GetBackendName())
	assert.Equal(t, "goatflow_ticket", b.index(docTicket))
}

func TestWave2RebuildPendingWhenSyncHoldsLock(t *testing.T) {
	b := NewExternalBackend(ExternalConfig{Flavor: FlavorZinc, Endpoint: "http://127.0.0.1:1"})
	b.syncMu.Lock()
	assert.False(t, b.StartRebuild(nil))
	b.syncMu.Unlock()
	assert.True(t, b.RebuildStatus().Pending)
	assert.False(t, b.RebuildStatus().Running)

	// Rebuild with the lock held reports pending rather than blocking.
	b.syncMu.Lock()
	err := b.Rebuild(context.Background(), nil)
	b.syncMu.Unlock()
	assert.ErrorIs(t, err, ErrRebuildPending)

	// verifyHits with no hits is a no-op without touching the DB.
	hits, dropped, err := b.verifyHits(context.Background(), docTicket, nil, SearchQuery{})
	require.NoError(t, err)
	assert.Empty(t, hits)
	assert.Equal(t, 0, dropped)

	// checkReady on an unreachable endpoint fails instead of reporting ready.
	assert.Error(t, b.checkReady(context.Background()))
}

func TestWave2MetaStateJSONRoundTrip(t *testing.T) {
	raw, err := json.Marshal(metaState{SchemaVersion: schemaVersion, Ready: "true", LastSync: "2026-01-01T00:00:00Z"})
	require.NoError(t, err)
	var m metaState
	require.NoError(t, json.Unmarshal(raw, &m))
	assert.True(t, m.usable())
	assert.True(t, strings.Contains(string(raw), "ready"))
}

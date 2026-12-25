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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	_ "github.com/mattn/go-sqlite3"
)

func TestHighlightTextCaseInsensitiveAndNoNestedMarks(t *testing.T) {
	assert.Equal(t, "<mark>Hello</mark> <mark>hello</mark> <mark>HELLO</mark>", highlightText("Hello hello HELLO", "hello"))
	assert.Equal(t, "no match here", highlightText("no match here", "zzz"))
	assert.Equal(t, "unchanged", highlightText("unchanged", ""))
	assert.Equal(t, "", highlightText("", "x"))
	// Longest word wins so "foo" does not mark inside the "foobar" match.
	assert.Equal(t, "<mark>foobar</mark> <mark>foo</mark>", highlightText("foobar foo", "foo foobar"))
	// A query word must not match inside a tag inserted for another word.
	assert.Equal(t, "<mark>mark</mark>up", highlightText("markup", "mark"))
}

func TestBuildQueryStructure(t *testing.T) {
	q := buildQuery("ticket", []string{"printer", "toner"}, nil, 10)
	assert.Equal(t, 10, q["size"])
	assert.Equal(t, 0, q["from"])
	assert.Equal(t, true, q["track_total_hits"])
	boolQ, ok := q["query"].(map[string]interface{})["bool"].(map[string]interface{})
	require.True(t, ok)
	must, ok := boolQ["must"].([]interface{})
	require.True(t, ok)
	require.Len(t, must, 2, "one must clause per word")
	wordClause := must[0].(map[string]interface{})["bool"].(map[string]interface{})
	should := wordClause["should"].([]interface{})
	require.Len(t, should, len(searchFields["ticket"]))
	// First field is tn with boost 4; each should is a match with operator and.
	first := should[0].(map[string]interface{})["match"].(map[string]interface{})["tn"].(map[string]interface{})
	assert.Equal(t, "printer", first["query"])
	assert.Equal(t, "and", first["operator"])
	assert.Equal(t, float64(4), first["boost"])
	_, hasFilter := boolQ["filter"]
	assert.False(t, hasFilter, "no filter key when no filters supplied")

	withFilter := buildQuery("article", []string{"x"}, []interface{}{map[string]interface{}{"term": map[string]interface{}{"queue_id": 1}}}, 5)
	assert.Len(t, withFilter["query"].(map[string]interface{})["bool"].(map[string]interface{})["filter"], 1)

	// Customer fields carry no queue filter handling here; boosts are pinned.
	cq := buildQuery("customer", []string{"alice"}, nil, 3)
	cshould := cq["query"].(map[string]interface{})["bool"].(map[string]interface{})["must"].([]interface{})[0].(map[string]interface{})["bool"].(map[string]interface{})["should"].([]interface{})
	require.Len(t, cshould, 4)
}

func TestTicketFilters(t *testing.T) {
	f, err := ticketFilters(nil)
	require.NoError(t, err)
	assert.Nil(t, f)
	f, err = ticketFilters(map[string]string{"queue_id": "3", "state_id": "7"})
	require.NoError(t, err)
	require.Len(t, f, 2)
	// Order is queue_id then state_id.
	assert.Equal(t, map[string]interface{}{"queue_id": 3}, f[0].(map[string]interface{})["term"])
	assert.Equal(t, map[string]interface{}{"state_id": 7}, f[1].(map[string]interface{})["term"])
	_, err = ticketFilters(map[string]string{"queue_id": "x"})
	require.ErrorIs(t, err, ErrInvalidQuery)
	// Unknown filter keys are ignored, not rejected.
	f, err = ticketFilters(map[string]string{"bogus": "1"})
	require.NoError(t, err)
	assert.Nil(t, f)
}

func TestSrcStringAndToSearchHit(t *testing.T) {
	assert.Equal(t, "", srcString(map[string]interface{}{"x": 42}, "x"))
	assert.Equal(t, "", srcString(nil, "x"))
	assert.Equal(t, "v", srcString(map[string]interface{}{"x": "v"}, "x"))

	score := 2.5
	ticket := toSearchHit("ticket", esHit{ID: "9", Score: &score, Source: map[string]interface{}{
		"title": "Printer", "tn": "2026-1", "created_at": "2026-01-01T00:00:00Z",
		"queue": "Support", "state": 99, "priority": "",
	}}, SearchQuery{Query: "printer", Highlight: true})
	assert.Equal(t, "ticket", ticket.Type)
	assert.Equal(t, "Printer", ticket.Title)
	assert.Equal(t, "Printer", ticket.Content)
	assert.Equal(t, 2.5, ticket.Score)
	assert.Equal(t, "Support", ticket.Metadata["queue"])
	assert.NotContains(t, ticket.Metadata, "state", "non-string source values must not leak as metadata")
	assert.NotContains(t, ticket.Metadata, "priority")
	assert.Equal(t, []string{"<mark>Printer</mark>"}, ticket.Highlights["title"])

	article := toSearchHit("article", esHit{ID: "11", Source: map[string]interface{}{
		"subject": "Re: toner", "body": strings.Repeat("b", 250), "created_at": "t",
		"ticket_number": "42", "ticket_title": "T",
	}}, SearchQuery{Query: "toner"})
	assert.Equal(t, "Re: toner", article.Title)
	assert.Len(t, article.Content, 203, "article bodies truncate at 200 chars plus ellipsis")
	assert.True(t, strings.HasSuffix(article.Content, "..."))
	assert.Zero(t, article.Score, "missing _score maps to zero")

	cust := toSearchHit("customer", esHit{ID: "3", Source: map[string]interface{}{
		"login": "alice", "email": "a@x.test", "first_name": "", "last_name": "",
		"company": "Acme",
	}}, SearchQuery{})
	assert.Equal(t, "alice", cust.Title, "empty name falls back to login")
	assert.Equal(t, "Email: a@x.test", cust.Content)
	assert.Equal(t, "Acme", cust.Metadata["company"])
	assert.Nil(t, cust.Highlights)

	// Unknown doc types map to an id-only hit.
	other := toSearchHit("meta", esHit{ID: "1"}, SearchQuery{})
	assert.Equal(t, "1", other.ID)
	assert.Equal(t, "meta", other.Type)
}

func TestMetaStateUsable(t *testing.T) {
	assert.False(t, (*metaState)(nil).usable())
	assert.True(t, (&metaState{SchemaVersion: schemaVersion, Ready: "true"}).usable())
	assert.False(t, (&metaState{SchemaVersion: schemaVersion, Ready: "false"}).usable())
	assert.False(t, (&metaState{SchemaVersion: 99, Ready: "true"}).usable())
}

func TestExternalBackendConfigAndIndexNames(t *testing.T) {
	b := NewExternalBackend(ExternalConfig{Flavor: FlavorZinc, Endpoint: "http://zinc:4080/"})
	assert.Equal(t, "http://zinc:4080/es", b.api)
	assert.Equal(t, "goatflow_ticket", b.index("ticket"))
	assert.Equal(t, "zinc", b.GetBackendName())

	es := NewExternalBackend(ExternalConfig{Flavor: FlavorElasticsearch, Endpoint: "https://es:9200", IndexPrefix: "t_"})
	assert.Equal(t, "https://es:9200", es.api, "elasticsearch has no /es suffix")
	assert.Equal(t, "t_article", es.index("article"))
}

func TestEnsureIndicesCreatesMissingWithMappings(t *testing.T) {
	var created []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPut:
			created = append(created, r.URL.Path)
			raw, _ := io.ReadAll(r.Body)
			var body map[string]interface{}
			require.NoError(t, json.Unmarshal(raw, &body))
			props := body["mappings"].(map[string]interface{})["properties"].(map[string]interface{})
			if strings.Contains(r.URL.Path, "goatflow_ticket") {
				assert.Contains(t, props, "ticket_id", r.URL.Path)
				assert.Equal(t, "text", props["title"].(map[string]interface{})["type"])
			}
			if strings.Contains(r.URL.Path, "goatflow_meta") {
				assert.Contains(t, props, "schema_version", r.URL.Path)
			}
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	b := NewExternalBackend(ExternalConfig{Flavor: FlavorZinc, Endpoint: srv.URL})
	require.NoError(t, b.ensureIndices(context.Background()))
	assert.ElementsMatch(t, []string{"/es/goatflow_ticket", "/es/goatflow_article", "/es/goatflow_customer", "/es/goatflow_meta"}, created)

	// Existing indices are left alone.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		t.Errorf("unexpected %s %s for existing indices", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv2.Close()
	b2 := NewExternalBackend(ExternalConfig{Flavor: FlavorZinc, Endpoint: srv2.URL})
	require.NoError(t, b2.ensureIndices(context.Background()))
}

func TestIndexExistsStatuses(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   bool
		err    bool
	}{
		{http.StatusOK, true, false},
		{http.StatusNotFound, false, false},
		{http.StatusInternalServerError, false, true},
		{http.StatusTeapot, false, true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
		}))
		b := NewExternalBackend(ExternalConfig{Flavor: FlavorZinc, Endpoint: srv.URL})
		got, err := b.indexExists(context.Background(), "goatflow_ticket")
		assert.Equal(t, tc.want, got, "status %d", tc.status)
		if tc.err {
			require.Error(t, err, "status %d", tc.status)
			var se *ServiceError
			assert.ErrorAs(t, err, &se)
		} else {
			require.NoError(t, err)
		}
		srv.Close()
	}
}

func TestReadMetaAndStatus(t *testing.T) {
	newSrv := func(t *testing.T, metaBody string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			if strings.HasSuffix(r.URL.Path, "_meta/_search") {
				_, _ = io.WriteString(w, `{"hits":{"total":{"value":1},"hits":[{"_id":"state","_source":`+metaBody+`}]}}`)
				return
			}
			// countDocs match_all searches
			_, _ = io.WriteString(w, `{"hits":{"total":{"value":7},"hits":[]}}`)
		}))
	}
	b := NewExternalBackend(ExternalConfig{Flavor: FlavorZinc, Endpoint: newSrv(t, `{"schema_version":1,"ready":"true","last_sync":"2026-01-02T00:00:00Z"}`).URL})
	meta, err := b.readMeta(context.Background())
	require.NoError(t, err)
	require.NotNil(t, meta)
	assert.True(t, meta.usable())
	st, err := b.Status(context.Background())
	require.NoError(t, err)
	assert.True(t, st.Ready)
	assert.Equal(t, "2026-01-02T00:00:00Z", st.LastSync)
	assert.Equal(t, map[string]int{"ticket": 7, "article": 7, "customer": 7}, st.Documents)

	// Missing meta index: readMeta is nil without error; Status reports unready.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	b2 := NewExternalBackend(ExternalConfig{Flavor: FlavorZinc, Endpoint: srv.URL})
	meta, err = b2.readMeta(context.Background())
	require.NoError(t, err)
	assert.Nil(t, meta)
	st, err = b2.Status(context.Background())
	require.NoError(t, err)
	assert.False(t, st.Ready)
	assert.Empty(t, st.Documents)
}

func TestExternalSearchPaginationWindowAndEmpty(t *testing.T) {
	b := NewExternalBackend(ExternalConfig{Flavor: FlavorZinc, Endpoint: "http://127.0.0.1:1"})
	// Oversized window rejected before any network call.
	_, err := b.Search(context.Background(), SearchQuery{Query: "x", Limit: 10001})
	require.ErrorIs(t, err, ErrInvalidQuery)
	// Empty query returns empty results without calling the service.
	res, err := b.Search(context.Background(), SearchQuery{Query: "   ", Types: []string{"ticket"}})
	require.NoError(t, err)
	assert.Empty(t, res.Hits)
	assert.Equal(t, 0, res.TotalHits)
	// Unknown types are skipped entirely (no service call needed to prove it
	// once the index is marked ready via the cache).
	b.markReady()
	res, err = b.Search(context.Background(), SearchQuery{Query: "x", Types: []string{"bogus"}})
	require.NoError(t, err)
	assert.Empty(t, res.Hits)
}

// --- Database backend: article/customer paths on a dedicated fixture ---

func newSearchDBArticles(t *testing.T) *DatabaseBackend {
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
		`CREATE TABLE article (id INTEGER PRIMARY KEY, ticket_id INTEGER, create_time DATETIME)`,
		`CREATE TABLE article_data_mime (article_id INTEGER, a_subject TEXT, a_body TEXT, a_from TEXT)`,
		`CREATE TABLE customer_user (id INTEGER PRIMARY KEY, login TEXT, email TEXT, first_name TEXT, last_name TEXT, create_time DATETIME, customer_id TEXT)`,
		`CREATE TABLE customer_company (customer_id TEXT PRIMARY KEY, name TEXT)`,
		`INSERT INTO queue VALUES (1,'Support')`,
		`INSERT INTO ticket_state VALUES (1,'Open'),(2,'Closed')`,
		`INSERT INTO ticket_priority VALUES (1,'Normal')`,
		`INSERT INTO ticket VALUES (1,'T-1','Printer trouble',1,1,1,'2026-01-01 10:00:00')`,
		`INSERT INTO article VALUES (10,1,'2026-01-01 10:01:00'),(11,1,'2026-01-01 10:02:00')`,
		`INSERT INTO article_data_mime VALUES (10,'Toner replacement','The toner is empty','help@example.test'),(11,'Weekend','Nothing about printing','other@example.test')`,
		`INSERT INTO customer_user VALUES (1,'tonerfan','toner@example.test','Toner','Fan','2026-01-01 10:00:00','acme'),(2,'noname','n@example.test','','','2026-01-01 10:00:00','')`,
		`INSERT INTO customer_company VALUES ('acme','Acme Inc')`,
	}
	for _, s := range stmts {
		// sql-converted: static literals from the slice above
		_, err := db.Exec(database.ConvertPlaceholders(s))
		require.NoError(t, err, s)
	}
	return &DatabaseBackend{db: db}
}

func TestDatabaseBackendArticleAndCustomerSearch(t *testing.T) {
	be := newSearchDBArticles(t)
	ctx := context.Background()

	res, err := be.Search(ctx, SearchQuery{Query: "toner", Types: []string{"article"}})
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)
	assert.Equal(t, "article", res.Hits[0].Type)
	assert.Equal(t, "Toner replacement", res.Hits[0].Title)
	assert.Equal(t, "T-1", res.Hits[0].Metadata["ticket_number"])
	assert.Equal(t, 1, res.TotalHits)

	// Every word must occur: "toner weekend" matches neither article.
	res, err = be.Search(ctx, SearchQuery{Query: "toner weekend", Types: []string{"article"}})
	require.NoError(t, err)
	assert.Empty(t, res.Hits)

	// Sender is searchable.
	res, err = be.Search(ctx, SearchQuery{Query: "other@example.test", Types: []string{"article"}})
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)
	assert.Equal(t, "11", res.Hits[0].ID)

	// Queue restriction applies to articles through their ticket.
	res, err = be.Search(ctx, SearchQuery{Query: "toner", Types: []string{"article"}, RestrictQueues: true, QueueIDs: []int{2}})
	require.NoError(t, err)
	assert.Empty(t, res.Hits)

	// Customers: exact login ranks first, company metadata present.
	res, err = be.Search(ctx, SearchQuery{Query: "tonerfan", Types: []string{"customer"}})
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)
	assert.Equal(t, "Toner Fan", res.Hits[0].Title)
	assert.Equal(t, "Acme Inc", res.Hits[0].Metadata["company"])
	assert.Equal(t, "Email: toner@example.test", res.Hits[0].Content)

	// Empty first/last name falls back to the login as the title.
	res, err = be.Search(ctx, SearchQuery{Query: "noname", Types: []string{"customer"}})
	require.NoError(t, err)
	require.Len(t, res.Hits, 1)
	assert.Equal(t, "noname", res.Hits[0].Title)
	assert.NotContains(t, res.Hits[0].Metadata, "company")

	// Underscore in the query is a literal, not a wildcard.
	res, err = be.Search(ctx, SearchQuery{Query: "toner_fan", Types: []string{"customer"}})
	require.NoError(t, err)
	assert.Empty(t, res.Hits)

	// Pagination slices the concatenated hits: both customers match
	// "example" in email; ordering by login puts noname first.
	res, err = be.Search(ctx, SearchQuery{Query: "example", Types: []string{"customer"}, Limit: 1, Offset: 1})
	require.NoError(t, err)
	assert.Len(t, res.Hits, 1)
	assert.Equal(t, "1", res.Hits[0].ID, "second hit after ordering by login")
	assert.Equal(t, 2, res.TotalHits)

	// state_id filter invalid value is rejected for tickets.
	_, err = be.Search(ctx, SearchQuery{Query: "toner", Types: []string{"ticket"}, Filters: map[string]string{"state_id": "z"}})
	require.ErrorIs(t, err, ErrInvalidQuery)

	// Unknown types are ignored without error.
	res, err = be.Search(ctx, SearchQuery{Query: "toner", Types: []string{"widget"}})
	require.NoError(t, err)
	assert.Empty(t, res.Hits)
}

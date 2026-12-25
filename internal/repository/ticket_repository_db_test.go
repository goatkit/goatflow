package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/ticketnumber"

	// Custom registration so List(OverdueOnly) can run against SQLite: the
	// query uses UNIX_TIMESTAMP(), which SQLite does not provide natively.
	sqlite3custom "github.com/mattn/go-sqlite3"
)

func init() {
	sql.Register("sqlite3_repotest", &sqlite3custom.SQLiteDriver{
		ConnectHook: func(conn *sqlite3custom.SQLiteConn) error {
			return conn.RegisterFunc("UNIX_TIMESTAMP", func() int64 { return time.Now().Unix() }, true)
		},
	})
}

// repoTestDB creates a fresh in-memory SQLite database with the ticket-domain
// schema (subset of the OTRS-aligned migration DDL) and the lookup rows the
// repositories resolve by name.
func repoTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := "repotest-" + strings.ReplaceAll(t.Name(), "/", "-")
	db, err := sql.Open("sqlite3_repotest", "file:"+name+"?mode=memory&cache=shared")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	ddl := []string{
		`CREATE TABLE ticket (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tn TEXT UNIQUE NOT NULL, title TEXT,
			queue_id INTEGER NOT NULL DEFAULT 0,
			ticket_lock_id INTEGER NOT NULL DEFAULT 1,
			type_id INTEGER, service_id INTEGER, sla_id INTEGER,
			user_id INTEGER, responsible_user_id INTEGER,
			customer_id TEXT, customer_user_id TEXT,
			ticket_state_id INTEGER NOT NULL DEFAULT 0,
			ticket_priority_id INTEGER NOT NULL DEFAULT 0,
			timeout INTEGER NOT NULL DEFAULT 0,
			until_time INTEGER NOT NULL DEFAULT 0,
			escalation_time INTEGER NOT NULL DEFAULT 0,
			escalation_update_time INTEGER NOT NULL DEFAULT 0,
			escalation_response_time INTEGER NOT NULL DEFAULT 0,
			escalation_solution_time INTEGER NOT NULL DEFAULT 0,
			archive_flag INTEGER NOT NULL DEFAULT 0,
			create_time DATETIME, create_by INTEGER,
			change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE ticket_state (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL, type_id INTEGER NOT NULL,
			comments TEXT, valid_id INTEGER NOT NULL DEFAULT 1,
			create_time DATETIME, create_by INTEGER,
			change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE ticket_state_type (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE ticket_priority (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL, valid_id INTEGER NOT NULL DEFAULT 1,
			color TEXT, create_time DATETIME, create_by INTEGER,
			change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE ticket_type (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE queue (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			system_address_id INTEGER, salutation_id INTEGER, signature_id INTEGER,
			follow_up_id INTEGER NOT NULL DEFAULT 0,
			follow_up_lock INTEGER NOT NULL DEFAULT 0,
			unlock_timeout INTEGER NOT NULL DEFAULT 0,
			group_id INTEGER NOT NULL DEFAULT 0,
			comments TEXT, valid_id INTEGER NOT NULL DEFAULT 1,
			create_time DATETIME, create_by INTEGER,
			change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE groups (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE users (id INTEGER PRIMARY KEY, login TEXT, first_name TEXT, last_name TEXT)`,
		`CREATE TABLE article (id INTEGER PRIMARY KEY, ticket_id INTEGER)`,
		`CREATE TABLE article_data_mime (article_id INTEGER PRIMARY KEY, a_subject TEXT)`,
		`CREATE TABLE ticket_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			history_type_id INTEGER NOT NULL,
			ticket_id INTEGER NOT NULL,
			article_id INTEGER, type_id INTEGER NOT NULL,
			queue_id INTEGER NOT NULL DEFAULT 0,
			owner_id INTEGER NOT NULL DEFAULT 0,
			priority_id INTEGER NOT NULL DEFAULT 0,
			state_id INTEGER NOT NULL DEFAULT 0,
			create_time DATETIME, create_by INTEGER,
			change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE ticket_history_type (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL, valid_id INTEGER NOT NULL DEFAULT 1,
			create_time DATETIME, create_by INTEGER,
			change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE link_object (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE link_type (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE link_state (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE link_relation (
			source_object_id INTEGER NOT NULL,
			source_key TEXT NOT NULL,
			target_object_id INTEGER NOT NULL,
			target_key TEXT NOT NULL,
			type_id INTEGER NOT NULL,
			state_id INTEGER NOT NULL,
			create_time DATETIME, create_by INTEGER NOT NULL)`,
	}
	for _, stmt := range ddl {
		// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
		_, err := db.Exec(stmt)
		require.NoError(t, err, stmt)
	}

	seed := []string{
		`INSERT INTO ticket_state_type (id, name) VALUES (1,'new'),(2,'open'),(3,'closed'),(4,'pending reminder'),(5,'pending auto')`,
		`INSERT INTO ticket_state (id, name, type_id, valid_id, create_time, create_by, change_time, change_by) VALUES
			(1,'new',1,1,'2026-01-01 00:00:00',1,'2026-01-01 00:00:00',1),
			(2,'open',2,1,'2026-01-01 00:00:00',1,'2026-01-01 00:00:00',1),
			(3,'closed successful',3,1,'2026-01-01 00:00:00',1,'2026-01-01 00:00:00',1),
			(4,'pending auto close+',5,1,'2026-01-01 00:00:00',1,'2026-01-01 00:00:00',1),
			(5,'pending reminder',4,1,'2026-01-01 00:00:00',1,'2026-01-01 00:00:00',1)`,
		`INSERT INTO ticket_type (id, name) VALUES (1,'Unclassified')`,
		`INSERT INTO ticket_history_type (id, name, valid_id, create_time, create_by, change_time, change_by) VALUES
			(10,'StateUpdate',1,'2026-01-01 00:00:00',1,'2026-01-01 00:00:00',1),
			(11,'CustomerUpdate',1,'2026-01-01 00:00:00',1,'2026-01-01 00:00:00',1)`,
		`INSERT INTO ticket_priority (id, name, valid_id, color, create_time, create_by, change_time, change_by) VALUES
			(3,'normal',1,'#000000','2026-01-01 00:00:00',1,'2026-01-01 00:00:00',1),
			(4,'high',1,'#ff0000','2026-01-01 00:00:00',1,'2026-01-01 00:00:00',1),
			(5,'very high',1,'#ff0000','2026-01-01 00:00:00',1,'2026-01-01 00:00:00',1)`,
		`INSERT INTO queue (id, name, group_id, valid_id, comments, create_time, create_by, change_time, change_by) VALUES
			(1,'Raw',1,1,'inbox','2026-01-01 00:00:00',1,'2026-01-01 00:00:00',1),
			(2,'Junk',1,2,NULL,'2026-01-01 00:00:00',1,'2026-01-01 00:00:00',1),
			(3,'Closed',1,1,NULL,'2026-01-01 00:00:00',1,'2026-01-01 00:00:00',1)`,
		`INSERT INTO groups (id, name) VALUES (1,'users')`,
		`INSERT INTO users (id, login, first_name, last_name) VALUES (1,'admin','Ada','Lovelace')`,
		`INSERT INTO link_object (id, name) VALUES (1,'Ticket'),(2,'KnowledgeArticle')`,
		`INSERT INTO link_type (id, name) VALUES (1,'ParentChild')`,
		`INSERT INTO link_state (id, name) VALUES (1,'valid')`,
	}
	for _, stmt := range seed {
		// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
		_, err := db.Exec(stmt)
		require.NoError(t, err, stmt)
	}
	return db
}

// seedTicket inserts a ticket row directly, bypassing the repository.
func seedTicket(t *testing.T, db *sql.DB, id int, tn, title string, stateID, priorityID, queueID int) {
	t.Helper()
	_, err := db.Exec(database.ConvertPlaceholders(
		`INSERT INTO ticket (id, tn, title, queue_id, ticket_lock_id, ticket_state_id, ticket_priority_id,
			until_time, escalation_time, archive_flag, create_time, create_by, change_time, change_by)
		 VALUES (?,?,?,?,1,?,?,0,0,0,'2026-06-15 10:00:00',1,'2026-06-15 10:00:00',1)`),
		id, tn, title, queueID, stateID, priorityID)
	require.NoError(t, err)
}

// errTNGen always fails ticket number generation.
type errTNGen struct{}

func (errTNGen) Name() string      { return "Random" }
func (errTNGen) IsDateBased() bool { return false }
func (errTNGen) Next(context.Context, ticketnumber.CounterStore) (string, error) {
	return "", errors.New("counter table missing")
}

// fixedTNGen returns the configured sequence; Name() is "Random" so Create
// exercises the collision-retry path.
type fixedTNGen struct {
	values []string
	i      int
}

func (g *fixedTNGen) Name() string      { return "Random" }
func (g *fixedTNGen) IsDateBased() bool { return false }
func (g *fixedTNGen) Next(context.Context, ticketnumber.CounterStore) (string, error) {
	v := g.values[g.i]
	g.i++
	return v, nil
}

func newTestTicketRepo(db *sql.DB, gen ticketnumber.Generator) *TicketRepository {
	return &TicketRepository{db: db, generator: gen, store: noopCounterStore{}}
}

func TestTicketRepoQueueExistsAndStateLookup(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)

	exists, err := repo.QueueExists(1)
	require.NoError(t, err)
	assert.True(t, exists)

	exists, err = repo.QueueExists(99)
	require.NoError(t, err)
	assert.False(t, exists)

	state, err := repo.GetTicketStateByID(2)
	require.NoError(t, err)
	require.NotNil(t, state)
	assert.Equal(t, "open", state.Name)
	assert.Equal(t, 2, state.TypeID)

	missing, err := repo.GetTicketStateByID(99)
	require.NoError(t, err)
	assert.Nil(t, missing, "unknown state must return (nil, nil)")

	assert.Same(t, db, repo.GetDB())
}

func TestTicketRepoCreateRequiresGenerator(t *testing.T) {
	db := repoTestDB(t)
	oldGen, oldStore := defaultTicketNumberGen, defaultTicketNumberStore
	t.Cleanup(func() { defaultTicketNumberGen, defaultTicketNumberStore = oldGen, oldStore })
	defaultTicketNumberGen, defaultTicketNumberStore = nil, nil

	repo := NewTicketRepository(db)
	err := repo.Create(&models.Ticket{Title: "no gen"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ticket number generator not initialized")
}

func TestTicketRepoCreateGeneratesAndInserts(t *testing.T) {
	db := repoTestDB(t)
	repo := newTestTicketRepo(db, &fixedTNGen{values: []string{"202606150001"}})

	typeID, slaID := 1, 2
	ticket := &models.Ticket{
		Title:            "printer on fire",
		QueueID:          1,
		TicketStateID:    1,
		TicketPriorityID: 3,
		TypeID:           &typeID,
		SLAID:            &slaID,
		CustomerID:       new("5"),
		CreateBy:         1,
		ChangeBy:         1,
	}
	require.NoError(t, repo.Create(ticket))

	assert.NotZero(t, ticket.ID)
	assert.Equal(t, "202606150001", ticket.TicketNumber)
	assert.False(t, ticket.CreateTime.IsZero())
	assert.False(t, ticket.ChangeTime.IsZero())

	got, err := repo.GetByID(uint(ticket.ID))
	require.NoError(t, err)
	assert.Equal(t, "printer on fire", got.Title)
	assert.Equal(t, "202606150001", got.TicketNumber)
	require.NotNil(t, got.TypeID)
	assert.Equal(t, 1, *got.TypeID)
	require.NotNil(t, got.CustomerID)
	assert.Equal(t, "5", *got.CustomerID)
	// Nil optional references round-trip as NULL.
	assert.Nil(t, got.UserID)
	assert.Nil(t, got.ResponsibleUserID)
}

func TestTicketRepoCreateGeneratorError(t *testing.T) {
	db := repoTestDB(t)
	repo := newTestTicketRepo(db, errTNGen{})
	err := repo.Create(&models.Ticket{Title: "boom"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ticket number generation failed")
}

// A Random-generator collision on tn must retry with the next generated
// number instead of surfacing the unique violation.
func TestTicketRepoCreateRetriesOnTNCollision(t *testing.T) {
	db := repoTestDB(t)
	seedTicket(t, db, 50, "DUP", "existing", 1, 3, 1)

	repo := newTestTicketRepo(db, &fixedTNGen{values: []string{"DUP", "DUP", "202606150002"}})
	ticket := &models.Ticket{Title: "retry me", QueueID: 1, TicketStateID: 1, TicketPriorityID: 3, CreateBy: 1, ChangeBy: 1}
	require.NoError(t, repo.Create(ticket))

	assert.Equal(t, "202606150002", ticket.TicketNumber)
	got, err := repo.GetByTN("202606150002")
	require.NoError(t, err)
	assert.Equal(t, ticket.ID, got.ID)
}

func TestTicketRepoCreateTxInsertsAndCollides(t *testing.T) {
	db := repoTestDB(t)
	seedTicket(t, db, 51, "DUP2", "existing", 1, 3, 1)

	repo := newTestTicketRepo(db, &fixedTNGen{values: []string{"DUP2", "202606150003", "202606150004"}})
	tx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	ctx := context.Background()

	ticket := &models.Ticket{Title: "tx ticket", QueueID: 1, TicketStateID: 1, TicketPriorityID: 3, CreateBy: 1, ChangeBy: 1}
	// First generated tn collides; the savepoint rollback must leave tx usable
	// for the retry and for subsequent statements.
	require.NoError(t, repo.CreateTx(ctx, tx, ticket))
	assert.Equal(t, "202606150003", ticket.TicketNumber)

	second := &models.Ticket{Title: "second in same tx", QueueID: 1, TicketStateID: 1, TicketPriorityID: 3, CreateBy: 1, ChangeBy: 1}
	require.NoError(t, repo.CreateTx(ctx, tx, second))
	assert.Equal(t, "202606150004", second.TicketNumber)

	require.NoError(t, tx.Commit())

	got, err := repo.GetByTN("202606150003")
	require.NoError(t, err)
	assert.Equal(t, ticket.ID, got.ID)
	got, err = repo.GetByTN("202606150004")
	require.NoError(t, err)
	assert.Equal(t, second.ID, got.ID)
}

func TestTicketRepoCreateTxRollsBackOnAbort(t *testing.T) {
	db := repoTestDB(t)
	repo := newTestTicketRepo(db, &fixedTNGen{values: []string{"202606150004"}})
	tx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	require.NoError(t, repo.CreateTx(context.Background(), tx, &models.Ticket{
		Title: "ghost", QueueID: 1, TicketStateID: 1, TicketPriorityID: 3, CreateBy: 1, ChangeBy: 1,
	}))
	require.NoError(t, tx.Rollback())

	_, err = repo.GetByTN("202606150004")
	assert.ErrorIs(t, err, sql.ErrNoRows)
}

func TestTicketRepoGeneratorGlobalInjection(t *testing.T) {
	oldGen, oldStore := defaultTicketNumberGen, defaultTicketNumberStore
	t.Cleanup(func() { defaultTicketNumberGen, defaultTicketNumberStore = oldGen, oldStore })
	defaultTicketNumberGen, defaultTicketNumberStore = nil, nil

	name, dateBased := TicketNumberGeneratorInfo()
	assert.Empty(t, name)
	assert.False(t, dateBased)

	SetTicketNumberGenerator(&fixedTNGen{values: []string{"202606150005"}}, noopCounterStore{})
	name, dateBased = TicketNumberGeneratorInfo()
	assert.Equal(t, "Random", name)
	assert.False(t, dateBased)

	// A repository built after injection must pick the global up.
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	ticket := &models.Ticket{Title: "global gen", QueueID: 1, TicketStateID: 1, TicketPriorityID: 3, CreateBy: 1, ChangeBy: 1}
	require.NoError(t, repo.Create(ticket))
	assert.Equal(t, "202606150005", ticket.TicketNumber)
}

func TestTicketRepoGetByIDAndTN(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	seedTicket(t, db, 7, "202606150007", "round trip", 2, 4, 1)

	for _, getter := range []func() (*models.Ticket, error){
		func() (*models.Ticket, error) { return repo.GetByID(7) },
		func() (*models.Ticket, error) { return repo.GetByTN("202606150007") },
		func() (*models.Ticket, error) { return repo.GetByTicketNumber("202606150007") },
	} {
		got, err := getter()
		require.NoError(t, err)
		assert.Equal(t, 7, got.ID)
		assert.Equal(t, "round trip", got.Title)
		assert.Equal(t, 2, got.TicketStateID)
		assert.Equal(t, 4, got.TicketPriorityID)
	}

	_, err := repo.GetByID(999)
	assert.ErrorIs(t, err, sql.ErrNoRows)
	_, err = repo.GetByTN("nope")
	assert.ErrorIs(t, err, sql.ErrNoRows)
	_, err = repo.GetByTicketNumber("nope")
	assert.ErrorIs(t, err, sql.ErrNoRows)
}

func TestTicketRepoUpdateChangesRow(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	seedTicket(t, db, 8, "202606150008", "old title", 1, 3, 1)

	ticket, err := repo.GetByID(8)
	require.NoError(t, err)
	ticket.Title = "new title"
	ticket.QueueID = 3
	ticket.TicketStateID = 2
	ticket.TicketPriorityID = 4
	ticket.ArchiveFlag = 1
	ticket.ChangeBy = 1
	require.NoError(t, repo.Update(ticket))

	got, err := repo.GetByID(8)
	require.NoError(t, err)
	assert.Equal(t, "new title", got.Title)
	assert.Equal(t, 3, got.QueueID)
	assert.Equal(t, 2, got.TicketStateID)
	assert.Equal(t, 4, got.TicketPriorityID)
	assert.Equal(t, 1, got.ArchiveFlag)
	assert.Equal(t, 1, int(got.ChangeBy))

	missing := &models.Ticket{ID: 999, Title: "ghost"}
	err = repo.Update(missing)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ticket not found")
}

func TestTicketRepoDelete(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	seedTicket(t, db, 9, "202606150009", "doomed", 1, 3, 1)

	require.NoError(t, repo.Delete(9))
	_, err := repo.GetByID(9)
	assert.ErrorIs(t, err, sql.ErrNoRows)

	err = repo.Delete(9)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ticket not found")
}

func TestTicketRepoListDefaultsAndPagination(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	for i := 1; i <= 30; i++ {
		seedTicket(t, db, 100+i, fmt.Sprintf("20260615%04d", i), fmt.Sprintf("ticket %d", i), 1, 3, 1)
	}

	resp, err := repo.List(&models.TicketListRequest{PerPage: 500})
	require.NoError(t, err)
	assert.Equal(t, 1, resp.Page)
	assert.Equal(t, 100, resp.PerPage, "PerPage must be capped at 100")
	assert.Equal(t, 30, resp.Total)
	assert.Equal(t, 1, resp.TotalPages)
	assert.Len(t, resp.Tickets, 30)

	resp, err = repo.List(&models.TicketListRequest{Page: 2, PerPage: 25})
	require.NoError(t, err)
	assert.Equal(t, 2, resp.Page)
	assert.Len(t, resp.Tickets, 5)
	assert.Equal(t, 2, resp.TotalPages)

	// Page defaults when unset.
	resp, err = repo.List(&models.TicketListRequest{})
	require.NoError(t, err)
	assert.Equal(t, 1, resp.Page)
	assert.Equal(t, 25, resp.PerPage)
	assert.Len(t, resp.Tickets, 25)
}

func TestTicketRepoListFilters(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)

	q3 := uint(3)
	s2 := uint(2)
	p4 := uint(4)
	arch1 := 1
	cust := uint(5)
	owner := uint(7)

	// id, tn, title, state, priority, queue — plus targeted updates below.
	seedTicket(t, db, 200, "202606150200", "Widget blue", 1, 3, 1)
	seedTicket(t, db, 201, "202606150201", "Gadget red", 2, 4, 1)
	seedTicket(t, db, 202, "202606150202", "Widget green", 3, 3, 3)
	seedTicket(t, db, 203, "202606150203", "Closed thing", 3, 3, 1)
	seedTicket(t, db, 204, "202606150204", "Archived widget", 1, 3, 1)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err := db.Exec(`UPDATE ticket SET archive_flag = 1 WHERE id = 204`)
	require.NoError(t, err)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`UPDATE ticket SET customer_id = '5' WHERE id IN (200, 202)`)
	require.NoError(t, err)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`UPDATE ticket SET user_id = 7 WHERE id = 201`)
	require.NoError(t, err)

	cases := []struct {
		name string
		req  models.TicketListRequest
		want []int
	}{
		{"queue", models.TicketListRequest{QueueID: &q3}, []int{202}},
		{"state", models.TicketListRequest{StateID: &s2}, []int{201}},
		{"priority", models.TicketListRequest{PriorityID: &p4}, []int{201}},
		{"customer", models.TicketListRequest{CustomerID: &cust}, []int{200, 202}},
		{"owner", models.TicketListRequest{OwnerID: &owner}, []int{201}},
		{"archive flag", models.TicketListRequest{ArchiveFlag: &arch1}, []int{204}},
		{"search title", models.TicketListRequest{Search: "widget"}, []int{200, 202, 204}},
		{"search tn", models.TicketListRequest{Search: "202606150201"}, []int{201}},
		{"exclude closed", models.TicketListRequest{ExcludeClosedStates: true}, []int{200, 201, 204}},
		{"state type names", models.TicketListRequest{StateTypeNames: []string{"new", "open"}}, []int{200, 201, 204}},
		{"accessible queues", models.TicketListRequest{AccessibleQueueIDs: []uint{3}}, []int{202}},
		{"date range", models.TicketListRequest{
			StartDate: new("2026-06-01 00:00:00"),
			EndDate:   new("2026-06-30 23:59:59"),
		}, []int{200, 201, 202, 203, 204}},
		{"date range excludes", models.TicketListRequest{
			StartDate: new("2026-07-01 00:00:00"),
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := repo.List(&tc.req)
			require.NoError(t, err)
			got := make([]int, 0, len(resp.Tickets))
			for _, tk := range resp.Tickets {
				got = append(got, tk.ID)
			}
			assert.ElementsMatch(t, tc.want, got)
		})
	}
}

func TestTicketRepoListOverdueOnly(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	now := time.Now().Unix()

	seedTicket(t, db, 300, "202606150300", "overdue open", 2, 3, 1)
	seedTicket(t, db, 301, "202606150301", "future open", 2, 3, 1)
	seedTicket(t, db, 302, "202606150302", "no escalation", 2, 3, 1)
	seedTicket(t, db, 303, "202606150303", "overdue closed", 3, 3, 1)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err := db.Exec(`UPDATE ticket SET escalation_time = ? WHERE id IN (300, 303)`, now-100)
	require.NoError(t, err)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`UPDATE ticket SET escalation_time = ? WHERE id = 301`, now+1000)
	require.NoError(t, err)

	resp, err := repo.List(&models.TicketListRequest{OverdueOnly: true})
	require.NoError(t, err)
	got := make([]int, 0, len(resp.Tickets))
	for _, tk := range resp.Tickets {
		got = append(got, tk.ID)
	}
	assert.ElementsMatch(t, []int{300}, got)
}

func TestTicketRepoListSorting(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	seedTicket(t, db, 400, "202606150400", "banana", 1, 3, 1)
	seedTicket(t, db, 401, "202606150401", "apple", 2, 4, 1)
	seedTicket(t, db, 402, "202606150402", "cherry", 3, 5, 1)

	list := func(sortBy, order string) []models.Ticket {
		resp, err := repo.List(&models.TicketListRequest{SortBy: sortBy, SortOrder: order})
		require.NoError(t, err)
		return resp.Tickets
	}
	titles := func(tickets []models.Ticket) []string {
		out := make([]string, 0, len(tickets))
		for _, tk := range tickets {
			out = append(out, tk.Title)
		}
		return out
	}
	tns := func(tickets []models.Ticket) []string {
		out := make([]string, 0, len(tickets))
		for _, tk := range tickets {
			out = append(out, tk.TicketNumber)
		}
		return out
	}

	assert.Equal(t, []string{"apple", "banana", "cherry"}, titles(list("title", "asc")))
	assert.Equal(t, []string{"cherry", "banana", "apple"}, titles(list("title", "desc")))
	assert.Equal(t, []string{"202606150400", "202606150401", "202606150402"}, tns(list("tn", "asc")))
	// Sort keys route to their columns: state and priority order by id.
	assert.Equal(t, []int{400, 401, 402}, idsOf(list("state", "asc")))
	assert.Equal(t, []int{400, 401, 402}, idsOf(list("priority", "asc")))
	// Unknown sort keys fall back to create_time.
	assert.Len(t, list("", "asc"), 3)
}

func TestTicketRepoGetTicketsByCustomerAndOwner(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)

	seedTicket(t, db, 500, "202606150500", "cust a", 1, 3, 1)
	seedTicket(t, db, 501, "202606150501", "cust b archived", 1, 3, 1)
	seedTicket(t, db, 502, "202606150502", "other customer", 1, 3, 1)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err := db.Exec(`UPDATE ticket SET customer_id = '5' WHERE id IN (500, 501)`)
	require.NoError(t, err)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`UPDATE ticket SET archive_flag = 1 WHERE id = 501`)
	require.NoError(t, err)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`UPDATE ticket SET user_id = 7, responsible_user_id = 8 WHERE id = 502`)
	require.NoError(t, err)

	tickets, err := repo.GetTicketsByCustomer(5, false)
	require.NoError(t, err)
	assert.Equal(t, []int{500}, idsOf(tickets))

	tickets, err = repo.GetTicketsByCustomer(5, true)
	require.NoError(t, err)
	assert.ElementsMatch(t, []int{500, 501}, idsOf(tickets))

	tickets, err = repo.GetTicketsByCustomer(99, true)
	require.NoError(t, err)
	assert.Empty(t, tickets)

	// Owner matches on user_id OR responsible_user_id.
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`UPDATE ticket SET user_id = 7 WHERE id = 500`)
	require.NoError(t, err)
	tickets, err = repo.GetTicketsByOwner(7, false)
	require.NoError(t, err)
	assert.ElementsMatch(t, []int{500, 502}, idsOf(tickets))
}

func TestTicketRepoGetTicketWithRelations(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	seedTicket(t, db, 600, "202606150600", "related", 2, 4, 1)

	ticket, err := repo.GetTicketWithRelations(600)
	require.NoError(t, err)
	require.NotNil(t, ticket.Queue)
	assert.Equal(t, "Raw", ticket.Queue.Name)
	assert.Equal(t, "inbox", ticket.Queue.Comment)
	require.NotNil(t, ticket.State)
	assert.Equal(t, "open", ticket.State.Name)
	require.NotNil(t, ticket.Priority)
	assert.Equal(t, "high", ticket.Priority.Name)

	_, err = repo.GetTicketWithRelations(999)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ticket not found")
}

func TestTicketRepoLockUnlock(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	seedTicket(t, db, 700, "202606150700", "lockable", 1, 3, 1)

	require.NoError(t, repo.LockTicket(700, 7, models.TicketLocked))
	got, err := repo.GetByID(700)
	require.NoError(t, err)
	assert.Equal(t, models.TicketLocked, got.TicketLockID)
	require.NotNil(t, got.UserID)
	assert.Equal(t, 7, *got.UserID)

	// Locking an already-locked ticket must fail.
	err = repo.LockTicket(700, 8, models.TicketLocked)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already locked or not found")

	err = repo.LockTicket(999, 7, models.TicketLocked)
	require.Error(t, err)

	require.NoError(t, repo.UnlockTicket(700, 7))
	got, err = repo.GetByID(700)
	require.NoError(t, err)
	assert.Equal(t, models.TicketUnlocked, got.TicketLockID)
}

func TestTicketRepoArchiveRestore(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	seedTicket(t, db, 800, "202606150800", "archivable", 1, 3, 1)

	require.NoError(t, repo.ArchiveTicket(800, 1))
	got, err := repo.GetByID(800)
	require.NoError(t, err)
	assert.Equal(t, 1, got.ArchiveFlag)

	require.NoError(t, repo.RestoreTicket(800, 1))
	got, err = repo.GetByID(800)
	require.NoError(t, err)
	assert.Equal(t, 0, got.ArchiveFlag)
}

func TestTicketRepoStatePriorityQueueUpdates(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	seedTicket(t, db, 900, "202606150900", "mutable", 1, 3, 1)

	require.NoError(t, repo.UpdateStatus(900, 2, 1))
	require.NoError(t, repo.UpdatePriority(900, 4, 1))
	require.NoError(t, repo.UpdateQueue(900, 3, 1))

	got, err := repo.GetByID(900)
	require.NoError(t, err)
	assert.Equal(t, 2, got.TicketStateID)
	assert.Equal(t, 4, got.TicketPriorityID)
	assert.Equal(t, 3, got.QueueID)

	// The *With variants must apply through a caller transaction.
	tx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	ctx := context.Background()
	require.NoError(t, repo.UpdateStatusWith(ctx, tx, 900, 3, 1))
	require.NoError(t, repo.UpdatePriorityWith(ctx, tx, 900, 5, 1))
	require.NoError(t, repo.UpdateQueueWith(ctx, tx, 900, 1, 1))
	require.NoError(t, tx.Commit())

	got, err = repo.GetByID(900)
	require.NoError(t, err)
	assert.Equal(t, 3, got.TicketStateID)
	assert.Equal(t, 5, got.TicketPriorityID)
	assert.Equal(t, 1, got.QueueID)
}

func TestTicketRepoLookupLists(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)

	queues, err := repo.GetQueues()
	require.NoError(t, err)
	names := make([]string, 0, len(queues))
	for _, q := range queues {
		names = append(names, q.Name)
	}
	assert.Equal(t, []string{"Closed", "Raw"}, names, "invalid queues excluded, ordered by name")

	states, err := repo.GetTicketStates()
	require.NoError(t, err)
	assert.Len(t, states, 5)
	assert.Equal(t, "closed successful", states[0].Name, "ordered by name")

	priorities, err := repo.GetTicketPriorities()
	require.NoError(t, err)
	assert.Len(t, priorities, 3)
	assert.Equal(t, uint(3), priorities[0].ID)
}

func TestTicketRepoCounts(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	seedTicket(t, db, 1000, "202606151000", "a", 1, 3, 1)
	seedTicket(t, db, 1001, "202606151001", "b", 2, 3, 1)
	seedTicket(t, db, 1002, "202606151002", "c", 2, 3, 1)

	count, err := repo.Count()
	require.NoError(t, err)
	assert.Equal(t, 3, count)

	count, err = repo.CountByStatus("open")
	require.NoError(t, err)
	assert.Equal(t, 2, count)

	count, err = repo.CountByStateID(1)
	require.NoError(t, err)
	assert.Equal(t, 1, count)

	count, err = repo.CountByStateID(99)
	require.NoError(t, err)
	assert.Equal(t, 0, count)
}

func TestTicketRepoAddHistoryEntryValidation(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	ctx := context.Background()

	var nilRepo *TicketRepository
	err := nilRepo.AddTicketHistoryEntry(ctx, nil, models.TicketHistoryInsert{TicketID: 1, HistoryType: "StateUpdate"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not initialized")

	err = repo.AddTicketHistoryEntry(ctx, nil, models.TicketHistoryInsert{TicketID: 0, HistoryType: "StateUpdate"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ticket id required")

	err = repo.AddTicketHistoryEntry(ctx, nil, models.TicketHistoryInsert{TicketID: 1, HistoryType: "   "})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "history type required")

	err = repo.AddTicketHistoryEntry(ctx, "not-a-querier", models.TicketHistoryInsert{TicketID: 1, HistoryType: "StateUpdate"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "historyQuerier")
}

func TestTicketRepoAddHistoryEntryResolvesTypes(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	ctx := context.Background()

	seedTicket(t, db, 1100, "202606151100", "typed", 1, 3, 1)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err := db.Exec(`UPDATE ticket SET type_id = 1 WHERE id = 1100`)
	require.NoError(t, err)
	seedTicket(t, db, 1101, "202606151101", "untyped", 1, 3, 1)

	// Explicit type wins.
	err = repo.AddTicketHistoryEntry(ctx, nil, models.TicketHistoryInsert{
		TicketID: 1100, HistoryType: "StateUpdate", Name: "state change",
		TypeID: 1, QueueID: 1, OwnerID: 0, PriorityID: 3, StateID: 2, CreatedBy: 1,
	})
	require.NoError(t, err)

	// No type on the ticket → the OTRS default "Unclassified" (id 1).
	err = repo.AddTicketHistoryEntry(ctx, nil, models.TicketHistoryInsert{
		TicketID: 1101, HistoryType: "CustomerUpdate", Name: "customer note",
		CreatedBy: 1,
	})
	require.NoError(t, err)

	// Unknown history type is created on demand; no explicit type, so the
	// ticket's own (missing) type must resolve to the Unclassified default.
	err = repo.AddTicketHistoryEntry(ctx, nil, models.TicketHistoryInsert{
		TicketID: 1101, HistoryType: "BrandNewType", Name: "first of its kind",
		CreatedBy: 1,
	})
	require.NoError(t, err)

	var count int
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	err = db.QueryRow(`SELECT COUNT(*) FROM ticket_history`).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 3, count)

	var brandNewID int
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	err = db.QueryRow(`SELECT id FROM ticket_history_type WHERE name = 'BrandNewType'`).Scan(&brandNewID)
	require.NoError(t, err)
	assert.NotZero(t, brandNewID)

	// The history rows must carry the resolved type ids.
	var untypedType, brandNewHistoryType int
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	err = db.QueryRow(`SELECT type_id, history_type_id FROM ticket_history th
		JOIN ticket_history_type tht ON tht.id = th.history_type_id
		WHERE tht.name = 'BrandNewType'`).Scan(&untypedType, &brandNewHistoryType)
	require.NoError(t, err)
	assert.Equal(t, 1, untypedType, "untyped ticket must resolve to Unclassified type id")
	assert.Equal(t, brandNewID, brandNewHistoryType)
}

func TestTicketRepoAddHistoryEntryInTx(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	ctx := context.Background()
	seedTicket(t, db, 1200, "202606151200", "tx history", 1, 3, 1)

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	err = repo.AddTicketHistoryEntry(ctx, tx, models.TicketHistoryInsert{
		TicketID: 1200, HistoryType: "StateUpdate", Name: "in tx",
		TypeID: 1, StateID: 2, CreatedBy: 1,
	})
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	var name string
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	err = db.QueryRow(`SELECT name FROM ticket_history WHERE ticket_id = 1200`).Scan(&name)
	require.NoError(t, err)
	assert.Equal(t, "in tx", name)
}

func TestTicketRepoHistoryTypeIDResolution(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	ctx := context.Background()

	// Existing type resolves case-insensitively.
	id, err := repo.getHistoryTypeID(ctx, "stateupdate")
	require.NoError(t, err)
	assert.Equal(t, 10, id)

	_, err = repo.getHistoryTypeID(ctx, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "history type name required")

	// Ticket type resolution: own type, else Unclassified, else missing ticket.
	seedTicket(t, db, 1300, "202606151300", "typed", 1, 3, 1)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`UPDATE ticket SET type_id = 1 WHERE id = 1300`)
	require.NoError(t, err)
	typeID, err := repo.historyTicketTypeID(ctx, 1300)
	require.NoError(t, err)
	assert.Equal(t, 1, typeID)

	seedTicket(t, db, 1301, "202606151301", "untyped", 1, 3, 1)
	typeID, err = repo.historyTicketTypeID(ctx, 1301)
	require.NoError(t, err)
	assert.Equal(t, 1, typeID, "must fall back to the Unclassified default")

	// A missing ticket also falls back to the default type.
	typeID, err = repo.historyTicketTypeID(ctx, 9999)
	require.NoError(t, err)
	assert.Equal(t, 1, typeID)
}

func TestTicketRepoHistoryTicketTypeIDWith(t *testing.T) {
	db := repoTestDB(t)
	ctx := context.Background()
	seedTicket(t, db, 1400, "202606151400", "typed", 1, 3, 1)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err := db.Exec(`UPDATE ticket SET type_id = 1 WHERE id = 1400`)
	require.NoError(t, err)

	id, err := historyTicketTypeIDWith(ctx, db, 1400)
	require.NoError(t, err)
	assert.Equal(t, 1, id)

	id, err = historyTicketTypeIDWith(ctx, db, 9999)
	require.NoError(t, err)
	assert.Equal(t, 1, id, "missing ticket falls back to Unclassified")
}

func TestTicketRepoHistoryTypeIDWithCreatesAndFinds(t *testing.T) {
	db := repoTestDB(t)
	ctx := context.Background()

	id, err := historyTypeIDWith(ctx, db, "StateUpdate")
	require.NoError(t, err)
	assert.Equal(t, 10, id)

	// Unknown name is created (non-tx path) and resolvable afterwards.
	id, err = historyTypeIDWith(ctx, db, "FreshType")
	require.NoError(t, err)
	assert.NotZero(t, id)
	again, err := historyTypeIDWith(ctx, db, "freshtype")
	require.NoError(t, err)
	assert.Equal(t, id, again)
}

func TestTicketRepoGetHistoryEntries(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)

	seedTicket(t, db, 1500, "202606151500", "history subject", 2, 4, 1)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err := db.Exec(`INSERT INTO article (id, ticket_id) VALUES (150, 1500)`)
	require.NoError(t, err)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`INSERT INTO article_data_mime (article_id, a_subject) VALUES (150, 'Article subject')`)
	require.NoError(t, err)

	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`INSERT INTO ticket_history (name, history_type_id, ticket_id, article_id, type_id, queue_id, owner_id, priority_id, state_id, create_time, create_by, change_time, change_by)
		VALUES ('older', 10, 1500, 150, 1, 1, 7, 4, 2, '2026-06-15 10:00:00', 1, '2026-06-15 10:00:00', 1)`)
	require.NoError(t, err)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`INSERT INTO ticket_history (name, history_type_id, ticket_id, article_id, type_id, queue_id, owner_id, priority_id, state_id, create_time, create_by, change_time, change_by)
		VALUES ('newer', 11, 1500, NULL, 1, 1, 7, 4, 1, '2026-06-16 10:00:00', 1, '2026-06-16 10:00:00', 1)`)
	require.NoError(t, err)
	// Noise for another ticket must not leak in.
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`INSERT INTO ticket_history (name, history_type_id, ticket_id, type_id, queue_id, owner_id, priority_id, state_id, create_time, create_by, change_time, change_by)
		VALUES ('other ticket', 10, 1501, 1, 1, 0, 0, 0, '2026-06-17 10:00:00', 1, '2026-06-17 10:00:00', 1)`)
	require.NoError(t, err)

	entries, err := repo.GetTicketHistoryEntries(1500, 0)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	// Newest first.
	assert.Equal(t, "newer", entries[0].Name)
	assert.Equal(t, "CustomerUpdate", entries[0].HistoryType)
	assert.Equal(t, "", entries[0].ArticleSubject)
	assert.Equal(t, "older", entries[1].Name)
	assert.Equal(t, "StateUpdate", entries[1].HistoryType)
	assert.Equal(t, "Article subject", entries[1].ArticleSubject)
	assert.Equal(t, "admin", entries[1].CreatorLogin)
	assert.Equal(t, "Ada Lovelace", entries[1].CreatorFullName)
	assert.Equal(t, "Raw", entries[1].QueueName)
	assert.Equal(t, "open", entries[1].StateName)
	assert.Equal(t, "high", entries[1].PriorityName)

	// Limit is honoured.
	entries, err = repo.GetTicketHistoryEntries(1500, 1)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "newer", entries[0].Name)

	// Tied create_time falls back to id DESC (newest row first).
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`INSERT INTO ticket_history (name, history_type_id, ticket_id, type_id, queue_id, owner_id, priority_id, state_id, create_time, create_by, change_time, change_by)
		VALUES ('tie-b', 10, 1500, 1, 1, 0, 0, 0, '2026-06-15 10:00:00', 1, '2026-06-15 10:00:00', 1)`)
	require.NoError(t, err)
	entries, err = repo.GetTicketHistoryEntries(1500, 10)
	require.NoError(t, err)
	require.Len(t, entries, 3)
	assert.Equal(t, "tie-b", entries[1].Name)
	assert.Equal(t, "older", entries[2].Name)
}

func TestTicketRepoGetTicketLinks(t *testing.T) {
	db := repoTestDB(t)
	repo := NewTicketRepository(db)
	seedTicket(t, db, 1600, "202606151600", "source", 1, 3, 1)
	seedTicket(t, db, 1601, "202606151601", "target", 1, 3, 1)

	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err := db.Exec(`INSERT INTO link_relation (source_object_id, source_key, target_object_id, target_key, type_id, state_id, create_time, create_by)
		VALUES (1, '1600', 1, '1601', 1, 1, '2026-06-15 10:00:00', 1)`)
	require.NoError(t, err)
	// A relation whose target is not a ticket must be skipped, not crash.
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`INSERT INTO link_relation (source_object_id, source_key, target_object_id, target_key, type_id, state_id, create_time, create_by)
		VALUES (1, '1600', 2, 'kb-1', 1, 1, '2026-06-15 11:00:00', 1)`)
	require.NoError(t, err)

	links, err := repo.GetTicketLinks(1600, 0)
	require.NoError(t, err)
	require.Len(t, links, 1)
	assert.Equal(t, uint(1601), links[0].RelatedTicketID)
	assert.Equal(t, "202606151601", links[0].RelatedTicketTN)
	assert.Equal(t, "target", links[0].RelatedTicketTitle)
	assert.Equal(t, "outbound", links[0].Direction)
	assert.Equal(t, "ParentChild", links[0].LinkType)
	assert.Equal(t, "valid", links[0].LinkState)
	assert.Equal(t, "admin", links[0].CreatorLogin)

	// From the target's side the same relation is inbound.
	links, err = repo.GetTicketLinks(1601, 10)
	require.NoError(t, err)
	require.Len(t, links, 1)
	assert.Equal(t, uint(1600), links[0].RelatedTicketID)
	assert.Equal(t, "inbound", links[0].Direction)

	// Unrelated ticket has no links.
	links, err = repo.GetTicketLinks(9999, 10)
	require.NoError(t, err)
	assert.Empty(t, links)
}

func idsOf(tickets []models.Ticket) []int {
	ids := make([]int, 0, len(tickets))
	for _, tk := range tickets {
		ids = append(ids, tk.ID)
	}
	return ids
}

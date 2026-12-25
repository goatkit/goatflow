package repository

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
)

// miscTestDB extends the ticket-domain fixture with the tables the
// priority/state/queue/maintenance/time-accounting repositories touch.
func miscTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db := repoTestDB(t)
	extra := []string{
		`CREATE TABLE system_maintenance (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			start_date INTEGER NOT NULL, stop_date INTEGER NOT NULL,
			comments TEXT, login_message TEXT, show_login_message INTEGER NOT NULL DEFAULT 0,
			notify_message TEXT, valid_id INTEGER NOT NULL DEFAULT 1,
			create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE time_accounting (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			ticket_id INTEGER NOT NULL, article_id INTEGER,
			time_unit DECIMAL(10,2) NOT NULL,
			create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
	}
	for _, stmt := range extra {
		// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
		_, err := db.Exec(stmt)
		require.NoError(t, err, stmt)
	}
	return db
}

// Regression: Update used to bind the entity ID into the first SET column
// (name), shifting every value and matching the wrong row in WHERE id = ?.
func TestTicketPriorityUpdateBindsColumnsCorrectly(t *testing.T) {
	db := miscTestDB(t)
	repo := NewTicketPriorityRepository(db)

	created := &models.TicketPriority{Name: "extra normal", ValidID: 1, Color: "#000000"}
	require.NoError(t, repo.Create(created))
	id := created.ID
	require.NotZero(t, id)

	prio := &models.TicketPriority{
		ID: id, Name: "renamed", ValidID: 2, Color: "#ffffff",
		ChangeTime: time.Now(), ChangeBy: 7,
	}
	require.NoError(t, repo.Update(prio))

	got, err := repo.GetByID(id)
	require.NoError(t, err)
	assert.Equal(t, "renamed", got.Name)
	assert.Equal(t, 2, got.ValidID)
	assert.Equal(t, "#ffffff", got.Color)
	assert.Equal(t, uint(7), got.ChangeBy)

	// With the old binding bug the UPDATE matched WHERE id = ChangeBy (no
	// such row) and failed with "not found"; the seeded row must be intact.
	seeded, err := repo.GetByID(3)
	require.NoError(t, err)
	assert.Equal(t, "normal", seeded.Name)
	assert.Equal(t, 1, seeded.ValidID)
}

func TestTicketPriorityUpdateMissingRow(t *testing.T) {
	db := miscTestDB(t)
	repo := NewTicketPriorityRepository(db)
	err := repo.Update(&models.TicketPriority{ID: 999, Name: "ghost", ValidID: 1})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestTicketPriorityRepoReads(t *testing.T) {
	db := miscTestDB(t)
	repo := NewTicketPriorityRepository(db)

	// Seed already contains 3=normal, 4=high, 5=very high (all valid).
	got, err := repo.GetByID(4)
	require.NoError(t, err)
	assert.Equal(t, "high", got.Name)

	_, err = repo.GetByID(999)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")

	byName, err := repo.GetByName("very high")
	require.NoError(t, err)
	assert.Equal(t, uint(5), byName.ID)

	_, err = repo.GetByName("nope")
	require.Error(t, err)

	def, err := repo.GetDefault()
	require.NoError(t, err)
	assert.Equal(t, "normal", def.Name)

	high, err := repo.GetHighPriorities()
	require.NoError(t, err)
	require.Len(t, high, 2)
	assert.Equal(t, "high", high[0].Name)
	assert.Equal(t, "very high", high[1].Name)

	list, err := repo.List()
	require.NoError(t, err)
	assert.Len(t, list, 3)
}

// Regression: same ID-into-first-column binding bug as the priority repo.
func TestTicketStateUpdateBindsColumnsCorrectly(t *testing.T) {
	db := miscTestDB(t)
	repo := NewTicketStateRepository(db)

	comments := "old comment"
	created := &models.TicketState{
		Name: "scratch state", TypeID: 1, Comments: &comments, ValidID: 1,
		CreateTime: time.Now(), CreateBy: 1, ChangeTime: time.Now(), ChangeBy: 1,
	}
	require.NoError(t, repo.Create(created))
	id := created.ID
	require.NotZero(t, id)

	newComments := "updated comment"
	state := &models.TicketState{
		ID: id, Name: "renamed state", TypeID: 2, Comments: &newComments, ValidID: 1,
		ChangeTime: time.Now(), ChangeBy: 3,
	}
	require.NoError(t, repo.Update(state))

	got, err := repo.GetByID(id)
	require.NoError(t, err)
	assert.Equal(t, "renamed state", got.Name)
	assert.Equal(t, 2, got.TypeID)
	require.NotNil(t, got.Comments)
	assert.Equal(t, "updated comment", *got.Comments)
	assert.Equal(t, uint(3), got.ChangeBy)
}

func TestTicketStateUpdateMissingRow(t *testing.T) {
	db := miscTestDB(t)
	repo := NewTicketStateRepository(db)
	err := repo.Update(&models.TicketState{ID: 999, Name: "ghost", TypeID: 1, ValidID: 1})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestTicketStateRepoReads(t *testing.T) {
	db := miscTestDB(t)
	repo := NewTicketStateRepository(db)

	got, err := repo.GetByID(2)
	require.NoError(t, err)
	assert.Equal(t, "open", got.Name)

	_, err = repo.GetByID(999)
	require.Error(t, err)

	byName, err := repo.GetByName("closed successful")
	require.NoError(t, err)
	assert.Equal(t, uint(3), byName.ID)

	_, err = repo.GetByName("nope")
	require.Error(t, err)

	byType, err := repo.GetByTypeID(1)
	require.NoError(t, err)
	require.Len(t, byType, 1)
	assert.Equal(t, "new", byType[0].Name)

	list, err := repo.List()
	require.NoError(t, err)
	assert.Len(t, list, 5)
}

func TestQueueRepositoryCRUD(t *testing.T) {
	db := miscTestDB(t)
	repo := NewQueueRepository(db)

	// Seed: 1=Raw(valid), 2=Junk(invalid), 3=Closed(valid).
	got, err := repo.GetByID(1)
	require.NoError(t, err)
	assert.Equal(t, "Raw", got.Name)
	assert.Equal(t, "inbox", got.Comment)
	assert.Equal(t, uint(1), got.GroupID)

	_, err = repo.GetByID(999)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")

	byName, err := repo.GetByName("Closed")
	require.NoError(t, err)
	assert.Equal(t, uint(3), byName.ID)

	_, err = repo.GetByName("Junk-invisible")
	require.Error(t, err, "invalid queues must not resolve by name")

	active, err := repo.List()
	require.NoError(t, err)
	assert.Len(t, active, 2)
	all, err := repo.ListAll()
	require.NoError(t, err)
	assert.Len(t, all, 3, "ListAll includes invalid queues")
	assert.Equal(t, "Closed", all[0].Name, "ordered by name")
	assert.Equal(t, "users", all[0].GroupName)

	comment := "created comment"
	q := &models.Queue{Name: "New Queue", GroupID: 1, ValidID: 1, Comment: comment,
		CreateTime: time.Now(), CreateBy: 1, ChangeTime: time.Now(), ChangeBy: 1}
	require.NoError(t, repo.Create(q))
	assert.NotZero(t, q.ID)

	created, err := repo.GetByID(q.ID)
	require.NoError(t, err)
	assert.Equal(t, "New Queue", created.Name)
	assert.Equal(t, comment, created.Comment)

	q.Name = "Updated Queue"
	q.Comment = ""
	q.ChangeTime = time.Now()
	require.NoError(t, repo.Update(q))
	updated, err := repo.GetByID(q.ID)
	require.NoError(t, err)
	assert.Equal(t, "Updated Queue", updated.Name)
	assert.Empty(t, updated.Comment, "empty comment stores NULL")

	err = repo.Update(&models.Queue{ID: 999, Name: "ghost", GroupID: 1, ValidID: 1})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestQueueRepositoryCreateTx(t *testing.T) {
	db := miscTestDB(t)
	repo := NewQueueRepository(db)
	tx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)

	q := &models.Queue{Name: "Tx Queue", GroupID: 1, ValidID: 1,
		CreateTime: time.Now(), CreateBy: 1, ChangeTime: time.Now(), ChangeBy: 1}
	require.NoError(t, repo.CreateTx(tx, q))
	assert.NotZero(t, q.ID)
	require.NoError(t, tx.Rollback())

	_, err = repo.GetByID(q.ID)
	require.Error(t, err)
}

func TestSystemMaintenanceRepositoryLifecycle(t *testing.T) {
	db := miscTestDB(t)
	repo := NewSystemMaintenanceRepository(db)
	now := time.Now().Unix()
	loginMsg := "down for upgrades"

	m := &models.SystemMaintenance{
		StartDate: now - 60, StopDate: now + 60,
		Comments: "weekly", LoginMessage: &loginMsg, ShowLoginMessage: 1,
		ValidID: 1, CreateBy: 1, ChangeBy: 1,
	}
	require.NoError(t, repo.Create(m))
	assert.NotZero(t, m.ID)
	assert.False(t, m.CreateTime.IsZero())

	got, err := repo.GetByID(m.ID)
	require.NoError(t, err)
	assert.Equal(t, "weekly", got.Comments)
	require.NotNil(t, got.LoginMessage)
	assert.Equal(t, loginMsg, *got.LoginMessage)

	_, err = repo.GetByID(999)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")

	// Active window covers now.
	active, err := repo.IsActive()
	require.NoError(t, err)
	require.NotNil(t, active)
	assert.Equal(t, m.ID, active.ID)

	// Upcoming within 24h: a second record starting soon.
	soon := &models.SystemMaintenance{
		StartDate: now + 3600, StopDate: now + 7200, ValidID: 1, CreateBy: 1, ChangeBy: 1,
	}
	require.NoError(t, repo.Create(soon))
	coming, err := repo.IsComing(120)
	require.NoError(t, err)
	require.NotNil(t, coming)
	assert.Equal(t, soon.ID, coming.ID)

	coming, err = repo.IsComing(1)
	require.NoError(t, err)
	assert.Nil(t, coming, "record starts beyond the window")

	// Update + Delete.
	m.Comments = "updated"
	m.StartDate = now - 30
	m.StopDate = now + 30
	require.NoError(t, repo.Update(m))
	updated, err := repo.GetByID(m.ID)
	require.NoError(t, err)
	assert.Equal(t, "updated", updated.Comments)

	err = repo.Update(&models.SystemMaintenance{ID: 999, ValidID: 1})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")

	list, err := repo.List()
	require.NoError(t, err)
	assert.Len(t, list, 2)

	require.NoError(t, repo.Delete(m.ID))
	err = repo.Delete(m.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")

	valid, err := repo.ListValid()
	require.NoError(t, err)
	assert.Len(t, valid, 1)
}

func TestSystemMaintenanceInactiveAndNotComing(t *testing.T) {
	db := miscTestDB(t)
	repo := NewSystemMaintenanceRepository(db)

	// No rows at all: both probes return (nil, nil).
	active, err := repo.IsActive()
	require.NoError(t, err)
	assert.Nil(t, active)
	coming, err := repo.IsComing(60)
	require.NoError(t, err)
	assert.Nil(t, coming)

	// An invalid (valid_id=2) active-window record must not surface.
	now := time.Now().Unix()
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`INSERT INTO system_maintenance
		(start_date, stop_date, comments, show_login_message, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?,?, '', 0, 2, '2026-01-01 00:00:00', 1, '2026-01-01 00:00:00', 1)`, now-60, now+60)
	require.NoError(t, err)
	active, err = repo.IsActive()
	require.NoError(t, err)
	assert.Nil(t, active)
}

func TestFindDuePendingReminders(t *testing.T) {
	db := miscTestDB(t)
	repo := NewTicketRepository(db)
	ctx := context.Background()
	now := time.Now()

	// State 5 is 'pending reminder' (type 4); state 2 is 'open'.
	seedTicket(t, db, 2000, "202606152000", "due yesterday", 5, 3, 1)
	seedTicket(t, db, 2001, "202606152001", "due in future", 5, 3, 1)
	seedTicket(t, db, 2002, "202606152002", "legacy no date", 5, 3, 1)
	seedTicket(t, db, 2003, "202606152003", "archived pending", 5, 3, 1)
	seedTicket(t, db, 2004, "202606152004", "open not pending", 2, 3, 1)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err := db.Exec(`UPDATE ticket SET
		until_time = CASE id
			WHEN 2000 THEN ?
			WHEN 2001 THEN ?
			WHEN 2003 THEN ?
			ELSE 0 END,
		archive_flag = CASE WHEN id = 2003 THEN 1 ELSE 0 END,
		user_id = CASE WHEN id = 2000 THEN 7 ELSE NULL END,
		responsible_user_id = CASE WHEN id = 2002 THEN 8 ELSE NULL END
		WHERE id BETWEEN 2000 AND 2004`,
		now.Add(-24*time.Hour).Unix(), now.Add(24*time.Hour).Unix(), now.Add(-time.Hour).Unix())
	require.NoError(t, err)

	reminders, err := repo.FindDuePendingReminders(ctx, now, 0)
	require.NoError(t, err)
	// Due: past deadline (2000) and legacy no-date (2002); future and
	// archived excluded, non-pending state excluded. Legacy rows sort first.
	require.Len(t, reminders, 2)
	assert.Equal(t, 2002, reminders[0].TicketID)
	assert.Equal(t, 2000, reminders[1].TicketID)
	assert.Equal(t, "pending reminder", reminders[0].StateName)
	assert.Equal(t, "Raw", reminders[0].QueueName)
	require.NotNil(t, reminders[1].OwnerUserID)
	assert.Equal(t, 7, *reminders[1].OwnerUserID)
	require.NotNil(t, reminders[0].ResponsibleUserID)
	assert.Equal(t, 8, *reminders[0].ResponsibleUserID)
	assert.Equal(t, now.Add(-24*time.Hour).Unix(), reminders[1].PendingUntil.Unix())

	// Limit is honoured.
	reminders, err = repo.FindDuePendingReminders(ctx, now, 1)
	require.NoError(t, err)
	assert.Len(t, reminders, 1)
}

func TestAutoClosePendingTickets(t *testing.T) {
	db := miscTestDB(t)
	repo := NewTicketRepository(db)
	ctx := context.Background()
	now := time.Now()

	// 4 = 'pending auto close+', 3 = 'closed successful'.
	seedTicket(t, db, 3000, "202606153000", "expired deadline", 4, 3, 1)
	seedTicket(t, db, 3001, "202606153001", "future deadline", 4, 3, 1)
	seedTicket(t, db, 3002, "202606153002", "legacy no date", 4, 3, 1)
	seedTicket(t, db, 3003, "202606153003", "archived", 4, 3, 1)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err := db.Exec(`UPDATE ticket SET
		until_time = CASE id WHEN 3000 THEN ? WHEN 3001 THEN ? ELSE 0 END,
		archive_flag = CASE WHEN id = 3003 THEN 1 ELSE 0 END
		WHERE id BETWEEN 3000 AND 3003`,
		now.Add(-time.Hour).Unix(), now.Add(time.Hour).Unix())
	require.NoError(t, err)

	// Empty transition map is a no-op.
	res, err := repo.AutoClosePendingTickets(ctx, now, nil, 1)
	require.NoError(t, err)
	assert.Equal(t, int64(0), res.Total)

	res, err = repo.AutoClosePendingTickets(ctx, now, map[string]string{"pending auto close+": "closed successful"}, 1)
	require.NoError(t, err)
	assert.Equal(t, int64(2), res.Total)
	assert.Equal(t, int64(2), res.Transitions["pending auto close+"])

	// Rows moved, deadlines cleared, history recorded.
	var state3000, until3000, future3001, archived3003 int
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	require.NoError(t, db.QueryRow(`SELECT ticket_state_id, until_time FROM ticket WHERE id = 3000`).Scan(&state3000, &until3000))
	assert.Equal(t, 3, state3000)
	assert.Equal(t, 0, until3000)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	require.NoError(t, db.QueryRow(`SELECT ticket_state_id FROM ticket WHERE id = 3001`).Scan(&future3001))
	assert.Equal(t, 4, future3001, "future deadline must not be touched")
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	require.NoError(t, db.QueryRow(`SELECT ticket_state_id FROM ticket WHERE id = 3003`).Scan(&archived3003))
	assert.Equal(t, 4, archived3003, "archived tickets must not be touched")

	var historyName string
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	require.NoError(t, db.QueryRow(`SELECT name FROM ticket_history WHERE ticket_id = 3000`).Scan(&historyName))
	assert.Equal(t, "Auto-close: pending auto close+ -> closed successful", historyName)

	// Unknown state name must fail loudly.
	_, err = repo.AutoClosePendingTickets(ctx, now, map[string]string{"no-such-state": "closed successful"}, 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestTicketQueueResolver(t *testing.T) {
	db := miscTestDB(t)
	resolver := &TicketQueueResolverImpl{}
	seedTicket(t, db, 4000, "202606154000", "resolvable", 1, 3, 9)

	// By tn.
	out, err := resolver.ResolveTickets(db, "202606154000")
	require.NoError(t, err)
	require.Len(t, out, 1)
	assert.Equal(t, uint64(4000), out[0].ID)
	assert.Equal(t, uint(9), out[0].QueueID)

	// By numeric id (same ticket) — one resolution, no duplicate.
	out, err = resolver.ResolveTickets(db, "4000")
	require.NoError(t, err)
	require.Len(t, out, 1)
	assert.Equal(t, uint64(4000), out[0].ID)

	// A numeric identifier whose tn belongs to a different ticket resolves
	// to both.
	seedTicket(t, db, 4001, "4002", "tn naming another id", 1, 3, 8)
	seedTicket(t, db, 4002, "4002-own-tn", "id-named ticket", 1, 3, 7)
	out, err = resolver.ResolveTickets(db, "4002")
	require.NoError(t, err)
	require.Len(t, out, 2, "both the tn match and the id match must be returned")

	// Unknown identifier.
	_, err = resolver.ResolveTickets(db, "no-such-ticket")
	assert.ErrorIs(t, err, sql.ErrNoRows)
}

func TestTimeAccountingRepository(t *testing.T) {
	db := miscTestDB(t)
	repo := NewTimeAccountingRepository(db)
	seedTicket(t, db, 5000, "202606155000", "timed", 1, 3, 1)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err := db.Exec(`INSERT INTO article (id, ticket_id) VALUES (500, 5000)`)
	require.NoError(t, err)

	articleID := 500
	id, err := repo.Create(&models.TimeAccounting{
		TicketID: 5000, ArticleID: &articleID, TimeUnit: 90, CreateBy: 1, ChangeBy: 1,
	})
	require.NoError(t, err)
	assert.NotZero(t, id)

	items, err := repo.ListByTicket(5000)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, 90, items[0].TimeUnit)
	assert.Equal(t, 5000, items[0].TicketID)
	require.NotNil(t, items[0].ArticleID)
	assert.Equal(t, 500, *items[0].ArticleID)
	assert.False(t, items[0].CreateTime.IsZero())

	// Rounding: stored decimals round to whole minutes.
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`INSERT INTO time_accounting (ticket_id, article_id, time_unit, create_time, create_by, change_time, change_by)
		VALUES (5000, NULL, 12.6, '2026-06-15 11:00:00', 1, '2026-06-15 11:00:00', 1)`)
	require.NoError(t, err)
	items, err = repo.ListByTicket(5000)
	require.NoError(t, err)
	require.Len(t, items, 2)
	// Ordered by create_time ASC: the June row precedes the just-created one.
	assert.Equal(t, 13, items[0].TimeUnit)
	assert.Equal(t, 90, items[1].TimeUnit)
	orderedByCreate(t, items)

	empty, err := repo.ListByTicket(9999)
	require.NoError(t, err)
	assert.Empty(t, empty)
}

func orderedByCreate(t *testing.T, items []models.TimeAccounting) {
	t.Helper()
	for i := 1; i < len(items); i++ {
		if items[i].CreateTime.Before(items[i-1].CreateTime) {
			t.Fatalf("time accounting not ordered by create_time: %v then %v", items[i-1].CreateTime, items[i].CreateTime)
		}
	}
}

// PriorityRepository (the legacy alias repo) must read the same table.
func TestPriorityRepositoryReads(t *testing.T) {
	db := miscTestDB(t)
	repo := NewPriorityRepository(db)

	got, err := repo.GetByID(3)
	require.NoError(t, err)
	assert.Equal(t, "normal", got.Name)

	_, err = repo.GetByID(999)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")

	byName, err := repo.GetByName("high")
	require.NoError(t, err)
	assert.Equal(t, uint(4), byName.ID)

	list, err := repo.List()
	require.NoError(t, err)
	assert.Len(t, list, 3)
}

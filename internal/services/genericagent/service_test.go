package genericagent

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/lookups"
	"github.com/goatkit/goatflow/internal/repository"
	"github.com/goatkit/goatflow/internal/service"
	"github.com/goatkit/goatflow/internal/storage"
	"github.com/goatkit/goatflow/internal/ticketnumber"
	"github.com/goatkit/goatflow/internal/ticketutil"
)

func TestService_shouldRun(t *testing.T) {
	// Fixed time: Wednesday, Jan 15, 2025, 10:30:00 UTC
	fixedNow := time.Date(2025, 1, 15, 10, 30, 0, 0, time.UTC)

	svc := &Service{
		now: func() time.Time { return fixedNow },
	}

	tests := []struct {
		name     string
		job      *models.GenericAgentJob
		expected bool
	}{
		{
			name: "no schedule defined",
			job: &models.GenericAgentJob{
				Name:   "test",
				Config: map[string]string{},
			},
			expected: false,
		},
		{
			name: "matching day, hour, minute",
			job: &models.GenericAgentJob{
				Name: "test",
				Config: map[string]string{
					"ScheduleDays[0]":    "3", // Wednesday
					"ScheduleHours[0]":   "10",
					"ScheduleMinutes[0]": "30",
				},
			},
			expected: true,
		},
		{
			name: "wrong day",
			job: &models.GenericAgentJob{
				Name: "test",
				Config: map[string]string{
					"ScheduleDays[0]":    "1", // Monday
					"ScheduleHours[0]":   "10",
					"ScheduleMinutes[0]": "30",
				},
			},
			expected: false,
		},
		{
			name: "wrong hour",
			job: &models.GenericAgentJob{
				Name: "test",
				Config: map[string]string{
					"ScheduleDays[0]":    "3",
					"ScheduleHours[0]":   "9", // Wrong hour
					"ScheduleMinutes[0]": "30",
				},
			},
			expected: false,
		},
		{
			name: "wrong minute",
			job: &models.GenericAgentJob{
				Name: "test",
				Config: map[string]string{
					"ScheduleDays[0]":    "3",
					"ScheduleHours[0]":   "10",
					"ScheduleMinutes[0]": "0", // Wrong minute
				},
			},
			expected: false,
		},
		{
			name: "multiple days include current",
			job: &models.GenericAgentJob{
				Name: "test",
				Config: map[string]string{
					"ScheduleDays[0]":    "1",
					"ScheduleDays[1]":    "3", // Wednesday - matches
					"ScheduleDays[2]":    "5",
					"ScheduleHours[0]":   "10",
					"ScheduleMinutes[0]": "30",
				},
			},
			expected: true,
		},
		{
			name: "no day restriction",
			job: &models.GenericAgentJob{
				Name: "test",
				Config: map[string]string{
					"ScheduleHours[0]":   "10",
					"ScheduleMinutes[0]": "30",
				},
			},
			expected: true,
		},
		{
			name: "already run this minute",
			job: &models.GenericAgentJob{
				Name:      "test",
				LastRunAt: &fixedNow,
				Config: map[string]string{
					"ScheduleDays[0]":    "3",
					"ScheduleHours[0]":   "10",
					"ScheduleMinutes[0]": "30",
				},
			},
			expected: false,
		},
		{
			name: "last run was previous minute",
			job: &models.GenericAgentJob{
				Name:      "test",
				LastRunAt: func() *time.Time { t := fixedNow.Add(-1 * time.Minute); return &t }(),
				Config: map[string]string{
					"ScheduleDays[0]":    "3",
					"ScheduleHours[0]":   "10",
					"ScheduleMinutes[0]": "30",
				},
			},
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := svc.shouldRun(tt.job, fixedNow)
			if got != tt.expected {
				t.Errorf("shouldRun() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestContainsInt(t *testing.T) {
	tests := []struct {
		slice    []int
		val      int
		expected bool
	}{
		{[]int{1, 2, 3}, 2, true},
		{[]int{1, 2, 3}, 4, false},
		{[]int{}, 1, false},
		{nil, 1, false},
		{[]int{0}, 0, true},
	}

	for _, tt := range tests {
		got := containsInt(tt.slice, tt.val)
		if got != tt.expected {
			t.Errorf("containsInt(%v, %d) = %v, want %v", tt.slice, tt.val, got, tt.expected)
		}
	}
}

func TestMakePlaceholders(t *testing.T) {
	tests := []struct {
		count    int
		expected string
	}{
		{0, ""},
		{1, "?"},
		{3, "?, ?, ?"},
		{5, "?, ?, ?, ?, ?"},
	}

	for _, tt := range tests {
		idx := 0
		got := makePlaceholders(tt.count, &idx)
		if got != tt.expected {
			t.Errorf("makePlaceholders(%d) = %q, want %q", tt.count, got, tt.expected)
		}
	}
}

func genericAgentTestDB(t *testing.T) *sql.DB {
	t.Helper()
	require.NoError(t, database.InitTestDB())
	db, err := database.GetDB()
	require.NoError(t, err)
	require.NotNil(t, db)
	gen, err := ticketnumber.Resolve("DateChecksum", "10", nil)
	require.NoError(t, err)
	repository.SetTicketNumberGenerator(gen, ticketnumber.NewDBStore(db, "10"))
	t.Cleanup(func() { repository.SetTicketNumberGenerator(nil, nil) })
	return db
}

func cleanupTicketRow(db *sql.DB, ticketID int) {
	for _, q := range []string{
		"DELETE FROM article_data_mime_attachment WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)",
		"DELETE FROM article_data_mime_plain WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)",
		"DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)",
		"DELETE FROM ticket_flag WHERE ticket_id = ?",
		"DELETE FROM ticket_history WHERE ticket_id = ?",
		"DELETE FROM article WHERE ticket_id = ?",
		"DELETE FROM ticket WHERE id = ?",
	} {
		_, _ = db.Exec(database.ConvertPlaceholders(q), ticketID)
	}
}

func cleanupJobRows(db *sql.DB, jobName string) {
	_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM generic_agent_jobs WHERE job_name = ?"), jobName)
}

func createFixtureTicket(t *testing.T, db *sql.DB, title, customerID, customerUser string, queueID, stateID, priorityID int) int {
	t.Helper()
	ticketRepo := repository.NewTicketRepository(db)
	articleRepo := repository.NewArticleRepository(db)
	svc := service.NewTicketService(ticketRepo, service.WithArticleRepository(articleRepo))

	in := service.CreateTicketInput{
		Title:          title,
		QueueID:        queueID,
		StateID:        stateID,
		PriorityID:     priorityID,
		UserID:         1,
		CustomerID:     customerID,
		CustomerUserID: customerUser,
		Body:           "Initial body for " + title,
	}
	if stateID > 0 {
		typeName, err := lookups.StateTypeNameOfState(context.Background(), db, stateID)
		require.NoError(t, err)
		if lookups.IsPendingStateType(typeName) {
			in.PendingUntil = ticketutil.EnsurePendingTime(0)
		}
	}
	ticket, err := svc.Create(context.Background(), in)
	require.NoError(t, err)
	require.Positive(t, ticket.ID)
	t.Cleanup(func() { cleanupTicketRow(db, ticket.ID) })
	return ticket.ID
}

func TestService_NilSafetyAndGuards(t *testing.T) {
	db := genericAgentTestDB(t)
	ctx := context.Background()

	// Nil options / nil logger / nil now func must keep defaults and not panic.
	svc := NewService(db, nil, WithLogger(nil), WithNowFunc(nil))
	require.NotNil(t, svc.logger)
	require.NotNil(t, svc.now)
	assert.False(t, svc.shouldRun(nil, time.Now()))

	// Nil receiver / nil DB return errors rather than panicking.
	var nilSvc *Service
	assert.Error(t, nilSvc.ExecuteAllDueJobs(ctx))
	assert.Error(t, nilSvc.ExecuteJob(ctx, &models.GenericAgentJob{Name: "x"}, 1))

	noDB := &Service{logger: log.New(&bytes.Buffer{}, "", 0), now: time.Now}
	assert.Error(t, noDB.ExecuteAllDueJobs(ctx))
	assert.Error(t, noDB.ExecuteJob(ctx, &models.GenericAgentJob{Name: "x"}, 1))

	// Nil job returns error.
	assert.Error(t, svc.ExecuteJob(ctx, nil, 1))
}

func TestService_MatchTicketsFilters(t *testing.T) {
	db := genericAgentTestDB(t)
	ctx := context.Background()
	fixedNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	svc := NewService(db, WithLogger(log.New(&bytes.Buffer{}, "", 0)), WithNowFunc(func() time.Time { return fixedNow }))

	tag := fmt.Sprintf("ga-match-%d", time.Now().UnixNano())

	// Query valid lookup IDs from the test database.
	var q1, q2 int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT id FROM queue WHERE valid_id = 1 ORDER BY id ASC LIMIT 1")).Scan(&q1))
	err := db.QueryRow(database.ConvertPlaceholders(
		"SELECT id FROM queue WHERE valid_id = 1 AND id <> ? ORDER BY id ASC LIMIT 1"), q1).Scan(&q2)
	if err != nil {
		q2 = q1
	}

	openStateID, err := lookups.ID(ctx, db, lookups.StateLookup, "open")
	require.NoError(t, err)
	newStateID, err := lookups.ID(ctx, db, lookups.StateLookup, "new")
	require.NoError(t, err)

	var typeID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT id FROM ticket_type WHERE valid_id = 1 ORDER BY id ASC LIMIT 1")).Scan(&typeID))

	// Create two distinct fixture tickets scoped by unique customer prefix.
	t1 := createFixtureTicket(t, db, tag+"-alpha-title", tag+"-acme", tag+"-alice@acme.test", q1, openStateID, 3)
	t2 := createFixtureTicket(t, db, tag+"-beta-title", tag+"-beta", tag+"-bob@beta.test", q2, newStateID, 5)

	// Set deterministic timestamps, lock, type, pending and escalation times.
	_, err = db.ExecContext(ctx, database.ConvertPlaceholders(`
		UPDATE ticket
		SET type_id = ?, ticket_lock_id = 2,
		    create_time = ?, change_time = ?,
		    until_time = ?, escalation_time = ?
		WHERE id = ?`),
		typeID,
		fixedNow.Add(-120*time.Minute),
		fixedNow.Add(-90*time.Minute),
		fixedNow.Add(-60*time.Minute).Unix(),
		fixedNow.Add(-45*time.Minute).Unix(),
		t1,
	)
	require.NoError(t, err)

	_, err = db.ExecContext(ctx, database.ConvertPlaceholders(`
		UPDATE ticket
		SET type_id = ?, ticket_lock_id = 1,
		    create_time = ?, change_time = ?,
		    until_time = ?, escalation_time = ?
		WHERE id = ?`),
		typeID,
		fixedNow.Add(-10*time.Minute),
		fixedNow.Add(-5*time.Minute),
		fixedNow.Add(-5*time.Minute).Unix(),
		fixedNow.Add(-5*time.Minute).Unix(),
		t2,
	)
	require.NoError(t, err)

	// No criteria -> nil slice, never matches everything.
	ids, err := svc.matchTickets(ctx, &models.GenericAgentJob{Name: tag + "-empty", Config: map[string]string{}})
	require.NoError(t, err)
	assert.Empty(t, ids)

	// Exact + wildcard customer_id, customer_user_id, title.
	ids, err = svc.matchTickets(ctx, &models.GenericAgentJob{
		Name: tag,
		Config: map[string]string{
			"CustomerID":        tag + "-acme",
			"CustomerUserLogin": tag + "-alice*",
			"Title":             tag + "-alpha*",
			"StateIDs":          strconv.Itoa(openStateID),
			"QueueIDs":          strconv.Itoa(q1),
			"PriorityIDs":       "3",
			"TypeIDs":           strconv.Itoa(typeID),
			"LockIDs":           "2",
			"OwnerIDs":          "1",
		},
	})
	require.NoError(t, err)
	assert.Equal(t, []int{t1}, ids)

	// Wildcard CustomerID matches both t1 and t2.
	ids, err = svc.matchTickets(ctx, &models.GenericAgentJob{
		Name:   tag,
		Config: map[string]string{"CustomerID": tag + "-*"},
	})
	require.NoError(t, err)
	assert.Equal(t, []int{t1, t2}, ids)

	// Older / newer create_time, change_time, until_time, escalation_time filters.
	cases := []struct {
		name string
		cfg  map[string]string
		want []int
	}{
		{
			name: "create older than 30m",
			cfg:  map[string]string{"CustomerID": tag + "-*", "TicketCreateTimeOlderMinutes": "30"},
			want: []int{t1},
		},
		{
			name: "create newer than 30m",
			cfg:  map[string]string{"CustomerID": tag + "-*", "TicketCreateTimeNewerMinutes": "30"},
			want: []int{t2},
		},
		{
			name: "change older than 30m",
			cfg:  map[string]string{"CustomerID": tag + "-*", "TicketChangeTimeOlderMinutes": "30"},
			want: []int{t1},
		},
		{
			name: "change newer than 30m",
			cfg:  map[string]string{"CustomerID": tag + "-*", "TicketChangeTimeNewerMinutes": "30"},
			want: []int{t2},
		},
		{
			name: "pending older than 30m",
			cfg:  map[string]string{"CustomerID": tag + "-*", "TicketPendingTimeOlderMinutes": "30"},
			want: []int{t1},
		},
		{
			name: "pending newer than 30m",
			cfg:  map[string]string{"CustomerID": tag + "-*", "TicketPendingTimeNewerMinutes": "30"},
			want: []int{t2},
		},
		{
			name: "escalation older than 20m",
			cfg:  map[string]string{"CustomerID": tag + "-*", "TicketEscalationTimeOlderMinutes": "20"},
			want: []int{t1},
		},
		{
			name: "escalation newer than 20m",
			cfg:  map[string]string{"CustomerID": tag + "-*", "TicketEscalationTimeNewerMinutes": "20"},
			want: []int{t2},
		},
		{
			name: "exact title",
			cfg:  map[string]string{"Title": tag + "-beta-title", "CustomerUserLogin": tag + "-bob@beta.test"},
			want: []int{t2},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := svc.matchTickets(ctx, &models.GenericAgentJob{Name: tag, Config: tc.cfg})
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestService_ApplyActionsMutationsPendingAndNotes(t *testing.T) {
	db := genericAgentTestDB(t)
	ctx := context.Background()
	fixedNow := time.Date(2026, 7, 1, 9, 0, 0, 0, time.UTC)
	svc := NewService(db, WithLogger(log.New(&bytes.Buffer{}, "", 0)), WithNowFunc(func() time.Time { return fixedNow }))

	tag := fmt.Sprintf("ga-act-%d", time.Now().UnixNano())
	t.Cleanup(func() { cleanupJobRows(db, tag) })

	var q1, q2 int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT id FROM queue WHERE valid_id = 1 ORDER BY id ASC LIMIT 1")).Scan(&q1))
	if err := db.QueryRow(database.ConvertPlaceholders(
		"SELECT id FROM queue WHERE valid_id = 1 AND id <> ? ORDER BY id ASC LIMIT 1"), q1).Scan(&q2); err != nil {
		q2 = q1
	}

	openStateID, err := lookups.ID(ctx, db, lookups.StateLookup, "open")
	require.NoError(t, err)
	pendingStateID, err := lookups.ID(ctx, db, lookups.StateLookup, "pending reminder")
	require.NoError(t, err)
	closedStateID, err := lookups.ID(ctx, db, lookups.StateLookup, "closed successful")
	require.NoError(t, err)

	var typeID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT id FROM ticket_type WHERE valid_id = 1 ORDER BY id ASC LIMIT 1")).Scan(&typeID))

	tid := createFixtureTicket(t, db, tag+"-orig", tag+"-cust", tag+"-user@test.local", q1, openStateID, 3)

	// 1. Transition to pending WITHOUT explicit NewPendingTime -> must use fixedNow + 24h,
	//    and apply field mutations + internal note atomically.
	job := &models.GenericAgentJob{
		Name: tag,
		Config: map[string]string{
			"CustomerID":           tag + "-cust",
			"NewStateID":           strconv.Itoa(pendingStateID),
			"NewQueueID":           strconv.Itoa(q2),
			"NewPriorityID":        "5",
			"NewOwnerID":           "1",
			"NewResponsibleID":     "1",
			"NewLockID":            "2",
			"NewTypeID":            strconv.Itoa(typeID),
			"NewCustomerID":        tag + "-cust-new",
			"NewCustomerUserLogin": tag + "-new@test.local",
			"NewTitle":             tag + "-updated",
			"NewNoteSubject":       "Escalated by GA",
			"NewNoteBody":          "Automated escalation note",
		},
	}
	require.NoError(t, svc.ExecuteJob(ctx, job, 0)) // userID=0 normalizes to 1

	var (
		gotState, gotQueue, gotPrio, gotLock, gotOwner, gotResp int
		gotType                                                 sql.NullInt64
		gotCust, gotCustUser, gotTitle                          string
		gotUntil                                                int64
	)
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT ticket_state_id, queue_id, ticket_priority_id, ticket_lock_id,
		       user_id, responsible_user_id, type_id, customer_id, customer_user_id,
		       title, until_time
		FROM ticket WHERE id = ?`), tid).Scan(
		&gotState, &gotQueue, &gotPrio, &gotLock,
		&gotOwner, &gotResp, &gotType, &gotCust, &gotCustUser,
		&gotTitle, &gotUntil,
	))
	assert.Equal(t, pendingStateID, gotState)
	assert.Equal(t, q2, gotQueue)
	assert.Equal(t, 5, gotPrio)
	assert.Equal(t, 2, gotLock)
	assert.Equal(t, 1, gotOwner)
	assert.Equal(t, 1, gotResp)
	assert.Equal(t, int64(typeID), gotType.Int64)
	assert.Equal(t, tag+"-cust-new", gotCust)
	assert.Equal(t, tag+"-new@test.local", gotCustUser)
	assert.Equal(t, tag+"-updated", gotTitle)
	// Regression: default pending time must honor injected s.now() (+24h), not wall clock.
	assert.Equal(t, fixedNow.UTC().Add(ticketutil.DefaultPendingDuration).Unix(), gotUntil)

	// Verify internal note was created.
	var noteSubj, noteBody string
	var noteVisible int
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT adm.a_subject, adm.a_body, a.is_visible_for_customer
		FROM article a
		JOIN article_data_mime adm ON adm.article_id = a.id
		WHERE a.ticket_id = ?
		ORDER BY a.id DESC LIMIT 1`), tid).Scan(&noteSubj, &noteBody, &noteVisible))
	assert.Equal(t, "Escalated by GA", noteSubj)
	assert.Equal(t, "Automated escalation note", noteBody)
	assert.Equal(t, 0, noteVisible)

	// 2. Explicit NewPendingTimeDiff sets relative deadline from fixedNow.
	diffJob := &models.GenericAgentJob{
		Name: tag,
		Config: map[string]string{
			"CustomerID":         tag + "-cust-new",
			"NewPendingTimeDiff": "90",
		},
	}
	require.NoError(t, svc.ExecuteJob(ctx, diffJob, 1))
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT until_time FROM ticket WHERE id = ?"), tid).Scan(&gotUntil))
	assert.Equal(t, fixedNow.Add(90*time.Minute).Unix(), gotUntil)

	// 3. Explicit NewPendingTime sets exact deadline.
	exactDeadline := fixedNow.Add(48 * time.Hour)
	exactJob := &models.GenericAgentJob{
		Name: tag,
		Config: map[string]string{
			"CustomerID":     tag + "-cust-new",
			"NewPendingTime": exactDeadline.Format(time.RFC3339),
		},
	}
	require.NoError(t, svc.ExecuteJob(ctx, exactJob, 1))
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT until_time FROM ticket WHERE id = ?"), tid).Scan(&gotUntil))
	assert.Equal(t, exactDeadline.Unix(), gotUntil)

	// 4. Regression: transitioning to a non-pending state clears stale until_time to 0.
	closeJob := &models.GenericAgentJob{
		Name: tag,
		Config: map[string]string{
			"CustomerID":  tag + "-cust-new",
			"NewStateID":  strconv.Itoa(closedStateID),
			"NewNoteBody": "Closed by GA", // omits NewNoteSubject -> defaults to "Generic Agent Note"
		},
	}
	require.NoError(t, svc.ExecuteJob(ctx, closeJob, 1))
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT ticket_state_id, until_time FROM ticket WHERE id = ?"), tid).Scan(&gotState, &gotUntil))
	assert.Equal(t, closedStateID, gotState)
	assert.Equal(t, int64(0), gotUntil, "non-pending state transition must clear until_time")

	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(`
		SELECT adm.a_subject FROM article a
		JOIN article_data_mime adm ON adm.article_id = a.id
		WHERE a.ticket_id = ? ORDER BY a.id DESC LIMIT 1`), tid).Scan(&noteSubj))
	assert.Equal(t, "Generic Agent Note", noteSubj)

	// 5. Invalid state ID returns error and leaves ticket untouched.
	err = svc.applyActions(ctx, tid, (&models.GenericAgentJob{
		Config: map[string]string{"NewStateID": "999999"},
	}).Actions(), 1)
	assert.Error(t, err)

	// 6. Missing ticket ID returns sql.ErrNoRows.
	err = svc.applyActions(ctx, 999999999, (&models.GenericAgentJob{
		Config: map[string]string{"NewTitle": "ghost"},
	}).Actions(), 1)
	assert.ErrorIs(t, err, sql.ErrNoRows)

	// 7. Regression: transactional rollback when action fails (invalid change_by FK rolls back all).
	err = svc.applyActions(ctx, tid, (&models.GenericAgentJob{
		Config: map[string]string{
			"NewTitle":    tag + "-should-not-commit",
			"NewNoteBody": "should rollback",
		},
	}).Actions(), 99999999)
	assert.Error(t, err)
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT title FROM ticket WHERE id = ?"), tid).Scan(&gotTitle))
	assert.Equal(t, tag+"-updated", gotTitle)
}

func TestService_DeleteActionCascadesDependents(t *testing.T) {
	db := genericAgentTestDB(t)
	ctx := context.Background()
	svc := NewService(db, WithLogger(log.New(&bytes.Buffer{}, "", 0)))

	tag := fmt.Sprintf("ga-del-%d", time.Now().UnixNano())
	t.Cleanup(func() { cleanupJobRows(db, tag) })

	var q1 int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT id FROM queue WHERE valid_id = 1 ORDER BY id ASC LIMIT 1")).Scan(&q1))
	openStateID, err := lookups.ID(ctx, db, lookups.StateLookup, "open")
	require.NoError(t, err)

	// Real ticket has ticket_history + initial article + article_data_mime.
	tid := createFixtureTicket(t, db, tag+"-victim", tag+"-delcust", tag+"-del@test.local", q1, openStateID, 3)

	// Also attach a file and a ticket_flag row so FK constraints are thoroughly exercised.
	var articleID int64
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT id FROM article WHERE ticket_id = ? LIMIT 1"), tid).Scan(&articleID))
	_, err = storage.ForDB(db).WriteAttachment(ctx, articleID, storage.NewAttachment{
		Filename:    "proof.txt",
		ContentType: "text/plain",
		Content:     []byte("delete me"),
		CreateBy:    1,
	})
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, database.ConvertPlaceholders(`
		INSERT INTO ticket_flag (ticket_id, ticket_key, ticket_value, create_time, create_by)
		VALUES (?, 'Seen', '1', CURRENT_TIMESTAMP, 1)`), tid)
	require.NoError(t, err)

	// Regression: before the fix, NewDelete=1 failed with an FK violation on article/ticket_history.
	delJob := &models.GenericAgentJob{
		Name: tag,
		Config: map[string]string{
			"CustomerID":  tag + "-delcust",
			"NewTitle":    "ignored because delete wins",
			"NewNoteBody": "ignored because delete wins",
			"NewDelete":   "1",
		},
	}
	require.NoError(t, svc.ExecuteJob(ctx, delJob, 1))

	for _, check := range []struct {
		table string
		query string
	}{
		{"ticket", "SELECT COUNT(*) FROM ticket WHERE id = ?"},
		{"article", "SELECT COUNT(*) FROM article WHERE ticket_id = ?"},
		{"ticket_history", "SELECT COUNT(*) FROM ticket_history WHERE ticket_id = ?"},
		{"ticket_flag", "SELECT COUNT(*) FROM ticket_flag WHERE ticket_id = ?"},
	} {
		var count int
		require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(check.query), tid).Scan(&count))
		assert.Zero(t, count, "expected 0 rows in %s after GA delete", check.table)
	}
}

func TestService_ExecuteAllDueJobsLifecycleAndIdempotency(t *testing.T) {
	db := genericAgentTestDB(t)
	ctx := context.Background()

	// Wednesday, 2026-07-15 14:20 UTC
	fixedNow := time.Date(2026, 7, 15, 14, 20, 0, 0, time.UTC)
	svc := NewService(db, WithLogger(log.New(&bytes.Buffer{}, "", 0)), WithNowFunc(func() time.Time { return fixedNow }))
	jobRepo := repository.NewGenericAgentRepository(db)

	tag := fmt.Sprintf("ga-sched-%d", time.Now().UnixNano())
	dueJob := tag + "-due"
	disabledJob := tag + "-disabled"
	laterJob := tag + "-later"
	noActionJob := tag + "-noaction"
	for _, name := range []string{dueJob, disabledJob, laterJob, noActionJob} {
		n := name
		t.Cleanup(func() { cleanupJobRows(db, n) })
	}

	var q1 int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT id FROM queue WHERE valid_id = 1 ORDER BY id ASC LIMIT 1")).Scan(&q1))
	openStateID, err := lookups.ID(ctx, db, lookups.StateLookup, "open")
	require.NoError(t, err)

	tidDue := createFixtureTicket(t, db, tag+"-due-t", tag+"-due-c", "u@test.local", q1, openStateID, 3)
	tidDisabled := createFixtureTicket(t, db, tag+"-dis-t", tag+"-dis-c", "u@test.local", q1, openStateID, 3)
	tidLater := createFixtureTicket(t, db, tag+"-lat-t", tag+"-lat-c", "u@test.local", q1, openStateID, 3)

	seedJob := func(name string, kv map[string]string) {
		for k, v := range kv {
			require.NoError(t, jobRepo.SetConfigValue(ctx, name, k, v))
		}
	}

	seedJob(dueJob, map[string]string{
		"Valid":              "1",
		"ScheduleDays[0]":    strconv.Itoa(int(fixedNow.Weekday())),
		"ScheduleHours[0]":   strconv.Itoa(fixedNow.Hour()),
		"ScheduleMinutes[0]": strconv.Itoa(fixedNow.Minute()),
		"CustomerID":         tag + "-due-c",
		"NewPriorityID":      "5",
	})
	seedJob(disabledJob, map[string]string{
		"Valid":              "0",
		"ScheduleDays[0]":    strconv.Itoa(int(fixedNow.Weekday())),
		"ScheduleHours[0]":   strconv.Itoa(fixedNow.Hour()),
		"ScheduleMinutes[0]": strconv.Itoa(fixedNow.Minute()),
		"CustomerID":         tag + "-dis-c",
		"NewPriorityID":      "5",
	})
	seedJob(laterJob, map[string]string{
		"Valid":              "1",
		"ScheduleDays[0]":    strconv.Itoa(int(fixedNow.Weekday())),
		"ScheduleHours[0]":   strconv.Itoa(fixedNow.Hour()),
		"ScheduleMinutes[0]": "59", // not due at :20
		"CustomerID":         tag + "-lat-c",
		"NewPriorityID":      "5",
	})
	seedJob(noActionJob, map[string]string{
		"Valid":              "1",
		"ScheduleDays[0]":    strconv.Itoa(int(fixedNow.Weekday())),
		"ScheduleHours[0]":   strconv.Itoa(fixedNow.Hour()),
		"ScheduleMinutes[0]": strconv.Itoa(fixedNow.Minute()),
		"CustomerID":         tag + "-due-c",
	})

	// First tick: executes dueJob + noActionJob; skips disabledJob & laterJob.
	require.NoError(t, svc.ExecuteAllDueJobs(ctx))

	prio := func(id int) int {
		var p int
		require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
			"SELECT ticket_priority_id FROM ticket WHERE id = ?"), id).Scan(&p))
		return p
	}
	assert.Equal(t, 5, prio(tidDue), "due job must mutate matching ticket")
	assert.Equal(t, 3, prio(tidDisabled), "disabled job must not run")
	assert.Equal(t, 3, prio(tidLater), "not-due job must not run")

	savedDue, err := jobRepo.GetJob(ctx, dueJob)
	require.NoError(t, err)
	require.NotNil(t, savedDue.LastRunAt)
	assert.Equal(t, fixedNow.UTC(), savedDue.LastRunAt.UTC())

	// Second tick in the same minute must be idempotent (must NOT re-run dueJob).
	_, err = db.ExecContext(ctx, database.ConvertPlaceholders(
		"UPDATE ticket SET ticket_priority_id = 2 WHERE id = ?"), tidDue)
	require.NoError(t, err)
	require.NoError(t, svc.ExecuteAllDueJobs(ctx))
	assert.Equal(t, 2, prio(tidDue), "job already run this minute must not re-execute")

	// Cancelled context stops cleanly.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	assert.ErrorIs(t, svc.ExecuteAllDueJobs(cancelCtx), context.Canceled)
}

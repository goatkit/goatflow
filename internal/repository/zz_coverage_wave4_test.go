package repository

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
)

func TestWave4MemorySLADeleteAndBusinessCalendar(t *testing.T) {
	ctx := context.Background()
	r := NewMemorySLARepository()
	sla := &models.SLA{Name: "wave4", IsActive: true}
	require.NoError(t, r.CreateSLA(ctx, sla))
	require.NotZero(t, sla.ID)
	require.NoError(t, r.DeleteSLA(ctx, sla.ID))
	_, err := r.GetSLA(ctx, sla.ID)
	require.Error(t, err)
	assert.ErrorContains(t, r.DeleteSLA(ctx, sla.ID), "not found")

	cal := &models.BusinessCalendar{Name: "wave4-cal"}
	require.NoError(t, r.CreateBusinessCalendar(ctx, cal))
	require.NotZero(t, cal.ID)
	got, err := r.GetBusinessCalendar(ctx, cal.ID)
	require.NoError(t, err)
	assert.Equal(t, "wave4-cal", got.Name)
	_, err = r.GetBusinessCalendar(ctx, 99999)
	require.Error(t, err)

	cal.Name = "renamed"
	require.NoError(t, r.UpdateBusinessCalendar(ctx, cal))
	got, err = r.GetBusinessCalendar(ctx, cal.ID)
	require.NoError(t, err)
	assert.Equal(t, "renamed", got.Name)
	assert.Error(t, r.UpdateBusinessCalendar(ctx, &models.BusinessCalendar{ID: 99999}))
}

func TestWave4MemorySLAFindApplicablePicksHighestPriorityMatch(t *testing.T) {
	ctx := context.Background()
	r := NewMemorySLARepository()
	require.NoError(t, r.CreateSLA(ctx, &models.SLA{ID: 1, Name: "low", IsActive: true, Priority: 1, Conditions: models.SLAConditions{Queues: []uint{2}}}))
	require.NoError(t, r.CreateSLA(ctx, &models.SLA{ID: 2, Name: "high", IsActive: true, Priority: 9, Conditions: models.SLAConditions{Queues: []uint{2}, Priorities: []int{3}}}))
	require.NoError(t, r.CreateSLA(ctx, &models.SLA{ID: 3, Name: "inactive", IsActive: false, Priority: 99, Conditions: models.SLAConditions{Queues: []uint{2}}}))
	best, err := r.FindApplicableSLA(ctx, 2, 3, "", nil)
	require.NoError(t, err)
	assert.Equal(t, uint(2), best.ID)
	_, err = r.FindApplicableSLA(ctx, 77, 3, "", nil)
	require.Error(t, err)
}

func TestWave4MemorySessionDeleteByMaxAge(t *testing.T) {
	r := NewMemorySessionRepository()
	require.NoError(t, r.Create(&models.Session{SessionID: "old", CreateTime: time.Now().Add(-48 * time.Hour)}))
	require.NoError(t, r.Create(&models.Session{SessionID: "fresh", CreateTime: time.Now()}))
	n, err := r.DeleteByMaxAge(24 * time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	_, err = r.GetByID("old")
	require.Error(t, err)
	_, err = r.GetByID("fresh")
	require.NoError(t, err)
}

func TestWave4StringPtrEmptyVsValue(t *testing.T) {
	assert.Nil(t, stringPtr(""))
	p := stringPtr("x")
	require.NotNil(t, p)
	assert.Equal(t, "x", *p)
}

func TestWave4ArticleCreateAndCreateTx(t *testing.T) {
	require.NoError(t, database.InitTestDB())
	db, err := database.GetDB()
	require.NoError(t, err)
	tn := "WAVE4-ART-" + time.Now().Format("150405.000000")
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO ticket (tn, title, queue_id, ticket_lock_id, type_id, ticket_state_id, ticket_priority_id, user_id, responsible_user_id, timeout, until_time, escalation_time, escalation_update_time, escalation_response_time, escalation_solution_time, create_time, create_by, change_time, change_by) VALUES (?, 'wave4', 1, 1, 1, 1, 1, 1, 1, 0, 0, 0, 0, 0, 0, NOW(), 1, NOW(), 1)`), tn)
	require.NoError(t, err)
	var ticketID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT id FROM ticket WHERE tn = ?"), tn).Scan(&ticketID))
	defer func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)"), ticketID)
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM article WHERE ticket_id = ?"), ticketID)
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM ticket WHERE id = ?"), ticketID)
	}()

	repo := NewArticleRepository(db)
	art := &models.Article{TicketID: ticketID, Subject: "wave4-subject", Body: "hello body"}
	require.NoError(t, repo.Create(art))
	assert.NotZero(t, art.ID)
	assert.NotZero(t, art.ArticleTypeID)
	assert.NotZero(t, art.SenderTypeID)
	assert.NotZero(t, art.CommunicationChannelID)
	assert.NotZero(t, art.CreateBy)

	tx, err := db.Begin()
	require.NoError(t, err)
	art2 := &models.Article{TicketID: ticketID, Subject: "wave4-tx", Body: "tx body"}
	require.NoError(t, repo.CreateTx(tx, art2))
	assert.NotZero(t, art2.ID)
	require.NoError(t, tx.Commit())
}

func TestWave4GetHTMLBodyContentOutOfRangeAndEmpty(t *testing.T) {
	require.NoError(t, database.InitTestDB())
	db, err := database.GetDB()
	require.NoError(t, err)
	repo := NewArticleRepository(db)
	_, err = repo.GetHTMLBodyContent(uint(math.MaxInt64) + 1)
	require.Error(t, err)
	content, err := repo.GetHTMLBodyContent(987654321)
	require.NoError(t, err)
	assert.Equal(t, "", content)
}

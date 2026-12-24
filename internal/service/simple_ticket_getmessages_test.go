package service

import (
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/repository"
)

type stubTicketRepo struct {
	repository.ITicketRepository
}

func (stubTicketRepo) GetByID(id uint) (*models.Ticket, error) {
	return &models.Ticket{ID: int(id)}, nil
}

// GetMessages must fetch all attachments for the ticket's articles with
// one query, not one per message.
func TestGetMessagesBatchesAttachmentQuery(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	now := time.Now()
	mock.ExpectQuery("SELECT a.id").
		WithArgs(uint(5)).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "a_subject", "a_body", "a_content_type", "create_time", "create_by", "a_from", "a_to", "article_sender_type_id", "is_visible_for_customer",
		}).
			AddRow(11, "First", "one", "text/plain", now, 7, "ada@example.com", "", 2, 1).
			AddRow(12, "Second", "two", "text/plain", now, 7, "ada@example.com", "", 2, 1))
	mock.ExpectQuery("FROM article_data_mime_attachment").
		WithArgs(int64(11), int64(12)).
		WillReturnRows(sqlmock.NewRows([]string{
			"article_id", "id", "filename", "content_type", "content_id", "content_alternative", "disposition", "size", "create_time", "create_by",
		}).
			AddRow(int64(11), int64(3), "report.pdf", "application/pdf", nil, nil, "attachment", int64(42), now, 7))

	svc := NewSimpleTicketService(stubTicketRepo{}, db)
	messages, err := svc.GetMessages(5)
	require.NoError(t, err)
	require.Len(t, messages, 2)
	assert.Equal(t, uint(11), messages[0].ID)
	require.Len(t, messages[0].Attachments, 1)
	assert.Equal(t, "report.pdf", messages[0].Attachments[0].Filename)
	assert.Equal(t, uint(3), messages[0].Attachments[0].ID)
	assert.Empty(t, messages[1].Attachments)
	require.NoError(t, mock.ExpectationsWereMet())
}

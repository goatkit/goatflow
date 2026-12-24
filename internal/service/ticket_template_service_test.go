package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/repository"
)

type recordingCreator struct {
	last   CreateTicketInput
	ticket *models.Ticket
	called bool
}

func (r *recordingCreator) Create(_ context.Context, in CreateTicketInput) (*models.Ticket, error) {
	r.called = true
	r.last = in
	if r.ticket == nil {
		r.ticket = &models.Ticket{ID: 77, Title: in.Title, QueueID: in.QueueID}
	}
	return r.ticket, nil
}

// ApplyTemplate must persist a ticket through the creator with the
// template's variables substituted, instead of returning an unsaved struct.
func TestApplyTemplatePersistsSubstitutedTicket(t *testing.T) {
	repo := repository.NewMemoryTicketTemplateRepository()
	tmpl := &models.TicketTemplate{
		Name: "Onboarding", Subject: "Welcome {{name}}", Body: "Hello {{name}}, ref {{ref}}.",
		QueueID: 4, TypeID: 2, Active: true, CreatedBy: 9,
	}
	require.NoError(t, repo.CreateTemplate(context.Background(), tmpl))

	creator := &recordingCreator{}
	svc := NewTicketTemplateServiceWithCreator(repo, creator)

	ticket, err := svc.ApplyTemplate(context.Background(), &models.TemplateApplication{
		TemplateID:      tmpl.ID,
		Variables:       map[string]string{"{{name}}": "Ada", "{{ref}}": "ACME-1"},
		AdditionalNotes: "please rush",
		CustomerEmail:   "ada@example.com",
	})
	require.NoError(t, err)
	require.True(t, creator.called)
	assert.Equal(t, "Welcome Ada", creator.last.Title)
	assert.Contains(t, creator.last.Body, "Hello Ada, ref ACME-1.")
	assert.Contains(t, creator.last.Body, "Additional Notes:\nplease rush")
	assert.Equal(t, 4, creator.last.QueueID)
	assert.Equal(t, 2, creator.last.TypeID)
	assert.Equal(t, 9, creator.last.UserID)
	assert.Equal(t, 77, ticket.ID)

	got, err := repo.GetTemplateByID(context.Background(), tmpl.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, got.UsageCount)
}

func TestApplyTemplateRejectsInactiveTemplate(t *testing.T) {
	repo := repository.NewMemoryTicketTemplateRepository()
	tmpl := &models.TicketTemplate{Name: "x", Subject: "s", Body: "b", Active: false}
	require.NoError(t, repo.CreateTemplate(context.Background(), tmpl))
	svc := NewTicketTemplateServiceWithCreator(repo, &recordingCreator{})
	_, err := svc.ApplyTemplate(context.Background(), &models.TemplateApplication{TemplateID: tmpl.ID})
	require.ErrorContains(t, err, "not active")
}

package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/goatkit/goatflow/internal/history"
	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/constants"
	"github.com/goatkit/goatflow/internal/platform/lookups"
	"github.com/goatkit/goatflow/internal/repository"
)

type TicketService interface {
	Create(ctx context.Context, req CreateTicketInput) (*models.Ticket, error)
}

type ticketService struct {
	repo     *repository.TicketRepository
	articles *repository.ArticleRepository
}

type TicketServiceOption func(*ticketService)

// WithArticleRepository wires the optional article repository used for the initial article.
func WithArticleRepository(repo *repository.ArticleRepository) TicketServiceOption {
	return func(ts *ticketService) {
		if ts != nil && repo != nil {
			ts.articles = repo
		}
	}
}

func NewTicketService(repo *repository.TicketRepository, opts ...TicketServiceOption) TicketService {
	ts := &ticketService{repo: repo}
	for _, opt := range opts {
		if opt != nil {
			opt(ts)
		}
	}
	return ts
}

type CreateTicketInput struct {
	Title                         string
	QueueID                       int
	PriorityID                    int
	StateID                       int
	UserID                        int
	Body                          string // optional initial article body
	ArticleSubject                string
	ArticleSenderTypeID           int
	ArticleTypeID                 int
	ArticleIsVisibleForCustomer   *bool
	ArticleMimeType               string
	ArticleCharset                string
	ArticleCommunicationChannelID int
	PendingUntil                  int // unix seconds when pending should elapse; 0 = none
	TypeID                        int // optional ticket type to set on create (0 = none)
	CustomerID                    string
	CustomerUserID                string
}

func (s *ticketService) Create(ctx context.Context, in CreateTicketInput) (*models.Ticket, error) {
	if in.Title == "" {
		return nil, errors.New("title required")
	}
	if len(in.Title) > 255 {
		return nil, errors.New("title too long")
	}
	if in.QueueID <= 0 {
		return nil, errors.New("invalid queue")
	}
	if in.PriorityID == 0 {
		in.PriorityID = 3
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if in.StateID == 0 {
		newStateID, err := lookups.ID(ctx, s.repo.GetDB(), lookups.StateLookup, lookups.StateNew)
		if err != nil {
			return nil, fmt.Errorf("resolve default ticket state: %w", err)
		}
		in.StateID = newStateID
	}

	// Ensure queue exists before attempting insert
	if ok, err := s.repo.QueueExists(in.QueueID); err != nil {
		return nil, err
	} else if !ok {
		return nil, errors.New("invalid queue")
	}

	stateTypeName := ""
	if in.StateID > 0 {
		state, err := s.repo.GetTicketStateByID(in.StateID)
		if err != nil {
			return nil, err
		}
		if state == nil || state.ValidID != 1 {
			return nil, errors.New("invalid ticket state")
		}
		stateTypeName, err = lookups.Name(ctx, s.repo.GetDB(), lookups.StateType, state.TypeID)
		if err != nil {
			return nil, fmt.Errorf("resolve ticket state type: %w", err)
		}
	}

	ticket := &models.Ticket{
		Title:             in.Title,
		QueueID:           in.QueueID,
		TicketLockID:      models.TicketUnlocked,
		TicketStateID:     in.StateID,
		TicketPriorityID:  in.PriorityID,
		CreateBy:          in.UserID,
		ChangeBy:          in.UserID,
		UserID:            &in.UserID,
		ResponsibleUserID: &in.UserID,
		CreateTime:        time.Now(),
		ChangeTime:        time.Now(),
	}
	if trimmed := strings.TrimSpace(in.CustomerID); trimmed != "" {
		cid := trimmed
		ticket.CustomerID = &cid
	}
	if trimmed := strings.TrimSpace(in.CustomerUserID); trimmed != "" {
		cuid := trimmed
		ticket.CustomerUserID = &cuid
	}
	if in.TypeID > 0 {
		tid := in.TypeID
		ticket.TypeID = &tid
	}
	isPending := lookups.IsPendingStateType(stateTypeName)
	if isPending && in.PendingUntil > 0 {
		ticket.UntilTime = in.PendingUntil
	} else if isPending && in.PendingUntil <= 0 {
		return nil, errors.New("pending state requires pending until")
	}
	// Ticket, history and initial article commit together or not at all.
	db := s.repo.GetDB()
	if db == nil {
		return nil, errors.New("ticket repository has no database")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin ticket transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := s.repo.CreateTx(ctx, tx, ticket); err != nil {
		return nil, err
	}

	if ticket.ChangeTime.IsZero() {
		ticket.ChangeTime = time.Now()
	}

	message := fmt.Sprintf("Ticket created (%s)", ticket.TicketNumber)
	recorder := history.NewRecorder(s.repo)
	if recorder != nil {
		if err := recorder.Record(ctx, tx, ticket, nil, history.TypeNewTicket, message, in.UserID); err != nil {
			return nil, fmt.Errorf("record ticket history: %w", err)
		}
	}
	if err := s.createInitialArticleTx(tx, ticket, in); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit ticket transaction: %w", err)
	}
	return ticket, nil
}

func (s *ticketService) createInitialArticleTx(tx *sql.Tx, ticket *models.Ticket, in CreateTicketInput) error {
	if s == nil || s.articles == nil {
		return nil
	}
	body := strings.TrimSpace(in.Body)
	if body == "" || ticket == nil {
		return nil
	}
	subject := strings.TrimSpace(in.ArticleSubject)
	if subject == "" {
		subject = ticket.Title
	}
	senderType := in.ArticleSenderTypeID
	if senderType == 0 {
		senderType = constants.ArticleSenderAgent
	}
	articleType := in.ArticleTypeID
	if articleType == 0 {
		articleType = constants.ArticleTypeEmailExternal
	}
	visible := 1
	if in.ArticleIsVisibleForCustomer != nil {
		if !*in.ArticleIsVisibleForCustomer {
			visible = 0
		}
	}
	channelID := in.ArticleCommunicationChannelID
	if channelID <= 0 {
		channelID = constants.CommunicationChannelEmail
	}
	charset := strings.TrimSpace(in.ArticleCharset)
	if charset == "" {
		charset = "utf-8"
	}
	mimeType := strings.TrimSpace(in.ArticleMimeType)
	if mimeType == "" {
		mimeType = "text/plain"
	}
	if !strings.Contains(strings.ToLower(mimeType), "charset=") {
		mimeType = fmt.Sprintf("%s; charset=%s", mimeType, charset)
	}
	article := &models.Article{
		TicketID:               ticket.ID,
		Subject:                subject,
		Body:                   body,
		SenderTypeID:           senderType,
		ArticleTypeID:          articleType,
		CommunicationChannelID: channelID,
		IsVisibleForCustomer:   visible,
		Charset:                charset,
		MimeType:               mimeType,
		CreateBy:               in.UserID,
		ChangeBy:               in.UserID,
	}
	if err := s.articles.CreateTx(tx, article); err != nil {
		return fmt.Errorf("create initial article for ticket %d: %w", ticket.ID, err)
	}
	return nil
}

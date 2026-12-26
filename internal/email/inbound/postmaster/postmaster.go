// Package postmaster provides email parsing, filtering, and dispatch orchestration.
package postmaster

import (
	"context"
	"errors"

	"github.com/goatkit/goatflow/internal/email/inbound/filters"
	"github.com/goatkit/goatflow/internal/platform/email/inbound/connector"
)

// Processor orchestrates PostMaster-style parsing, filtering, and dispatching.
type Processor interface {
	Process(ctx context.Context, msg *connector.FetchedMessage, meta *filters.MessageContext) (Result, error)
}

// Result tracks what happened to a message.
type Result struct {
	TicketID  int
	ArticleID int
	Action    string // new_ticket, follow_up, ignored, bounced, etc.
	Err       error
}

// Service wires connectors, filters, and ticket services together.
type Service struct {
	FilterChain filters.Chain
	Handler     Processor
}

// Handle implements connector.Handler by running the filter chain then processor.
func (s Service) Handle(ctx context.Context, msg *connector.FetchedMessage) error {
	if msg == nil {
		return errors.New("postmaster: message required")
	}
	if s.Handler == nil {
		return errors.New("postmaster: processor unavailable")
	}
	ctxMsg := &filters.MessageContext{
		Account:     msg.AccountSnapshot(),
		Message:     msg,
		Annotations: map[string]any{},
	}
	if err := s.FilterChain.Run(ctx, ctxMsg); err != nil {
		return err
	}
	_, err := s.Handler.Process(ctx, msg, ctxMsg)
	return err
}

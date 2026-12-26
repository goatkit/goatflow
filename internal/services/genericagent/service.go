// Package genericagent provides the Generic Agent execution engine.
// Generic Agent jobs find tickets matching specified criteria and apply actions to them.
package genericagent

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/constants"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/lookups"
	"github.com/goatkit/goatflow/internal/repository"
	"github.com/goatkit/goatflow/internal/storage"
	"github.com/goatkit/goatflow/internal/ticketutil"
)

// Service coordinates Generic Agent job execution.
type Service struct {
	db          *sql.DB
	jobRepo     *repository.GenericAgentRepository
	articleRepo *repository.ArticleRepository
	logger      *log.Logger
	now         func() time.Time
}

// Option configures the service.
type Option func(*Service)

// WithLogger sets a custom logger.
func WithLogger(l *log.Logger) Option {
	return func(s *Service) {
		if l != nil {
			s.logger = l
		}
	}
}

// WithNowFunc sets a custom time function (for testing).
func WithNowFunc(fn func() time.Time) Option {
	return func(s *Service) {
		if fn != nil {
			s.now = fn
		}
	}
}

// NewService creates a new Generic Agent service.
func NewService(db *sql.DB, opts ...Option) *Service {
	s := &Service{
		db:          db,
		jobRepo:     repository.NewGenericAgentRepository(db),
		articleRepo: repository.NewArticleRepository(db),
		logger:      log.Default(),
		now:         time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// ExecuteAllDueJobs finds and executes all jobs that are due to run.
// This is called by the scheduler every minute.
func (s *Service) ExecuteAllDueJobs(ctx context.Context) error {
	if s == nil || s.db == nil || s.jobRepo == nil {
		return fmt.Errorf("genericagent service not initialized")
	}
	jobs, err := s.jobRepo.GetValidJobs(ctx)
	if err != nil {
		return fmt.Errorf("failed to get valid jobs: %w", err)
	}

	if len(jobs) == 0 {
		return nil
	}

	now := s.now()
	var executed int

	for _, job := range jobs {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		if !s.shouldRun(job, now) {
			continue
		}

		if err := s.ExecuteJob(ctx, job, 1); err != nil {
			s.logger.Printf("genericagent: job %q failed: %v", job.Name, err)
			continue
		}
		executed++
	}

	if executed > 0 {
		s.logger.Printf("genericagent: executed %d job(s)", executed)
	}

	return nil
}

// shouldRun checks if a job should run based on its schedule and last run time.
func (s *Service) shouldRun(job *models.GenericAgentJob, now time.Time) bool {
	if job == nil {
		return false
	}
	days := job.ScheduleDays()
	hours := job.ScheduleHours()
	minutes := job.ScheduleMinutes()

	// If no schedule defined, don't run automatically
	if len(days) == 0 && len(hours) == 0 && len(minutes) == 0 {
		return false
	}

	// Check day of week (0 = Sunday)
	if len(days) > 0 && !containsInt(days, int(now.Weekday())) {
		return false
	}

	// Check hour
	if len(hours) > 0 && !containsInt(hours, now.Hour()) {
		return false
	}

	// Check minute
	if len(minutes) > 0 && !containsInt(minutes, now.Minute()) {
		return false
	}

	// Check if already run this minute
	lastRun := job.ScheduleLastRun()
	if lastRun != nil {
		// Truncate both times to minute precision for comparison
		lastRunMinute := lastRun.Truncate(time.Minute)
		nowMinute := now.Truncate(time.Minute)
		if !nowMinute.After(lastRunMinute) {
			return false
		}
	}

	return true
}

// ExecuteJob runs a specific job immediately.
func (s *Service) ExecuteJob(ctx context.Context, job *models.GenericAgentJob, userID int) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("genericagent service not initialized")
	}
	if job == nil {
		return fmt.Errorf("job is nil")
	}
	if userID <= 0 {
		userID = 1
	}

	s.logger.Printf("genericagent: executing job %q", job.Name)

	// Find matching tickets
	ticketIDs, err := s.matchTickets(ctx, job)
	if err != nil {
		return fmt.Errorf("failed to match tickets: %w", err)
	}

	if len(ticketIDs) == 0 {
		s.logger.Printf("genericagent: job %q matched 0 tickets", job.Name)
		// Still update last run time
		_ = s.jobRepo.UpdateLastRun(ctx, job.Name, s.now())
		return nil
	}

	s.logger.Printf("genericagent: job %q matched %d ticket(s)", job.Name, len(ticketIDs))

	// Apply actions to each ticket
	actions := job.Actions()
	if !actions.HasActions() {
		s.logger.Printf("genericagent: job %q has no actions defined", job.Name)
		_ = s.jobRepo.UpdateLastRun(ctx, job.Name, s.now())
		return nil
	}

	var processed int
	for _, ticketID := range ticketIDs {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		if err := s.applyActions(ctx, ticketID, actions, userID); err != nil {
			s.logger.Printf("genericagent: failed to apply actions to ticket %d: %v", ticketID, err)
			continue
		}
		processed++
	}

	s.logger.Printf("genericagent: job %q processed %d/%d ticket(s)", job.Name, processed, len(ticketIDs))

	// Update last run time
	if err := s.jobRepo.UpdateLastRun(ctx, job.Name, s.now()); err != nil {
		s.logger.Printf("genericagent: failed to update last run time for job %q: %v", job.Name, err)
	}

	return nil
}

// matchTickets finds tickets matching the job's criteria.
func (s *Service) matchTickets(ctx context.Context, job *models.GenericAgentJob) ([]int, error) {
	criteria := job.MatchCriteria()
	if !criteria.HasCriteria() {
		return nil, nil
	}

	// Build dynamic query based on criteria
	query := `SELECT t.id FROM ticket t WHERE 1=1`
	var args []interface{}
	argIdx := 0

	// State filter
	if ids := criteria.StateIDs(); len(ids) > 0 {
		placeholders := makePlaceholders(len(ids), &argIdx)
		query += fmt.Sprintf(" AND t.ticket_state_id IN (%s)", placeholders)
		for _, id := range ids {
			args = append(args, id)
		}
	}

	// Queue filter
	if ids := criteria.QueueIDs(); len(ids) > 0 {
		placeholders := makePlaceholders(len(ids), &argIdx)
		query += fmt.Sprintf(" AND t.queue_id IN (%s)", placeholders)
		for _, id := range ids {
			args = append(args, id)
		}
	}

	// Priority filter
	if ids := criteria.PriorityIDs(); len(ids) > 0 {
		placeholders := makePlaceholders(len(ids), &argIdx)
		query += fmt.Sprintf(" AND t.ticket_priority_id IN (%s)", placeholders)
		for _, id := range ids {
			args = append(args, id)
		}
	}

	// Type filter
	if ids := criteria.TypeIDs(); len(ids) > 0 {
		placeholders := makePlaceholders(len(ids), &argIdx)
		query += fmt.Sprintf(" AND t.type_id IN (%s)", placeholders)
		for _, id := range ids {
			args = append(args, id)
		}
	}

	// Lock filter
	if ids := criteria.LockIDs(); len(ids) > 0 {
		placeholders := makePlaceholders(len(ids), &argIdx)
		query += fmt.Sprintf(" AND t.ticket_lock_id IN (%s)", placeholders)
		for _, id := range ids {
			args = append(args, id)
		}
	}

	// Owner filter
	if ids := criteria.OwnerIDs(); len(ids) > 0 {
		placeholders := makePlaceholders(len(ids), &argIdx)
		query += fmt.Sprintf(" AND t.user_id IN (%s)", placeholders)
		for _, id := range ids {
			args = append(args, id)
		}
	}

	// Service filter
	if ids := criteria.ServiceIDs(); len(ids) > 0 {
		placeholders := makePlaceholders(len(ids), &argIdx)
		query += fmt.Sprintf(" AND t.service_id IN (%s)", placeholders)
		for _, id := range ids {
			args = append(args, id)
		}
	}

	// SLA filter
	if ids := criteria.SLAIDs(); len(ids) > 0 {
		placeholders := makePlaceholders(len(ids), &argIdx)
		query += fmt.Sprintf(" AND t.sla_id IN (%s)", placeholders)
		for _, id := range ids {
			args = append(args, id)
		}
	}

	// Customer ID filter (supports wildcards)
	if customer := criteria.CustomerID(); customer != "" {
		argIdx++
		if strings.Contains(customer, "*") {
			customer = strings.ReplaceAll(customer, "*", "%")
			query += " AND t.customer_id LIKE ?"
		} else {
			query += " AND t.customer_id = ?"
		}
		args = append(args, customer)
	}

	// Customer user login filter
	if login := criteria.CustomerUserLogin(); login != "" {
		argIdx++
		if strings.Contains(login, "*") {
			login = strings.ReplaceAll(login, "*", "%")
			query += " AND t.customer_user_id LIKE ?"
		} else {
			query += " AND t.customer_user_id = ?"
		}
		args = append(args, login)
	}

	// Title filter (supports wildcards)
	if title := criteria.Title(); title != "" {
		argIdx++
		if strings.Contains(title, "*") {
			title = strings.ReplaceAll(title, "*", "%")
			query += " AND t.title LIKE ?"
		} else {
			query += " AND t.title = ?"
		}
		args = append(args, title)
	}

	now := s.now()

	// Time-based filters
	if mins := criteria.TicketCreateTimeOlderMinutes(); mins > 0 {
		argIdx++
		cutoff := now.Add(-time.Duration(mins) * time.Minute)
		query += " AND t.create_time < ?"
		args = append(args, cutoff)
	}

	if mins := criteria.TicketCreateTimeNewerMinutes(); mins > 0 {
		argIdx++
		cutoff := now.Add(-time.Duration(mins) * time.Minute)
		query += " AND t.create_time > ?"
		args = append(args, cutoff)
	}

	if mins := criteria.TicketChangeTimeOlderMinutes(); mins > 0 {
		argIdx++
		cutoff := now.Add(-time.Duration(mins) * time.Minute)
		query += " AND t.change_time < ?"
		args = append(args, cutoff)
	}

	if mins := criteria.TicketChangeTimeNewerMinutes(); mins > 0 {
		argIdx++
		cutoff := now.Add(-time.Duration(mins) * time.Minute)
		query += " AND t.change_time > ?"
		args = append(args, cutoff)
	}

	if mins := criteria.TicketPendingTimeOlderMinutes(); mins > 0 {
		argIdx++
		cutoff := now.Add(-time.Duration(mins) * time.Minute)
		query += " AND t.until_time > 0 AND t.until_time < ?"
		args = append(args, cutoff.Unix())
	}

	if mins := criteria.TicketPendingTimeNewerMinutes(); mins > 0 {
		argIdx++
		cutoff := now.Add(-time.Duration(mins) * time.Minute)
		query += " AND t.until_time > 0 AND t.until_time > ?"
		args = append(args, cutoff.Unix())
	}

	if mins := criteria.TicketEscalationTimeOlderMinutes(); mins > 0 {
		argIdx++
		cutoff := now.Add(-time.Duration(mins) * time.Minute)
		query += " AND t.escalation_time > 0 AND t.escalation_time < ?"
		args = append(args, cutoff.Unix())
	}

	if mins := criteria.TicketEscalationTimeNewerMinutes(); mins > 0 {
		argIdx++
		cutoff := now.Add(-time.Duration(mins) * time.Minute)
		query += " AND t.escalation_time > 0 AND t.escalation_time > ?"
		args = append(args, cutoff.Unix())
	}

	// Add reasonable limit
	query += " ORDER BY t.id LIMIT 1000"

	rows, err := s.db.QueryContext(ctx, database.ConvertPlaceholders(query), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ticketIDs []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ticketIDs = append(ticketIDs, id)
	}

	return ticketIDs, rows.Err()
}

// applyActions applies the configured actions to a ticket.
func (s *Service) applyActions(ctx context.Context, ticketID int, actions *models.GenericAgentActions, userID int) error {
	if actions.Delete() {
		return s.deleteTicketCascade(ctx, ticketID)
	}

	now := s.now()

	// Build update query dynamically
	var setClauses []string
	var args []interface{}

	// Track if we're setting a pending state so we can ensure pending_until is set
	// or cleared when transitioning away from pending.
	var (
		stateChanging     bool
		newStateIsPending bool
	)
	if id := actions.NewStateID(); id != nil {
		stateChanging = true
		setClauses = append(setClauses, "ticket_state_id = ?")
		args = append(args, *id)
		// Check if new state is a pending state
		typeName, err := lookups.StateTypeNameOfState(ctx, s.db, *id)
		if err != nil {
			return fmt.Errorf("failed to resolve state type of state %d: %w", *id, err)
		}
		newStateIsPending = lookups.IsPendingStateType(typeName)
	}

	if id := actions.NewQueueID(); id != nil {
		setClauses = append(setClauses, "queue_id = ?")
		args = append(args, *id)
	}

	if id := actions.NewPriorityID(); id != nil {
		setClauses = append(setClauses, "ticket_priority_id = ?")
		args = append(args, *id)
	}

	if id := actions.NewOwnerID(); id != nil {
		setClauses = append(setClauses, "user_id = ?")
		args = append(args, *id)
	}

	if id := actions.NewResponsibleID(); id != nil {
		setClauses = append(setClauses, "responsible_user_id = ?")
		args = append(args, *id)
	}

	if id := actions.NewLockID(); id != nil {
		setClauses = append(setClauses, "ticket_lock_id = ?")
		args = append(args, *id)
	}

	if id := actions.NewTypeID(); id != nil {
		setClauses = append(setClauses, "type_id = ?")
		args = append(args, *id)
	}

	if id := actions.NewServiceID(); id != nil {
		setClauses = append(setClauses, "service_id = ?")
		args = append(args, *id)
	}

	if id := actions.NewSLAID(); id != nil {
		setClauses = append(setClauses, "sla_id = ?")
		args = append(args, *id)
	}

	if customer := actions.NewCustomerID(); customer != "" {
		setClauses = append(setClauses, "customer_id = ?")
		args = append(args, customer)
	}

	if login := actions.NewCustomerUserLogin(); login != "" {
		setClauses = append(setClauses, "customer_user_id = ?")
		args = append(args, login)
	}

	if title := actions.NewTitle(); title != "" {
		setClauses = append(setClauses, "title = ?")
		args = append(args, title)
	}

	// Handle pending time
	// If we're setting a pending state, ensure until_time is set (either from config or default)
	pendingTimeSet := false
	if t := actions.NewPendingTime(); t != nil {
		setClauses = append(setClauses, "until_time = ?")
		args = append(args, t.Unix())
		pendingTimeSet = true
	} else if diff := actions.NewPendingTimeDiff(); diff != 0 {
		pendingTime := now.Add(time.Duration(diff) * time.Minute)
		setClauses = append(setClauses, "until_time = ?")
		args = append(args, pendingTime.Unix())
		pendingTimeSet = true
	}

	// If we're transitioning to a pending state but no explicit pending time was set,
	// use the default (now + 24h) from the service clock so pending tickets always have a deadline.
	// If transitioning to a non-pending state without an explicit pending time, clear until_time.
	if newStateIsPending && !pendingTimeSet {
		defaultPendingTime := now.UTC().Add(ticketutil.DefaultPendingDuration).Unix()
		setClauses = append(setClauses, "until_time = ?")
		args = append(args, defaultPendingTime)
		s.logger.Printf("genericagent: setting default pending time for ticket %d (now + 24h)", ticketID)
	} else if stateChanging && !newStateIsPending && !pendingTimeSet {
		setClauses = append(setClauses, "until_time = ?")
		args = append(args, 0)
	}

	noteBody := actions.NoteBody()
	if len(setClauses) == 0 && noteBody == "" {
		return nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin ticket action transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Always update change_time and change_by
	if len(setClauses) > 0 {
		setClauses = append(setClauses, "change_time = ?", "change_by = ?")
		args = append(args, now, userID, ticketID)

		query := fmt.Sprintf("UPDATE ticket SET %s WHERE id = ?", strings.Join(setClauses, ", ")) //nolint:gk-sql-sprintf // internal schema identifier; values bound via ?

		res, err := tx.ExecContext(ctx, database.ConvertPlaceholders(query), args...)
		if err != nil {
			return fmt.Errorf("failed to update ticket: %w", err)
		}
		if rows, err := res.RowsAffected(); err == nil && rows == 0 {
			return fmt.Errorf("failed to update ticket %d: %w", ticketID, sql.ErrNoRows)
		}
	}

	// Add note if configured
	if noteBody != "" {
		subject := actions.NoteSubject()
		if subject == "" {
			subject = "Generic Agent Note"
		}

		article := &models.Article{
			TicketID:               ticketID,
			ArticleTypeID:          constants.ArticleTypeNoteInternal,
			SenderTypeID:           constants.ArticleSenderAgent,
			CommunicationChannelID: constants.CommunicationChannelInternal,
			IsVisibleForCustomer:   0, // Internal note
			Subject:                subject,
			Body:                   noteBody,
			MimeType:               "text/plain",
			CreateBy:               userID,
			ChangeBy:               userID,
		}

		if err := s.articleRepo.CreateTx(tx, article); err != nil {
			return fmt.Errorf("failed to create note: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit ticket actions: %w", err)
	}

	return nil
}

// deleteTicketCascade removes a ticket and all its dependent rows and article
// storage content in a single transaction so foreign-key constraints do not
// block Generic Agent delete jobs.
func (s *Service) deleteTicketCascade(ctx context.Context, ticketID int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin ticket delete transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	const ticketArticles = "SELECT id FROM article WHERE ticket_id = ?"
	rows, err := tx.QueryContext(ctx, database.ConvertPlaceholders(ticketArticles), ticketID)
	if err != nil {
		return fmt.Errorf("failed to list articles for ticket %d: %w", ticketID, err)
	}
	var articleIDs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return fmt.Errorf("failed to scan article id for ticket %d: %w", ticketID, err)
		}
		articleIDs = append(articleIDs, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}

	store := storage.ForDB(s.db).WithTx(tx)
	for _, aid := range articleIDs {
		if err := store.DeleteArticle(ctx, aid); err != nil {
			return fmt.Errorf("failed to delete storage for article %d: %w", aid, err)
		}
	}

	stmts := []string{
		"DELETE FROM article_data_mime_send_error WHERE article_id IN (" + ticketArticles + ")",
		"DELETE FROM article_data_mime WHERE article_id IN (" + ticketArticles + ")",
		"DELETE FROM article_data_otrs_chat WHERE article_id IN (" + ticketArticles + ")",
		"DELETE FROM article_flag WHERE article_id IN (" + ticketArticles + ")",
		"DELETE FROM mail_queue WHERE article_id IN (" + ticketArticles + ")",
		"DELETE FROM dynamic_field_value WHERE object_id IN (" + ticketArticles + ")" +
			" AND field_id IN (SELECT id FROM dynamic_field WHERE object_type = 'Article')",
		"DELETE FROM article_search_index WHERE ticket_id = ?",
		"DELETE FROM ticket_history WHERE ticket_id = ?",
		"DELETE FROM time_accounting WHERE ticket_id = ?",
		"DELETE FROM mention WHERE ticket_id = ?",
		"DELETE FROM article WHERE ticket_id = ?",
		"DELETE FROM ticket_flag WHERE ticket_id = ?",
		"DELETE FROM ticket_watcher WHERE ticket_id = ?",
		"DELETE FROM ticket_index WHERE ticket_id = ?",
		"DELETE FROM ticket_lock_index WHERE ticket_id = ?",
		"DELETE FROM calendar_appointment_ticket WHERE ticket_id = ?",
		"DELETE FROM dynamic_field_value WHERE object_id = ?" +
			" AND field_id IN (SELECT id FROM dynamic_field WHERE object_type = 'Ticket')",
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(stmt), ticketID); err != nil {
			return fmt.Errorf("failed to delete ticket %d dependencies: %w", ticketID, err)
		}
	}

	key := strconv.Itoa(ticketID)
	if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM link_relation
		WHERE (source_key = ? AND source_object_id IN (SELECT id FROM link_object WHERE name = 'Ticket'))
		   OR (target_key = ? AND target_object_id IN (SELECT id FROM link_object WHERE name = 'Ticket'))`),
		key, key); err != nil {
		return fmt.Errorf("failed to delete links for ticket %d: %w", ticketID, err)
	}

	res, err := tx.ExecContext(ctx, database.ConvertPlaceholders("DELETE FROM ticket WHERE id = ?"), ticketID)
	if err != nil {
		return fmt.Errorf("failed to delete ticket: %w", err)
	}
	if affected, err := res.RowsAffected(); err == nil && affected == 0 {
		return fmt.Errorf("failed to delete ticket %d: %w", ticketID, sql.ErrNoRows)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit ticket delete: %w", err)
	}
	return nil
}

// containsInt checks if a slice contains an integer.
func containsInt(slice []int, val int) bool {
	for _, v := range slice {
		if v == val {
			return true
		}
	}
	return false
}

// makePlaceholders creates SQL placeholders like "?, ?, ?".
func makePlaceholders(count int, _ *int) string {
	if count <= 0 {
		return ""
	}
	placeholders := make([]string, count)
	for i := range placeholders {
		placeholders[i] = "?"
	}
	return strings.Join(placeholders, ", ")
}

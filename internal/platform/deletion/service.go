package deletion

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/lookups"
	"github.com/goatkit/goatflow/internal/platform/organisation"
)

// CascadeHandler is a function that a plugin registers to handle entity deletion.
type CascadeHandler func(ctx context.Context, entityType string, entityID int64) error

// pluginCascadeEntry holds a plugin's soft and/or hard cascade handlers for
// a given (entityType, pluginName) pair. Either handler may be nil.
type pluginCascadeEntry struct {
	soft CascadeHandler
	hard CascadeHandler
}

// Package-level cascade registry. Shared across all Service instances
// because deletion.NewService() is called per-HostAPI-request rather
// than held as a singleton, so instance-local registrations would be
// lost between the plugin-load call that registers them and the
// EntitySoftDelete call that needs to fire them.
var (
	pluginCascadeMu sync.RWMutex
	pluginCascades  = make(map[string]map[string]pluginCascadeEntry) // entityType → pluginName → entry

	// preDispatchHook is invoked immediately before runCascades iterates
	// the registry. The plugin manager sets it at boot to eager-load any
	// discovered-but-unloaded plugin, so a plugin that declares Cascades
	// but has never been called still has its handlers registered by the
	// time the dispatch loop runs. Nil when the platform runs without a
	// plugin manager (tests).
	preDispatchHook func(ctx context.Context, entityType string)
)

// SetPreDispatchHook registers a hook that the deletion service calls
// before dispatching cascades for an entityType. Intended for the
// plugin manager to lazy-load plugins whose cascade closures aren't in
// the registry yet. Safe to call once at boot.
func SetPreDispatchHook(fn func(ctx context.Context, entityType string)) {
	pluginCascadeMu.Lock()
	defer pluginCascadeMu.Unlock()
	preDispatchHook = fn
}

// ArticleContentDeleter removes an article's attachments and raw email from
// the product's article store (DB rows or OTRS ArticleStorageFS files) as part
// of tx. It is injected so this platform package does not import product code.
type ArticleContentDeleter func(ctx context.Context, db *sql.DB, tx *sql.Tx, articleID int64) error

var (
	articleContentMu      sync.RWMutex
	articleContentDeleter ArticleContentDeleter
)

// SetArticleContentDeleter registers the article content deleter that ticket
// hard deletes use. Without one, hard-deleting a ticket fails rather than
// leave its files behind. Call once at boot.
func SetArticleContentDeleter(fn ArticleContentDeleter) {
	articleContentMu.Lock()
	defer articleContentMu.Unlock()
	articleContentDeleter = fn
}

// RegisterPluginCascade records a plugin's cascade handlers for an
// entity type. Either soft or hard may be nil — only the non-nil
// handler fires for its corresponding deletion mode. Re-registering
// the same (entityType, pluginName) pair replaces the prior entry,
// which is what plugin reloads want.
func RegisterPluginCascade(entityType, pluginName string, soft, hard CascadeHandler) {
	pluginCascadeMu.Lock()
	defer pluginCascadeMu.Unlock()
	if _, ok := pluginCascades[entityType]; !ok {
		pluginCascades[entityType] = make(map[string]pluginCascadeEntry)
	}
	pluginCascades[entityType][pluginName] = pluginCascadeEntry{soft: soft, hard: hard}
}

// UnregisterPluginCascades clears every cascade handler registered by
// pluginName. Called when a plugin is unloaded or replaced so stale
// closures don't keep dispatching to a gone plugin.
func UnregisterPluginCascades(pluginName string) {
	pluginCascadeMu.Lock()
	defer pluginCascadeMu.Unlock()
	for entityType, m := range pluginCascades {
		delete(m, pluginName)
		if len(m) == 0 {
			delete(pluginCascades, entityType)
		}
	}
}

// pluginCascadesFor returns all handlers to fire for (entityType, mode),
// in the order plugins were registered (map iteration so actually
// unordered — callers must not depend on ordering).
func pluginCascadesFor(entityType, mode string) []CascadeHandler {
	pluginCascadeMu.RLock()
	defer pluginCascadeMu.RUnlock()
	entries := pluginCascades[entityType]
	handlers := make([]CascadeHandler, 0, len(entries))
	for _, e := range entries {
		switch mode {
		case "soft":
			if e.soft != nil {
				handlers = append(handlers, e.soft)
			}
		case "hard":
			if e.hard != nil {
				handlers = append(handlers, e.hard)
			}
		}
	}
	return handlers
}

// Service orchestrates entity deletion: soft delete, restore, hard delete,
// anonymisation, cascade, and tombstone logging. Cascade handlers live
// in the package-level registry (see RegisterPluginCascade) — Service
// no longer holds instance-local handlers because NewService() is
// called per-request and any per-instance registrations would be lost
// before dispatch.
type Service struct {
	db               *sql.DB
	repo             *Repository
	retentionDays    map[string]int // entityType → days
	defaultRetention int
}

// NewService creates a new deletion service.
func NewService() (*Service, error) {
	db, err := database.GetDB()
	if err != nil {
		return nil, err
	}
	return &Service{
		db:               db,
		repo:             NewRepositoryWithDB(db),
		retentionDays:    make(map[string]int),
		defaultRetention: 60,
	}, nil
}

// NewServiceWithDB creates a deletion service with an explicit DB.
func NewServiceWithDB(db *sql.DB) *Service {
	return &Service{
		db:               db,
		repo:             NewRepositoryWithDB(db),
		retentionDays:    make(map[string]int),
		defaultRetention: 60,
	}
}

// serviceDB returns the DB this service was constructed with, falling back
// to the global DB for zero-value services.
func (s *Service) serviceDB() (*sql.DB, error) {
	if s.db != nil {
		return s.db, nil
	}
	return database.GetDB()
}

// SetRetention sets the retention period for an entity type.
func (s *Service) SetRetention(entityType string, days int) {
	s.retentionDays[entityType] = days
}

// SoftDelete soft-deletes an entity: marks as deleted, anonymises PII, adds to recycle bin, logs.
// Marking, anonymisation, the recycle-bin entry and the tombstone run in
// one transaction on the service DB, so a failure (e.g. a rejected
// recycle-bin insert) rolls the entity back instead of leaving it
// anonymised but restorable-free.
func (s *Service) SoftDelete(ctx context.Context, entityType string, entityID int64, userID int, reason string) error {
	if existing, err := s.repo.GetRecycleBinEntry(entityType, entityID, organisation.OrgIDFromContext(ctx)); err == nil && existing != nil {
		return nil // already soft-deleted; idempotent
	}
	db, err := s.serviceDB()
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// Soft-delete using the entity's native mechanism.
	entityName, err := s.softDeleteEntity(ctx, db, tx, entityType, entityID, userID)
	if err != nil {
		return fmt.Errorf("soft delete %s/%d: %w", entityType, entityID, err)
	}

	// Anonymise PII. A failure aborts the whole soft delete.
	if err := s.repo.AnonymiseEntityCtx(ctx, tx, entityType, entityID); err != nil {
		return fmt.Errorf("anonymise %s/%d: %w", entityType, entityID, err)
	}

	// Calculate expiry.
	var expiresAt *time.Time
	days := s.retentionForType(entityType)
	if days > 0 {
		t := time.Now().AddDate(0, 0, days)
		expiresAt = &t
	}

	// Add to recycle bin.
	orgID := organisation.OrgIDFromContext(ctx)
	var orgIDPtr *int64
	if orgID > 0 {
		orgIDPtr = &orgID
	}

	entry := &RecycleBinEntry{
		EntityType: entityType,
		EntityID:   entityID,
		EntityName: &entityName,
		DeletedBy:  userID,
		DeletedAt:  time.Now(),
		ExpiresAt:  expiresAt,
		OrgID:      orgIDPtr,
	}
	if _, err := s.repo.AddToRecycleBinCtx(ctx, tx, entry); err != nil {
		return fmt.Errorf("add to recycle bin: %w", err)
	}

	// Tombstone log.
	var reasonPtr *string
	if reason != "" {
		reasonPtr = &reason
	}
	if err := s.repo.LogDeletionCtx(ctx, tx, &DeletionLog{
		EntityType: entityType, EntityID: entityID, Action: ActionSoftDelete,
		DeletedBy: userID, DeletedAt: time.Now(), OrgID: orgIDPtr, Reason: reasonPtr,
	}); err != nil {
		return fmt.Errorf("log deletion: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("soft delete %s/%d: %w", entityType, entityID, err)
	}

	// Plugin cascades (soft delete) run after the commit.
	s.runCascades(ctx, entityType, entityID, "soft")

	return nil
}

// Restore restores a soft-deleted entity from the recycle bin. The entry
// must belong to the caller's organisation; another org's entry is
// treated as absent.
func (s *Service) Restore(ctx context.Context, entityType string, entityID int64, userID int) error {
	orgID := organisation.OrgIDFromContext(ctx)
	// Verify it's in the recycle bin.
	entry, err := s.repo.GetRecycleBinEntry(entityType, entityID, orgID)
	if err != nil {
		return err
	}
	if entry == nil {
		return fmt.Errorf("entity %s/%d not found in recycle bin", entityType, entityID)
	}

	db, err := s.serviceDB()
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// Re-check inside the transaction: the pre-check above can race a
	// concurrent restore that removed the entry after it. With no org
	// context this only matches unscoped entries.
	entry, err = s.repo.GetRecycleBinEntryCtx(ctx, tx, entityType, entityID, orgID)
	if err != nil {
		return err
	}
	if entry == nil {
		return fmt.Errorf("entity %s/%d not found in recycle bin", entityType, entityID)
	}

	// Claim the entry first: exactly one concurrent restore deletes it.
	// A second restore then sees zero rows and rolls back instead of
	// restoring the entity a second time.
	if err := s.repo.RemoveFromRecycleBinCtx(ctx, tx, entityType, entityID, orgID); err != nil {
		return err
	}

	// Restore using entity's native mechanism.
	if err := s.restoreEntity(ctx, db, tx, entityType, entityID, userID); err != nil {
		return fmt.Errorf("restore %s/%d: %w", entityType, entityID, err)
	}

	// Tombstone log.
	var orgIDPtr *int64
	if orgID > 0 {
		orgIDPtr = &orgID
	}
	if err := s.repo.LogDeletionCtx(ctx, tx, &DeletionLog{
		EntityType: entityType, EntityID: entityID, Action: ActionRestore,
		DeletedBy: userID, DeletedAt: time.Now(), OrgID: orgIDPtr,
	}); err != nil {
		return fmt.Errorf("log deletion: %w", err)
	}
	return tx.Commit()
}

// HardDelete permanently removes an entity and all linked data. The entity
// is deleted first; plugin cascades run afterwards so a cascade failure
// cannot leave a half-deleted entity behind.
func (s *Service) HardDelete(ctx context.Context, entityType string, entityID int64, userID int, reason string) error {
	// Hard delete the entity.
	if err := s.hardDeleteEntity(ctx, entityType, entityID); err != nil {
		return fmt.Errorf("hard delete %s/%d: %w", entityType, entityID, err)
	}

	orgID := organisation.OrgIDFromContext(ctx)

	// Remove from recycle bin if present. The entity is already gone, so a
	// failure here only leaves a stale bin entry that the next purge retries.
	if err := s.repo.RemoveFromRecycleBin(entityType, entityID, orgID); err != nil {
		slog.Warn("recycle bin cleanup after hard delete failed", "entity", entityType, "id", entityID, "error", err)
	}

	// Tombstone log.
	var orgIDPtr *int64
	if orgID > 0 {
		orgIDPtr = &orgID
	}
	var reasonPtr *string
	if reason != "" {
		reasonPtr = &reason
	}
	if err := s.repo.LogDeletion(&DeletionLog{
		EntityType: entityType, EntityID: entityID, Action: ActionHardDelete,
		DeletedBy: userID, DeletedAt: time.Now(), OrgID: orgIDPtr, Reason: reasonPtr,
	}); err != nil {
		slog.Warn("deletion tombstone log failed", "action", ActionHardDelete, "entity", entityType, "id", entityID, "error", err)
	}

	// Plugin cascades (hard delete) — after the entity is gone.
	s.runCascades(ctx, entityType, entityID, "hard")

	return nil
}

// RecycleBinList returns entries from the recycle bin.
func (s *Service) RecycleBinList(ctx context.Context, entityType string) ([]RecycleBinEntry, error) {
	orgID := organisation.OrgIDFromContext(ctx)
	return s.repo.ListRecycleBin(entityType, orgID)
}

// ScopeSoftDelete soft-deletes all entities of a given type within an org scope.
// Used for project/exercise teardown.
func (s *Service) ScopeSoftDelete(ctx context.Context, entityType string, entityIDs []int64, userID int, reason string) (int, error) {
	deleted := 0
	for _, id := range entityIDs {
		if err := s.SoftDelete(ctx, entityType, id, userID, reason); err != nil {
			slog.Warn("scope soft delete failed", "entity", entityType, "id", id, "error", err)
			continue
		}
		deleted++
	}
	return deleted, nil
}

// ScopeHardDelete permanently removes all entities of a given type by IDs.
// Requires entity.hard_delete permission (checked by caller).
func (s *Service) ScopeHardDelete(ctx context.Context, entityType string, entityIDs []int64, userID int, reason string) (int, error) {
	deleted := 0
	for _, id := range entityIDs {
		if err := s.HardDelete(ctx, entityType, id, userID, reason); err != nil {
			slog.Warn("scope hard delete failed", "entity", entityType, "id", id, "error", err)
			continue
		}
		deleted++
	}
	return deleted, nil
}

// PurgeExpired hard-deletes all expired recycle bin entries; the recycle-bin
// retention job calls it. Each entry is purged in its own organisation, so the
// deletion log and plugin cascades see the right one. Failures are logged and
// the entry stays for the next run.
func (s *Service) PurgeExpired(ctx context.Context) (int, error) {
	expired, err := s.repo.ListExpired()
	if err != nil {
		return 0, err
	}

	purged := 0
	for _, entry := range expired {
		entryCtx := ctx
		if entry.OrgID != nil {
			entryCtx = organisation.WithOrgID(ctx, *entry.OrgID)
		}
		if err := s.HardDelete(entryCtx, entry.EntityType, entry.EntityID, entry.DeletedBy, "auto-purge: retention expired"); err != nil {
			slog.Warn("auto-purge failed", "entity", entry.EntityType, "id", entry.EntityID, "error", err)
			continue
		}
		purged++
	}
	return purged, nil
}

// --- Internal entity-type dispatch ---

func (s *Service) softDeleteEntity(ctx context.Context, db *sql.DB, q querier, entityType string, entityID int64, userID int) (string, error) {
	now := time.Now()
	switch entityType {
	case EntityTicket:
		title, err := lookupEntityName(ctx, q, "SELECT title FROM ticket WHERE id = ?", entityID)
		if err != nil {
			return "", err
		}
		closedStateID, err := lookups.ID(ctx, db, lookups.StateLookup, lookups.StateClosedSuccessful)
		if err != nil {
			return title, err
		}
		_, err = q.ExecContext(ctx, database.ConvertPlaceholders(
			"UPDATE ticket SET archive_flag = 1, ticket_state_id = ?, change_time = ?, change_by = ? WHERE id = ?"),
			closedStateID, now, userID, entityID)
		return title, err

	case EntityContact:
		name, err := lookupEntityName(ctx, q, "SELECT CONCAT(first_name, ' ', last_name) FROM customer_user WHERE id = ?", entityID)
		if err != nil {
			return "", err
		}
		_, err = q.ExecContext(ctx, database.ConvertPlaceholders(
			"UPDATE customer_user SET valid_id = 2, change_time = ?, change_by = ? WHERE id = ?"),
			now, userID, entityID)
		return name, err

	case EntityAgent:
		login, err := lookupEntityName(ctx, q, "SELECT login FROM users WHERE id = ?", entityID)
		if err != nil {
			return "", err
		}
		_, err = q.ExecContext(ctx, database.ConvertPlaceholders(
			"UPDATE users SET valid_id = 2, change_time = ?, change_by = ? WHERE id = ?"),
			now, userID, entityID)
		return login, err

	case EntityQueue:
		name, err := lookupEntityName(ctx, q, "SELECT name FROM queue WHERE id = ?", entityID)
		if err != nil {
			return "", err
		}
		_, err = q.ExecContext(ctx, database.ConvertPlaceholders(
			"UPDATE queue SET valid_id = 2, change_time = ?, change_by = ? WHERE id = ?"),
			now, userID, entityID)
		return name, err

	case EntityOrganisation:
		name, err := lookupEntityName(ctx, q, "SELECT name FROM gk_organisation WHERE id = ?", entityID)
		if err != nil {
			return "", err
		}
		_, err = q.ExecContext(ctx, database.ConvertPlaceholders(
			"UPDATE gk_organisation SET status = 'archived', change_time = ?, change_by = ? WHERE id = ?"),
			now, userID, entityID)
		return name, err

	case EntityCustomerGroup:
		key := strconv.FormatInt(entityID, 10)
		name, err := lookupEntityName(ctx, q, "SELECT name FROM customer_company WHERE customer_id = ?", key)
		if err != nil {
			return "", err
		}
		_, err = q.ExecContext(ctx, database.ConvertPlaceholders(
			"UPDATE customer_company SET valid_id = 2, change_time = ?, change_by = ? WHERE customer_id = ?"),
			now, userID, key)
		return name, err

	default:
		return "", fmt.Errorf("unsupported entity type for soft delete: %s", entityType)
	}
}

// lookupEntityName reads the display name of the entity being deleted. A
// missing row is an error: otherwise the UPDATE below would touch nothing and
// a phantom entry would land in the recycle bin.
func lookupEntityName(ctx context.Context, q querier, query string, key any) (string, error) {
	var name string
	err := q.QueryRowContext(ctx, database.ConvertPlaceholders(query), key).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("entity %v not found", key)
	}
	if err != nil {
		return "", fmt.Errorf("look up entity %v: %w", key, err)
	}
	return name, nil
}

func (s *Service) restoreEntity(ctx context.Context, db *sql.DB, q querier, entityType string, entityID int64, userID int) error {
	now := time.Now()
	switch entityType {
	case EntityTicket:
		newStateID, err := lookups.ID(ctx, db, lookups.StateLookup, lookups.StateNew)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, database.ConvertPlaceholders(
			"UPDATE ticket SET archive_flag = 0, ticket_state_id = ?, change_time = ?, change_by = ? WHERE id = ?"),
			newStateID, now, userID, entityID)
		return err

	case EntityContact:
		_, err := q.ExecContext(ctx, database.ConvertPlaceholders(
			"UPDATE customer_user SET valid_id = 1, change_time = ?, change_by = ? WHERE id = ?"),
			now, userID, entityID)
		return err

	case EntityAgent:
		_, err := q.ExecContext(ctx, database.ConvertPlaceholders(
			"UPDATE users SET valid_id = 1, change_time = ?, change_by = ? WHERE id = ?"),
			now, userID, entityID)
		return err

	case EntityQueue:
		_, err := q.ExecContext(ctx, database.ConvertPlaceholders(
			"UPDATE queue SET valid_id = 1, change_time = ?, change_by = ? WHERE id = ?"),
			now, userID, entityID)
		return err

	case EntityOrganisation:
		_, err := q.ExecContext(ctx, database.ConvertPlaceholders(
			"UPDATE gk_organisation SET status = 'active', change_time = ?, change_by = ? WHERE id = ?"),
			now, userID, entityID)
		return err

	case EntityCustomerGroup:
		_, err := q.ExecContext(ctx, database.ConvertPlaceholders(
			"UPDATE customer_company SET valid_id = 1, change_time = ?, change_by = ? WHERE customer_id = ?"),
			now, userID, strconv.FormatInt(entityID, 10))
		return err

	default:
		return fmt.Errorf("unsupported entity type for restore: %s", entityType)
	}
}

func (s *Service) hardDeleteEntity(ctx context.Context, entityType string, entityID int64) error {
	db, err := s.serviceDB()
	if err != nil {
		return err
	}

	switch entityType {
	case EntityTicket:
		return hardDeleteTicket(ctx, db, entityID)

	case EntityContact:
		return execInTx(ctx, db, entityID, "DELETE FROM customer_user WHERE id = ?")

	case EntityAgent:
		return hardDeleteAgent(ctx, db, entityID)

	case EntityQueue:
		return hardDeleteQueue(ctx, db, entityID)

	case EntityOrganisation:
		return execInTx(ctx, db, entityID, "DELETE FROM gk_organisation WHERE id = ?")

	case EntityCustomerGroup:
		return hardDeleteCustomerGroup(ctx, db, entityID)

	default:
		return fmt.Errorf("unsupported entity type for hard delete: %s", entityType)
	}
}

// execInTx runs each statement with entityID as its only argument in one
// transaction, so a failing child delete leaves the entity fully intact.
func execInTx(ctx context.Context, db *sql.DB, entityID int64, stmts ...string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(stmt), entityID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func hardDeleteAgent(ctx context.Context, db *sql.DB, entityID int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var systemID int64
	if err := tx.QueryRowContext(ctx, database.ConvertPlaceholders("SELECT id FROM users WHERE login = ? LIMIT 1"), "system").Scan(&systemID); err != nil {
		systemID = 1
	}
	if systemID == entityID {
		return fmt.Errorf("refusing to hard-delete the system user")
	}
	for _, tbl := range []string{"ticket", "article"} {
		if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders("UPDATE "+tbl+" SET create_by = ?, change_by = ? WHERE create_by = ? OR change_by = ?"), systemID, systemID, entityID, entityID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders("DELETE FROM group_user WHERE user_id = ?"), entityID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders("DELETE FROM users WHERE id = ?"), entityID); err != nil {
		return err
	}
	return tx.Commit()
}

// hardDeleteCustomerGroup removes a customer_company row (keyed by the
// varchar customer_id) and the rows that reference it, in one transaction.
func hardDeleteCustomerGroup(ctx context.Context, db *sql.DB, entityID int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	key := strconv.FormatInt(entityID, 10)
	for _, stmt := range []string{
		"DELETE FROM customer_user_customer WHERE customer_id = ?",
		"DELETE FROM customer_user WHERE customer_id = ?",
		"DELETE FROM customer_company WHERE customer_id = ?",
	} {
		if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(stmt), key); err != nil {
			return fmt.Errorf("hard delete customer_group %d: %w", entityID, err)
		}
	}
	return tx.Commit()
}

// hardDeleteQueue removes a queue and everything that references it, in one
// transaction: tickets (with their full article cascade) first, then the
// queue-scoped child rows, then the queue itself. The foreign keys are
// RESTRICT, so a bare DELETE fails whenever the queue has tickets.
func hardDeleteQueue(ctx context.Context, db *sql.DB, queueID int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, database.ConvertPlaceholders("SELECT id FROM ticket WHERE queue_id = ?"), queueID)
	if err != nil {
		return fmt.Errorf("list tickets of queue %d: %w", queueID, err)
	}
	var ticketIDs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		ticketIDs = append(ticketIDs, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, ticketID := range ticketIDs {
		if err := hardDeleteTicketTx(ctx, db, tx, ticketID); err != nil {
			return err
		}
	}

	for _, stmt := range []string{
		"DELETE FROM ticket_history WHERE queue_id = ?",
		"DELETE FROM ticket_index WHERE queue_id = ?",
		"DELETE FROM personal_queues WHERE queue_id = ?",
		"DELETE FROM queue_auto_response WHERE queue_id = ?",
		"DELETE FROM queue_preferences WHERE queue_id = ?",
		"DELETE FROM queue_standard_template WHERE queue_id = ?",
		"DELETE FROM queue WHERE id = ?",
	} {
		if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(stmt), queueID); err != nil {
			return fmt.Errorf("hard delete queue %d: %w", queueID, err)
		}
	}
	return tx.Commit()
}

// ticketArticles selects the ids of a ticket's articles.
const ticketArticles = "SELECT id FROM article WHERE ticket_id = ?"

// hardDeleteTicket removes a ticket and every row that references it, in one
// transaction. Article content goes through the injected article content
// deleter. The ticket and article foreign keys are RESTRICT, so dependent
// rows go first.
func hardDeleteTicket(ctx context.Context, db *sql.DB, ticketID int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := hardDeleteTicketTx(ctx, db, tx, ticketID); err != nil {
		return err
	}
	return tx.Commit()
}

// hardDeleteTicketTx is hardDeleteTicket's body on a caller-owned tx, so
// queue hard deletes can cascade through tickets in the same transaction.
func hardDeleteTicketTx(ctx context.Context, db *sql.DB, tx *sql.Tx, ticketID int64) error {
	articleContentMu.RLock()
	deleteContent := articleContentDeleter
	articleContentMu.RUnlock()
	if deleteContent == nil {
		return fmt.Errorf("hard delete ticket %d: no article content deleter configured", ticketID)
	}

	rows, err := tx.QueryContext(ctx, database.ConvertPlaceholders(ticketArticles), ticketID)
	if err != nil {
		return fmt.Errorf("list articles of ticket %d: %w", ticketID, err)
	}
	var articleIDs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		articleIDs = append(articleIDs, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range articleIDs {
		if err := deleteContent(ctx, db, tx, id); err != nil {
			return err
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
		"DELETE FROM ticket WHERE id = ?",
	}
	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(stmt), ticketID); err != nil {
			return fmt.Errorf("hard delete ticket %d: %w", ticketID, err)
		}
	}
	key := strconv.FormatInt(ticketID, 10)
	if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(`
		DELETE FROM link_relation
		WHERE (source_key = ? AND source_object_id IN (SELECT id FROM link_object WHERE name = 'Ticket'))
		   OR (target_key = ? AND target_object_id IN (SELECT id FROM link_object WHERE name = 'Ticket'))`),
		key, key); err != nil {
		return fmt.Errorf("hard delete links of ticket %d: %w", ticketID, err)
	}
	return nil
}

func (s *Service) runCascades(ctx context.Context, entityType string, entityID int64, mode string) {
	// Let the plugin manager ensure any discovered-but-unloaded plugin
	// gets a chance to register its cascade closures before we dispatch.
	// Without this, a plugin that was uploaded mid-session but never
	// called would silently skip cascade cleanup.
	pluginCascadeMu.RLock()
	hook := preDispatchHook
	pluginCascadeMu.RUnlock()
	if hook != nil {
		hook(ctx, entityType)
	}

	for _, h := range pluginCascadesFor(entityType, mode) {
		// A panicking plugin cascade must not take the request down;
		// the entity deletion itself already committed.
		func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Warn("plugin cascade handler panicked", "entity", entityType, "id", entityID, "mode", mode, "panic", r)
				}
			}()
			if err := h(ctx, entityType, entityID); err != nil {
				slog.Warn("plugin cascade handler failed", "entity", entityType, "id", entityID, "mode", mode, "error", err)
			}
		}()
	}
}

func (s *Service) retentionForType(entityType string) int {
	if days, ok := s.retentionDays[entityType]; ok {
		return days
	}
	return s.defaultRetention
}

// --- HostAPI types (for RecycleBinList return) ---

// ToJSON converts a RecycleBinEntry to a JSON-friendly map.
func (e *RecycleBinEntry) ToJSON() map[string]any {
	m := map[string]any{
		"entity_type": e.EntityType,
		"entity_id":   e.EntityID,
		"deleted_by":  e.DeletedBy,
		"deleted_at":  e.DeletedAt.Format(time.RFC3339),
	}
	if e.EntityName != nil {
		m["entity_name"] = *e.EntityName
	}
	if e.ExpiresAt != nil {
		m["expires_at"] = e.ExpiresAt.Format(time.RFC3339)
	}
	return m
}

// RecycleBinToJSON converts a slice of entries to JSON bytes.
func RecycleBinToJSON(entries []RecycleBinEntry) (json.RawMessage, error) {
	items := make([]map[string]any, len(entries))
	for i, e := range entries {
		items[i] = e.ToJSON()
	}
	return json.Marshal(items)
}

package deletion

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"time"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// querier is the subset of *sql.DB and *sql.Tx the repository writes
// through, so multi-statement operations can run inside a transaction.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Repository provides CRUD for the recycle bin and deletion log.
type Repository struct {
	db *sql.DB
}

// NewRepository creates a repository using the global DB.
func NewRepository() (*Repository, error) {
	db, err := database.GetDB()
	if err != nil {
		return nil, err
	}
	return &Repository{db: db}, nil
}

// NewRepositoryWithDB creates a repository with an explicit DB connection.
func NewRepositoryWithDB(db *sql.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) errNoDB() error {
	if r == nil || r.db == nil {
		return fmt.Errorf("database not initialized")
	}
	return nil
}

// --- Recycle Bin ---

// AddToRecycleBin adds an entry to the recycle bin.
func (r *Repository) AddToRecycleBin(entry *RecycleBinEntry) (int64, error) {
	return r.AddToRecycleBinCtx(context.Background(), r.db, entry)
}

// AddToRecycleBinCtx adds an entry through q (a *sql.DB or *sql.Tx).
func (r *Repository) AddToRecycleBinCtx(ctx context.Context, q querier, entry *RecycleBinEntry) (int64, error) {
	if r == nil || r.db == nil {
		return 0, fmt.Errorf("add to recycle bin: database not initialized")
	}
	query := database.ConvertPlaceholders(`
		INSERT INTO gk_recycle_bin (entity_type, entity_id, entity_name, deleted_by, deleted_at, expires_at, org_id)
		VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id
	`)
	args := []any{
		entry.EntityType, entry.EntityID, entry.EntityName,
		entry.DeletedBy, entry.DeletedAt, entry.ExpiresAt, entry.OrgID,
	}
	var id int64
	var err error
	if tx, ok := q.(*sql.Tx); ok {
		id, err = database.GetAdapter().InsertWithReturningTx(tx, query, args...)
	} else {
		id, err = database.GetAdapter().InsertWithReturning(r.db, query, args...)
	}
	if err != nil {
		return 0, fmt.Errorf("add to recycle bin: %w", err)
	}
	return id, nil
}

// ListRecycleBin lists entries in the recycle bin, optionally filtered by entity type.
func (r *Repository) ListRecycleBin(entityType string, orgID int64) ([]RecycleBinEntry, error) {
	if err := r.errNoDB(); err != nil {
		return nil, err
	}
	query := "SELECT id, entity_type, entity_id, entity_name, deleted_by, deleted_at, expires_at, org_id FROM gk_recycle_bin"
	var args []any
	var conditions []string

	if entityType != "" {
		conditions = append(conditions, "entity_type = ?")
		args = append(args, entityType)
	}
	if orgID > 0 {
		conditions = append(conditions, "(org_id = ? OR org_id IS NULL)")
		args = append(args, orgID)
	}

	if len(conditions) > 0 {
		query += " WHERE "
		for i, c := range conditions {
			if i > 0 {
				query += " AND "
			}
			query += c
		}
	}
	query += " ORDER BY deleted_at DESC"

	rows, err := r.db.Query(database.ConvertPlaceholders(query), args...)
	if err != nil {
		return nil, fmt.Errorf("list recycle bin: %w", err)
	}
	defer rows.Close()

	var entries []RecycleBinEntry
	for rows.Next() {
		var e RecycleBinEntry
		if err := rows.Scan(&e.ID, &e.EntityType, &e.EntityID, &e.EntityName,
			&e.DeletedBy, &e.DeletedAt, &e.ExpiresAt, &e.OrgID); err != nil {
			return nil, fmt.Errorf("scan recycle bin: %w", err)
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// GetRecycleBinEntry retrieves a specific recycle bin entry. When orgID
// is positive, entries belonging to another organisation are treated as
// absent: callers must not see or restore another org's bin entries. With
// no org context (orgID <= 0) only unscoped entries are visible, so a
// missing org context can never leak a multi-org entry.
func (r *Repository) GetRecycleBinEntry(entityType string, entityID int64, orgID int64) (*RecycleBinEntry, error) {
	return r.GetRecycleBinEntryCtx(context.Background(), r.db, entityType, entityID, orgID)
}

// GetRecycleBinEntryCtx is GetRecycleBinEntry through q (a *sql.DB or
// *sql.Tx), so Restore can re-check the entry inside its transaction.
func (r *Repository) GetRecycleBinEntryCtx(ctx context.Context, q querier, entityType string, entityID int64, orgID int64) (*RecycleBinEntry, error) {
	if q == nil {
		return nil, fmt.Errorf("get recycle bin entry: database not initialized")
	}
	query := "SELECT id, entity_type, entity_id, entity_name, deleted_by, deleted_at, expires_at, org_id FROM gk_recycle_bin WHERE entity_type = ? AND entity_id = ?"
	args := []any{entityType, entityID}
	if orgID > 0 {
		query += " AND (org_id IS NULL OR org_id = ?)"
		args = append(args, orgID)
	} else {
		query += " AND org_id IS NULL"
	}
	var e RecycleBinEntry
	err := q.QueryRowContext(ctx, database.ConvertPlaceholders(query), args...).Scan(
		&e.ID, &e.EntityType, &e.EntityID, &e.EntityName,
		&e.DeletedBy, &e.DeletedAt, &e.ExpiresAt, &e.OrgID,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get recycle bin entry: %w", err)
	}
	return &e, nil
}

// RemoveFromRecycleBin removes an entry from the recycle bin (after restore or hard delete).
// When orgID is positive, only that organisation's entry (or an unscoped one) is removed.
func (r *Repository) RemoveFromRecycleBin(entityType string, entityID int64, orgID int64) error {
	return r.RemoveFromRecycleBinCtx(context.Background(), r.db, entityType, entityID, orgID)
}

// RemoveFromRecycleBinCtx is RemoveFromRecycleBin through q (a *sql.DB or *sql.Tx).
func (r *Repository) RemoveFromRecycleBinCtx(ctx context.Context, q querier, entityType string, entityID int64, orgID int64) error {
	if q == nil {
		return fmt.Errorf("remove from recycle bin: database not initialized")
	}
	query := "DELETE FROM gk_recycle_bin WHERE entity_type = ? AND entity_id = ?"
	args := []any{entityType, entityID}
	if orgID > 0 {
		query += " AND (org_id IS NULL OR org_id = ?)"
		args = append(args, orgID)
	} else {
		query += " AND org_id IS NULL"
	}
	res, err := q.ExecContext(ctx, database.ConvertPlaceholders(query), args...)
	if err != nil {
		return fmt.Errorf("remove from recycle bin: %w", err)
	}
	if n, _ := res.RowsAffected(); n < 1 {
		return fmt.Errorf("remove from recycle bin: entry %s/%d not found or already removed", entityType, entityID)
	}
	return nil
}

// ListExpired returns recycle bin entries that have passed their expiry date.
func (r *Repository) ListExpired() ([]RecycleBinEntry, error) {
	if err := r.errNoDB(); err != nil {
		return nil, err
	}
	query := database.ConvertPlaceholders(
		"SELECT id, entity_type, entity_id, entity_name, deleted_by, deleted_at, expires_at, org_id FROM gk_recycle_bin WHERE expires_at IS NOT NULL AND expires_at < ?")
	rows, err := r.db.Query(query, time.Now())
	if err != nil {
		return nil, fmt.Errorf("list expired: %w", err)
	}
	defer rows.Close()

	var entries []RecycleBinEntry
	for rows.Next() {
		var e RecycleBinEntry
		if err := rows.Scan(&e.ID, &e.EntityType, &e.EntityID, &e.EntityName,
			&e.DeletedBy, &e.DeletedAt, &e.ExpiresAt, &e.OrgID); err != nil {
			return nil, fmt.Errorf("scan expired: %w", err)
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// --- Tombstone Log ---

// LogDeletion writes an immutable tombstone entry.
func (r *Repository) LogDeletion(entry *DeletionLog) error {
	return r.LogDeletionCtx(context.Background(), r.db, entry)
}

// LogDeletionCtx writes a tombstone through q (a *sql.DB or *sql.Tx).
func (r *Repository) LogDeletionCtx(ctx context.Context, q querier, entry *DeletionLog) error {
	if q == nil {
		return fmt.Errorf("log deletion: database not initialized")
	}
	query := database.ConvertPlaceholders(`
		INSERT INTO gk_deletion_log (entity_type, entity_id, action, deleted_by, deleted_at, org_id, reason)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`)
	if _, err := q.ExecContext(ctx, query,
		entry.EntityType, entry.EntityID, entry.Action,
		entry.DeletedBy, entry.DeletedAt, entry.OrgID, entry.Reason,
	); err != nil {
		return fmt.Errorf("log deletion: %w", err)
	}
	return nil
}

// GetDeletionLog retrieves deletion history for an entity.
func (r *Repository) GetDeletionLog(entityType string, entityID int64) ([]DeletionLog, error) {
	if err := r.errNoDB(); err != nil {
		return nil, err
	}
	query := database.ConvertPlaceholders(
		"SELECT id, entity_type, entity_id, action, deleted_by, deleted_at, org_id, reason FROM gk_deletion_log WHERE entity_type = ? AND entity_id = ? ORDER BY deleted_at DESC")
	rows, err := r.db.Query(query, entityType, entityID)
	if err != nil {
		return nil, fmt.Errorf("get deletion log: %w", err)
	}
	defer rows.Close()

	var logs []DeletionLog
	for rows.Next() {
		var l DeletionLog
		if err := rows.Scan(&l.ID, &l.EntityType, &l.EntityID, &l.Action,
			&l.DeletedBy, &l.DeletedAt, &l.OrgID, &l.Reason); err != nil {
			return nil, fmt.Errorf("scan deletion log: %w", err)
		}
		logs = append(logs, l)
	}
	return logs, rows.Err()
}

// --- Anonymisation ---

// AnonymiseEntity replaces PII fields with [DELETED] for a given entity.
func (r *Repository) AnonymiseEntity(entityType string, entityID int64) error {
	return r.AnonymiseEntityCtx(context.Background(), r.db, entityType, entityID)
}

// AnonymiseEntityCtx anonymises through q (a *sql.DB or *sql.Tx), matching
// each field on its own key column (customer_id for customer_company).
func (r *Repository) AnonymiseEntityCtx(ctx context.Context, q querier, entityType string, entityID int64) error {
	if q == nil {
		return fmt.Errorf("anonymise: database not initialized")
	}
	fields, ok := AnonymiseConfig[entityType]
	if !ok || len(fields) == 0 {
		return nil // No PII to anonymise for this entity type.
	}

	for _, f := range fields {
		value := f.Value
		if value == "" {
			value = DefaultAnonymiseValue
		}
		keyColumn := f.KeyColumn
		if keyColumn == "" {
			keyColumn = "id"
		}
		key := any(entityID)
		if keyColumn == "customer_id" {
			// customer_company.customer_id is a VARCHAR primary key.
			key = strconv.FormatInt(entityID, 10)
		}
		query := database.ConvertPlaceholders(
			fmt.Sprintf("UPDATE %s SET %s = ? WHERE %s = ?", f.Table, f.Column, keyColumn)) //nolint:gk-sql-sprintf // internal schema identifiers; values bound via ?
		if _, err := q.ExecContext(ctx, query, value, key); err != nil {
			return fmt.Errorf("anonymise %s.%s: %w", f.Table, f.Column, err)
		}
	}
	return nil
}

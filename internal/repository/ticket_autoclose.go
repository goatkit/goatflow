package repository

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/goatkit/goatflow/internal/models"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// AutoCloseResult captures how many tickets each transition touched.
type AutoCloseResult struct {
	Transitions map[string]int64
	Total       int64
}

// AutoClosePendingTickets moves tickets out of pending auto-close states when deadlines expire.
// This includes tickets with no pending date set (legacy/migrated data) - these are treated
// as due immediately to ensure they get processed.
func (r *TicketRepository) AutoClosePendingTickets(
	ctx context.Context,
	now time.Time,
	transitions map[string]string,
	systemUserID int,
) (*AutoCloseResult, error) {
	if len(transitions) == 0 {
		return &AutoCloseResult{Transitions: make(map[string]int64)}, nil
	}

	names := make([]string, 0, len(transitions)*2)
	nameSet := make(map[string]struct{})
	ordered := make([]string, 0, len(transitions))
	for from, to := range transitions {
		ordered = append(ordered, from)
		if _, ok := nameSet[from]; !ok {
			nameSet[from] = struct{}{}
			names = append(names, from)
		}
		if _, ok := nameSet[to]; !ok {
			nameSet[to] = struct{}{}
			names = append(names, to)
		}
	}
	sort.Strings(ordered)
	sort.Strings(names)

	placeholders := make([]string, len(names))
	args := make([]any, len(names))
	for i, name := range names {
		placeholders[i] = "?"
		args[i] = name
	}

	query := fmt.Sprintf(
		"SELECT id, name FROM ticket_state WHERE name IN (%s)",
		strings.Join(placeholders, ", "),
	) //nolint:gk-sql-sprintf // internal schema identifier; values bound via ?

	rows, err := r.db.QueryContext(ctx, database.ConvertPlaceholders(query), args...)
	if err != nil {
		return nil, fmt.Errorf("lookup ticket states: %w", err)
	}
	defer rows.Close()

	stateIDs := make(map[string]int)
	for rows.Next() {
		var (
			id   int
			name string
		)
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("scan ticket state: %w", err)
		}
		stateIDs[name] = id
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate ticket states: %w", err)
	}

	result := &AutoCloseResult{Transitions: make(map[string]int64)}
	for _, from := range ordered {
		to := transitions[from]
		sourceID, ok := stateIDs[from]
		if !ok {
			return nil, fmt.Errorf("ticket state %q not found", from)
		}
		targetID, ok := stateIDs[to]
		if !ok {
			return nil, fmt.Errorf("ticket state %q not found", to)
		}
		rows, err := r.db.QueryContext(ctx, database.ConvertPlaceholders(
			`SELECT id FROM ticket WHERE ticket_state_id = ? AND ((until_time > 0 AND until_time <= ?) OR until_time = 0) AND archive_flag = 0 ORDER BY id`), sourceID, now.Unix())
		if err != nil {
			return nil, fmt.Errorf("auto-close lookup %s -> %s: %w", from, to, err)
		}
		var ids []int
		for rows.Next() {
			var id int
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close() // #nosec G104 -- closing an already-erroring result set; the scan error is returned
				return nil, fmt.Errorf("scan auto-close ticket: %w", err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close() // #nosec G104 -- closing an already-erroring result set; the iteration error is returned
			return nil, fmt.Errorf("iterate auto-close tickets: %w", err)
		}
		_ = rows.Close() // #nosec G104 -- rows.Close error is not actionable after successful iteration
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, fmt.Errorf("begin auto-close transaction: %w", err)
		}
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, database.ConvertPlaceholders(
				`UPDATE ticket SET ticket_state_id = ?, until_time = 0, change_time = CURRENT_TIMESTAMP, change_by = ? WHERE id = ? AND ticket_state_id = ?`), targetID, systemUserID, id, sourceID); err != nil {
				_ = tx.Rollback()
				return nil, fmt.Errorf("auto-close transition %s -> %s: %w", from, to, err)
			}
			if err := r.AddTicketHistoryEntry(ctx, tx, models.TicketHistoryInsert{
				TicketID: id, StateID: targetID, CreatedBy: systemUserID, HistoryType: "StateUpdate", Name: fmt.Sprintf("Auto-close: %s -> %s", from, to), CreatedAt: now,
			}); err != nil {
				_ = tx.Rollback()
				return nil, fmt.Errorf("record auto-close history for ticket %d: %w", id, err)
			}
		}
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("commit auto-close %s -> %s: %w", from, to, err)
		}
		result.Transitions[from] = int64(len(ids))
		result.Total += int64(len(ids))
	}
	return result, nil
}

package repository

import (
	"database/sql"
	"fmt"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/lookups"

	"github.com/goatkit/goatflow/internal/models"
)

// TicketStateRepository handles database operations for ticket states.
type TicketStateRepository struct {
	db *sql.DB
}

// NewTicketStateRepository creates a new ticket state repository.
func NewTicketStateRepository(db *sql.DB) *TicketStateRepository {
	return &TicketStateRepository{db: db}
}

// GetByID retrieves a ticket state by ID.
func (r *TicketStateRepository) GetByID(id uint) (*models.TicketState, error) {
	query := database.ConvertPlaceholders(`
		SELECT id, name, type_id, comments, valid_id,
		       create_time, create_by, change_time, change_by
		FROM ticket_state
		WHERE id = ?`)

	var state models.TicketState
	err := r.db.QueryRow(query, id).Scan(
		&state.ID,
		&state.Name,
		&state.TypeID,
		&state.Comments,
		&state.ValidID,
		&state.CreateTime,
		&state.CreateBy,
		&state.ChangeTime,
		&state.ChangeBy,
	)

	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("ticket state not found")
	}

	return &state, err
}

// GetByName retrieves a ticket state by name.
func (r *TicketStateRepository) GetByName(name string) (*models.TicketState, error) {
	query := database.ConvertPlaceholders(`
		SELECT id, name, type_id, comments, valid_id,
		       create_time, create_by, change_time, change_by
		FROM ticket_state
		WHERE name = ? AND valid_id = 1`)

	var state models.TicketState
	err := r.db.QueryRow(query, name).Scan(
		&state.ID,
		&state.Name,
		&state.TypeID,
		&state.Comments,
		&state.ValidID,
		&state.CreateTime,
		&state.CreateBy,
		&state.ChangeTime,
		&state.ChangeBy,
	)

	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("ticket state '%s' not found", name)
	}

	return &state, err
}

// GetByTypeID retrieves all ticket states for a specific type.
func (r *TicketStateRepository) GetByTypeID(typeID uint) ([]*models.TicketState, error) {
	query := database.ConvertPlaceholders(`
		SELECT id, name, type_id, comments, valid_id,
		       create_time, create_by, change_time, change_by
		FROM ticket_state
		WHERE type_id = ? AND valid_id = 1
		ORDER BY name`)

	rows, err := r.db.Query(query, typeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var states []*models.TicketState
	for rows.Next() {
		var state models.TicketState
		err := rows.Scan(
			&state.ID,
			&state.Name,
			&state.TypeID,
			&state.Comments,
			&state.ValidID,
			&state.CreateTime,
			&state.CreateBy,
			&state.ChangeTime,
			&state.ChangeBy,
		)
		if err != nil {
			return nil, err
		}
		states = append(states, &state)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return states, nil
}

// List retrieves all active ticket states.
func (r *TicketStateRepository) List() ([]*models.TicketState, error) {
	query := database.ConvertPlaceholders(`
		SELECT id, name, type_id, comments, valid_id,
		       create_time, create_by, change_time, change_by
		FROM ticket_state
		WHERE valid_id = 1
		ORDER BY name`)

	rows, err := r.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var states []*models.TicketState
	for rows.Next() {
		var state models.TicketState
		err := rows.Scan(
			&state.ID,
			&state.Name,
			&state.TypeID,
			&state.Comments,
			&state.ValidID,
			&state.CreateTime,
			&state.CreateBy,
			&state.ChangeTime,
			&state.ChangeBy,
		)
		if err != nil {
			return nil, err
		}
		states = append(states, &state)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return states, nil
}

// Create creates a new ticket state.
func (r *TicketStateRepository) Create(state *models.TicketState) error {
	query := database.ConvertPlaceholders(`
		INSERT INTO ticket_state (
			name, type_id, comments, valid_id,
			create_time, create_by, change_time, change_by
		) VALUES (
			?, ?, ?, ?, ?, ?, ?, ?
		) RETURNING id`)

	id, err := database.GetAdapter().InsertWithReturning(
		r.db,
		query,
		state.Name,
		state.TypeID,
		state.Comments,
		state.ValidID,
		state.CreateTime,
		state.CreateBy,
		state.ChangeTime,
		state.ChangeBy,
	)
	if err != nil {
		return err
	}
	state.ID = uint(id) // #nosec G115 -- ticket_state.id auto-increment key, never negative
	lookups.Invalidate(r.db)
	return nil
}

// Update updates a ticket state.
func (r *TicketStateRepository) Update(state *models.TicketState) error {
	query := database.ConvertPlaceholders(`
		UPDATE ticket_state SET
			name = ?,
			type_id = ?,
			comments = ?,
			valid_id = ?,
			change_time = ?,
			change_by = ?
		WHERE id = ?`)

	result, err := r.db.Exec(
		query,
		state.Name,
		state.TypeID,
		state.Comments,
		state.ValidID,
		state.ChangeTime,
		state.ChangeBy,
		state.ID,
	)

	if err != nil {
		return err
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return err
	}

	if rowsAffected == 0 {
		return fmt.Errorf("ticket state not found")
	}

	lookups.Invalidate(r.db)
	return nil
}

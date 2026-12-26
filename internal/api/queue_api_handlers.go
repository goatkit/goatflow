package api

import (
	"database/sql"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/audit"
	"github.com/goatkit/goatflow/internal/platform/database"
)

// HandleAPIQueueGet handles GET /api/queues/:id and, through HandleGetQueueAPI,
// GET /api/v1/queues/:id (documented in api/openapi.yaml).
func HandleAPIQueueGet(c *gin.Context) {
	queueID := c.Param("id")
	id, err := strconv.Atoi(queueID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "Invalid queue ID"})
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}

	var queue struct {
		ID              int
		Name            string
		GroupID         int
		GroupName       sql.NullString
		SystemAddressID sql.NullInt32
		SalutationID    sql.NullInt32
		SignatureID     sql.NullInt32
		Comments        sql.NullString
		UnlockTimeout   sql.NullInt32
		FollowUpID      sql.NullInt32
		FollowUpLock    sql.NullInt32
		ValidID         int
	}

	err = db.QueryRow(database.ConvertPlaceholders(`
		SELECT q.id, q.name, q.group_id, g.name, q.system_address_id,
		       q.salutation_id, q.signature_id,
		       q.comments, q.unlock_timeout,
		       q.follow_up_id, q.follow_up_lock,
		       q.valid_id
		FROM queue q
		LEFT JOIN groups g ON g.id = q.group_id
		WHERE q.id = ?
	`), id).Scan(&queue.ID, &queue.Name, &queue.GroupID, &queue.GroupName, &queue.SystemAddressID,
		&queue.SalutationID, &queue.SignatureID,
		&queue.Comments, &queue.UnlockTimeout,
		&queue.FollowUpID, &queue.FollowUpLock,
		&queue.ValidID)

	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"success": false, "error": "Queue not found"})
		return
	}

	response := gin.H{
		"id":         queue.ID,
		"name":       queue.Name,
		"group_id":   queue.GroupID,
		"group_name": queue.GroupName.String,
		"valid_id":   queue.ValidID,
		"groups":     queueGroupList(queue.GroupID, queue.GroupName.String),
	}
	if queue.SystemAddressID.Valid {
		response["system_address_id"] = queue.SystemAddressID.Int32
	}
	if queue.SalutationID.Valid {
		response["salutation_id"] = queue.SalutationID.Int32
	}
	if queue.SignatureID.Valid {
		response["signature_id"] = queue.SignatureID.Int32
	}
	if queue.Comments.Valid {
		response["comments"] = queue.Comments.String
	}
	if queue.UnlockTimeout.Valid {
		response["unlock_timeout"] = queue.UnlockTimeout.Int32
	}
	if queue.FollowUpID.Valid {
		response["follow_up_id"] = queue.FollowUpID.Int32
	}
	if queue.FollowUpLock.Valid {
		response["follow_up_lock"] = queue.FollowUpLock.Int32
	}

	c.JSON(http.StatusOK, gin.H{"success": true, "data": response})
}

// HandleAPIQueueDetails handles GET /api/queues/:id/details (internal UI API,
// outside the /api/v1 Swagger base path).
func HandleAPIQueueDetails(c *gin.Context) {
	queueID := c.Param("id")
	id, err := strconv.Atoi(queueID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid queue ID"})
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database connection failed"})
		return
	}

	// Get queue details with group + system address metadata
	var queue struct {
		ID                   int            `json:"id"`
		Name                 string         `json:"name"`
		GroupID              int            `json:"group_id"`
		GroupName            sql.NullString `json:"group_name"`
		SystemAddressID      *int           `json:"system_address_id"`
		SystemAddressEmail   sql.NullString `json:"system_address_email"`
		SystemAddressDisplay sql.NullString `json:"system_address_display"`
		Comments             sql.NullString `json:"comments"`
		UnlockTimeout        sql.NullInt32  `json:"unlock_timeout"`
		FollowUpLock         sql.NullInt32  `json:"follow_up_lock"`
		ValidID              int            `json:"valid_id"`
		TicketCount          int            `json:"ticket_count"`
	}

	err = db.QueryRow(database.ConvertPlaceholders(`
		SELECT q.id, q.name, q.group_id, g.name as group_name,
		       q.system_address_id, sa.value0 AS system_address_email,
		       sa.value1 AS system_address_display,
		       q.comments, q.unlock_timeout, q.follow_up_lock, q.valid_id,
		       (SELECT COUNT(*) FROM ticket WHERE queue_id = q.id) as ticket_count
		FROM queue q
		LEFT JOIN groups g ON q.group_id = g.id
		LEFT JOIN system_address sa ON q.system_address_id = sa.id
		WHERE q.id = ?
	`), id).Scan(&queue.ID, &queue.Name, &queue.GroupID, &queue.GroupName,
		&queue.SystemAddressID, &queue.SystemAddressEmail, &queue.SystemAddressDisplay,
		&queue.Comments, &queue.UnlockTimeout, &queue.FollowUpLock, &queue.ValidID, &queue.TicketCount)

	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Queue not found"})
		return
	}

	response := gin.H{
		"id":           queue.ID,
		"name":         queue.Name,
		"group_id":     queue.GroupID,
		"valid_id":     queue.ValidID,
		"ticket_count": queue.TicketCount,
	}
	if queue.GroupName.Valid {
		response["group_name"] = queue.GroupName.String
	}
	if queue.SystemAddressID != nil {
		response["system_address_id"] = *queue.SystemAddressID
	}
	if queue.SystemAddressEmail.Valid {
		response["system_address_email"] = queue.SystemAddressEmail.String
	}
	if queue.SystemAddressDisplay.Valid {
		response["system_address_display"] = queue.SystemAddressDisplay.String
	}
	if queue.Comments.Valid {
		response["comments"] = queue.Comments.String
	}
	if queue.UnlockTimeout.Valid {
		response["unlock_timeout"] = queue.UnlockTimeout.Int32
	}
	if queue.FollowUpLock.Valid {
		response["follow_up_lock"] = queue.FollowUpLock.Int32
	}

	c.JSON(http.StatusOK, gin.H{"success": true, "data": response})
}

// HandleAPIQueueStatus handles PUT /api/queues/:id/status (internal UI API,
// outside the /api/v1 Swagger base path).
//
//nolint:dupl // Similar boilerplate to admin_crud_handlers.HandleAdminGroupsAddUser but different logic
func HandleAPIQueueStatus(c *gin.Context) {
	queueID := c.Param("id")
	id, err := strconv.Atoi(queueID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid queue ID"})
		return
	}

	var req struct {
		ValidID int `json:"valid_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}
	// queue.valid_id is a foreign key into the seeded `valid` lookup
	// (1=valid, 2=invalid, 3=invalid-temporarily); 0 and other values
	// violate the FK and would surface as a 500.
	if req.ValidID < 1 || req.ValidID > 3 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid valid_id: must be 1, 2 or 3"})
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database connection failed"})
		return
	}

	var name string
	var prevValid int
	_ = db.QueryRow(database.ConvertPlaceholders(`SELECT name, valid_id FROM queue WHERE id = ?`), id).Scan(&name, &prevValid)

	// Update queue status
	_, err = db.Exec(database.ConvertPlaceholders(`UPDATE queue SET valid_id = ? WHERE id = ?`), req.ValidID, id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update queue status"})
		return
	}

	var from any
	if prevValid != 0 {
		from = prevValid
	}
	recordAdminAccessEvent(c, "admin.queue.status", "queue", audit.ID(int64(id)), name,
		map[string]any{"changes": audit.Changes(map[string]any{"valid_id": from}, map[string]any{"valid_id": req.ValidID})})

	c.JSON(http.StatusOK, gin.H{"success": true, "message": "Queue status updated"})
}

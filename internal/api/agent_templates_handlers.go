package api

import (
	"database/sql"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// TemplateForAgent represents a template available to agents.
type TemplateForAgent struct {
	ID           int    `json:"id"`
	Name         string `json:"name"`
	Text         string `json:"text"`
	ContentType  string `json:"content_type"`
	TemplateType string `json:"template_type"`
}

// GetTemplatesForQueue returns templates available for a specific queue and optional type filter.
func GetTemplatesForQueue(queueID int, templateType string) ([]TemplateForAgent, error) {
	db, err := database.GetDB()
	if err != nil {
		return nil, err
	}

	query := `
		SELECT DISTINCT t.id, t.name, t.text, t.content_type, t.template_type
		FROM standard_template t
		INNER JOIN queue_standard_template qt ON qt.standard_template_id = t.id
		WHERE qt.queue_id = ?
		  AND t.valid_id = 1
	`
	args := []interface{}{queueID}

	if templateType != "" {
		query += " AND t.template_type LIKE ?"
		args = append(args, "%"+templateType+"%")
	}

	query += " ORDER BY t.name ASC"

	rows, err := db.Query(database.ConvertPlaceholders(query), args...)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}
	defer rows.Close()

	var templates []TemplateForAgent
	for rows.Next() {
		var t TemplateForAgent
		var text, contentType, templateType sql.NullString

		err := rows.Scan(&t.ID, &t.Name, &text, &contentType, &templateType)
		if err != nil {
			continue
		}

		t.Text = text.String
		t.ContentType = contentType.String
		t.TemplateType = templateType.String
		templates = append(templates, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating templates: %w", err)
	}

	return templates, nil
}

// SubstituteTemplateVariables replaces template variables with actual values.
// Like OTRS, any unmatched variables are replaced with "-" rather than left as raw tags.
// Handles both raw tags (<OTRS_*>) and HTML-encoded tags (&lt;OTRS_*&gt;).
func SubstituteTemplateVariables(text string, vars map[string]string) string {
	result := text
	for key, value := range vars {
		// Support both <OTRS_*> and <GOATFLOW_*> style variables (raw)
		result = strings.ReplaceAll(result, "<OTRS_"+key+">", value)
		result = strings.ReplaceAll(result, "<GOATFLOW_"+key+">", value)
		// Support HTML-encoded versions (&lt;OTRS_*&gt; and &lt;GOATFLOW_*&gt;)
		result = strings.ReplaceAll(result, "&lt;OTRS_"+key+"&gt;", value)
		result = strings.ReplaceAll(result, "&lt;GOATFLOW_"+key+"&gt;", value)
	}

	// Clean up any remaining unmatched template variables (like OTRS does)
	// OTRS replaces unmatched <OTRS_*> and <GOATFLOW_*> tags with "-"
	// Handle both raw and HTML-encoded versions
	unmatchedPattern := regexp.MustCompile(`(?i)<(?:OTRS|GOATFLOW)_[A-Za-z0-9_]+>`)
	result = unmatchedPattern.ReplaceAllString(result, "-")
	unmatchedEncodedPattern := regexp.MustCompile(`(?i)&lt;(?:OTRS|GOATFLOW)_[A-Za-z0-9_]+&gt;`)
	result = unmatchedEncodedPattern.ReplaceAllString(result, "-")

	return result
}

// GET /agent/api/templates?queue_id=X&type=Answer.
func handleGetAgentTemplates(c *gin.Context) {
	queueIDStr := c.Query("queue_id")
	templateType := c.Query("type")

	if queueIDStr == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "queue_id is required",
		})
		return
	}

	queueID, err := strconv.Atoi(queueIDStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "invalid queue_id",
		})
		return
	}

	templates, err := GetTemplatesForQueue(queueID, templateType)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "failed to fetch templates",
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    templates,
	})
}

// GET /agent/api/templates/:id?ticket_id=X.
func handleGetAgentTemplate(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "invalid template id",
		})
		return
	}

	template, err := GetStandardTemplate(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "failed to fetch template",
		})
		return
	}

	if template == nil || template.ValidID != 1 {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"error":   "template not found",
		})
		return
	}

	// The template must be assigned to at least one queue the caller can read.
	db, dbErr := database.GetDB()
	if dbErr != nil || db == nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "failed to fetch template",
		})
		return
	}
	rows, err := db.Query(database.ConvertPlaceholders(`
		SELECT queue_id FROM queue_standard_template WHERE standard_template_id = ?`), id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "failed to fetch template",
		})
		return
	}
	var queueIDs []int
	for rows.Next() {
		var qid int
		if err := rows.Scan(&qid); err == nil {
			queueIDs = append(queueIDs, qid)
		}
	}
	_ = rows.Err()
	_ = rows.Close()
	if len(queueIDs) == 0 {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"error":   "template not found",
		})
		return
	}
	authz, authzErr := newAgentTicketAuthz(c, db)
	if authzErr != nil {
		c.JSON(http.StatusForbidden, gin.H{
			"success": false,
			"error":   "template not found",
		})
		return
	}
	accessible := false
	for _, qid := range queueIDs {
		if ok, qerr := authz.queue(uint(qid), "ro"); qerr == nil && ok {
			accessible = true
			break
		}
	}
	if !accessible {
		c.JSON(http.StatusForbidden, gin.H{
			"success": false,
			"error":   "template not found",
		})
		return
	}

	// Get ticket context for variable substitution if provided. The ticket's
	// data must not be disclosed (or substituted) without read access.
	ticketIDStr := c.Query("ticket_id")

	if ticketIDStr != "" {
		ticketID, err := strconv.Atoi(ticketIDStr)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{
				"success": false,
				"error":   "invalid ticket_id",
			})
			return
		}
		if !authz.ticketOrAbort(c, ticketID, "ro", "Ticket") {
			return
		}
		vars := GetTicketTemplateVariables(ticketID)
		template.Text = SubstituteTemplateVariables(template.Text, vars)
	}

	// Get template attachments
	attachmentIDs, _ := GetTemplateAttachments(id) //nolint:errcheck // Empty array on error
	attachments := GetAttachmentsByIDs(attachmentIDs)

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data": gin.H{
			"id":           template.ID,
			"name":         template.Name,
			"text":         template.Text,
			"content_type": template.ContentType,
			"attachments":  attachments,
		},
	})
}

// GetTicketTemplateVariables returns template variables for a ticket.
func GetTicketTemplateVariables(ticketID int) map[string]string {
	vars := make(map[string]string)

	db, err := database.GetDB()
	if err != nil {
		return vars
	}

	// Get ticket data
	query := `
		SELECT t.tn, t.title, t.customer_id, t.customer_user_id,
			   q.name as queue_name, u.login as owner_login
		FROM ticket t
		LEFT JOIN queue q ON q.id = t.queue_id
		LEFT JOIN users u ON u.id = t.user_id
		WHERE t.id = ?
	`

	var tn, title, customerID, customerUserID sql.NullString
	var queueName, ownerLogin sql.NullString

	err = db.QueryRow(database.ConvertPlaceholders(query), ticketID).Scan(
		&tn, &title, &customerID, &customerUserID,
		&queueName, &ownerLogin,
	)
	if err != nil {
		return vars
	}

	vars["TICKET_TicketNumber"] = tn.String
	vars["TICKET_Title"] = title.String
	vars["TICKET_CustomerID"] = customerID.String
	vars["TICKET_CustomerUserID"] = customerUserID.String
	vars["TICKET_Queue"] = queueName.String
	vars["TICKET_Owner"] = ownerLogin.String

	// Initialize CUSTOMER_* variables with empty defaults
	vars["CUSTOMER_UserFirstname"] = ""
	vars["CUSTOMER_UserLastname"] = ""
	vars["CUSTOMER_UserFullname"] = ""
	vars["CUSTOMER_UserEmail"] = ""

	// Get customer user data if available
	// Note: customer_user_id can be either the login OR the email address
	if customerUserID.String != "" {
		cuQuery := `
			SELECT first_name, last_name, email
			FROM customer_user
			WHERE login = ? OR email = ?
			LIMIT 1
		`
		var firstName, lastName, email sql.NullString
		err = db.QueryRow(database.ConvertPlaceholders(cuQuery), customerUserID.String, customerUserID.String).Scan(
			&firstName, &lastName, &email,
		)
		if err == nil {
			vars["CUSTOMER_UserFirstname"] = firstName.String
			vars["CUSTOMER_UserLastname"] = lastName.String
			vars["CUSTOMER_UserFullname"] = strings.TrimSpace(firstName.String + " " + lastName.String)
			vars["CUSTOMER_UserEmail"] = email.String
		}
	}

	// Get current user (agent) data from context
	vars["CURRENT_UserFirstname"] = ""
	vars["CURRENT_UserLastname"] = ""
	vars["CURRENT_UserFullname"] = ""

	return vars
}

// AttachmentInfo represents minimal attachment info for agent API.
type AttachmentInfo struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	ContentSize int64  `json:"content_size"`
}

// GetAttachmentsByIDs returns attachment details for given IDs.
func GetAttachmentsByIDs(ids []int) []AttachmentInfo {
	if len(ids) == 0 {
		return []AttachmentInfo{}
	}

	db, err := database.GetDB()
	if err != nil {
		return []AttachmentInfo{}
	}

	result := []AttachmentInfo{}
	for _, id := range ids {
		var a AttachmentInfo
		err := db.QueryRow(database.ConvertPlaceholders(`
			SELECT id, name, filename, content_type, LENGTH(content) as content_size
			FROM standard_attachment
			WHERE id = ? AND valid_id = 1
		`), id).Scan(&a.ID, &a.Name, &a.Filename, &a.ContentType, &a.ContentSize)
		if err == nil {
			result = append(result, a)
		}
	}

	return result
}

// Package api provides HTTP handlers for the GoatFlow application.
package api

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/flosch/pongo2/v6"
	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/database"
)

const maxStandardAttachmentBytes = 10 << 20 // 10 MiB

var errAttachmentTooLarge = errors.New("attachment exceeds 10 MiB limit")

// jsonError sends a JSON error response.
func jsonError(c *gin.Context, status int, message string) {
	c.JSON(status, gin.H{"success": false, "error": message})
}

// sanitizeAttachmentFilename strips directory components (POSIX and Windows)
// and control bytes from a client-supplied upload filename.
func sanitizeAttachmentFilename(raw string) string {
	name := strings.ReplaceAll(raw, "\\", "/")
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(name))
	if name == "" || name == "." || name == ".." {
		return "attachment"
	}
	return name
}

func isValidStandardValidID(id int) bool {
	return id >= 1 && id <= 3
}

// readFormFile reads a file from the multipart form, enforcing the size cap.
func readFormFile(c *gin.Context, fieldName string) ([]byte, *multipart.FileHeader, error) {
	file, header, err := c.Request.FormFile(fieldName)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()

	content, err := io.ReadAll(io.LimitReader(file, maxStandardAttachmentBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if len(content) > maxStandardAttachmentBytes {
		return nil, nil, errAttachmentTooLarge
	}
	return content, header, nil
}

// StandardAttachment represents a standard attachment in OTRS.
type StandardAttachment struct {
	ID                   int       `json:"id"`
	Name                 string    `json:"name"`
	Filename             string    `json:"filename"`
	ContentType          string    `json:"content_type"`
	Content              []byte    `json:"-"` // Don't send raw content in JSON
	ContentSize          int64     `json:"content_size"`
	ContentSizeFormatted string    `json:"content_size_formatted"`
	Comments             *string   `json:"comments"`
	ValidID              int       `json:"valid_id"`
	CreateTime           time.Time `json:"create_time"`
	CreateBy             int       `json:"create_by"`
	ChangeTime           time.Time `json:"change_time"`
	ChangeBy             int       `json:"change_by"`
}

// handleAdminAttachment displays the admin attachment management page.
func handleAdminAttachment(c *gin.Context) {
	db, err := database.GetDB()
	if err != nil {
		c.String(http.StatusInternalServerError, "Database connection failed")
		return
	}

	// Get search and filter parameters
	searchQuery := c.Query("search")
	validFilter := c.DefaultQuery("valid", "all")

	// Build query
	query := `
		SELECT 
			id, name, filename, content_type, 
			LENGTH(content) as content_size, comments, valid_id,
			create_time, create_by, change_time, change_by
		FROM standard_attachment
		WHERE 1=1
	`

	var args []interface{}

	if searchQuery != "" {
		query += " AND (LOWER(name) LIKE ? OR LOWER(filename) LIKE ? OR LOWER(comments) LIKE ?)"
		searchPattern := "%" + strings.ToLower(searchQuery) + "%"
		args = append(args, searchPattern, searchPattern, searchPattern)
	}

	if validFilter != "all" {
		if validFilter == "valid" {
			query += " AND valid_id = ?"
			args = append(args, 1)
		} else if validFilter == "invalid" {
			query += " AND valid_id = ?"
			args = append(args, 2)
		}
	}

	query += " ORDER BY name ASC"

	rows, err := db.Query(database.ConvertPlaceholders(query), args...)
	if err != nil {
		c.String(http.StatusInternalServerError, "Failed to fetch attachments")
		return
	}
	defer rows.Close()

	var attachments []StandardAttachment
	for rows.Next() {
		var a StandardAttachment
		var comments sql.NullString

		err := rows.Scan(
			&a.ID, &a.Name, &a.Filename, &a.ContentType,
			&a.ContentSize, &comments, &a.ValidID,
			&a.CreateTime, &a.CreateBy, &a.ChangeTime, &a.ChangeBy,
		)
		if err != nil {
			continue
		}

		if comments.Valid {
			a.Comments = &comments.String
		}

		a.ContentSizeFormatted = formatFileSize(a.ContentSize)
		attachments = append(attachments, a)
	}
	if err := rows.Err(); err != nil {
		c.String(http.StatusInternalServerError, "Error iterating attachments")
		return
	}

	// Valid options for the form dropdown
	validOptions := []map[string]interface{}{
		{"ID": 1, "Name": "valid"},
		{"ID": 2, "Name": "invalid"},
		{"ID": 3, "Name": "invalid-temporarily"},
	}

	// Render the template
	renderer := getPongo2Renderer()
	if renderer == nil {
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.String(http.StatusOK, "<h1>Standard Attachment Management</h1>")
		return
	}
	renderer.HTML(c, http.StatusOK, "pages/admin/attachment.pongo2", pongo2.Context{
		"Title":        "Standard Attachment Management",
		"Attachments":  attachments,
		"SearchQuery":  searchQuery,
		"ValidFilter":  validFilter,
		"ValidOptions": validOptions,
		"User":         getUserMapForTemplate(c),
		"ActivePage":   "admin",
	})
}

// handleAdminAttachmentCreate creates a new standard attachment.
func handleAdminAttachmentCreate(c *gin.Context) {
	if err := c.Request.ParseMultipartForm(maxStandardAttachmentBytes); err != nil {
		jsonError(c, http.StatusBadRequest, "Failed to parse form")
		return
	}

	name := strings.TrimSpace(c.PostForm("name"))
	comments := c.PostForm("comments")
	validIDStr := strings.TrimSpace(c.PostForm("valid_id"))

	validID := 1
	if validIDStr != "" {
		parsed, err := strconv.Atoi(validIDStr)
		if err != nil || !isValidStandardValidID(parsed) {
			jsonError(c, http.StatusBadRequest, "Invalid valid_id")
			return
		}
		validID = parsed
	}

	if name == "" {
		jsonError(c, http.StatusBadRequest, "Name is required")
		return
	}

	content, header, err := readFormFile(c, "file")
	if err != nil {
		if errors.Is(err, errAttachmentTooLarge) {
			jsonError(c, http.StatusRequestEntityTooLarge, err.Error())
			return
		}
		jsonError(c, http.StatusBadRequest, "File is required")
		return
	}

	actorID, ok := auditUserID(c)
	if !ok {
		return
	}

	db, err := database.GetDB()
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Database connection failed")
		return
	}

	var exists bool
	dupeQuery := database.ConvertPlaceholders(
		"SELECT EXISTS(SELECT 1 FROM standard_attachment WHERE name = ?)")
	if err = db.QueryRow(dupeQuery, name).Scan(&exists); err != nil {
		jsonError(c, http.StatusInternalServerError, "Failed to check for duplicate")
		return
	}
	if exists {
		jsonError(c, http.StatusBadRequest, "Attachment with this name already exists")
		return
	}

	var commentsPtr *string
	if comments != "" {
		commentsPtr = &comments
	}

	filename := sanitizeAttachmentFilename(header.Filename)
	contentType := strings.TrimSpace(header.Header.Get("Content-Type"))
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	id, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO standard_attachment
			(name, filename, content_type, content, comments, valid_id,
			 create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP, ?, CURRENT_TIMESTAMP, ?)
		RETURNING id
	`), name, filename, contentType, content, commentsPtr, validID, actorID, actorID)
	if err != nil {
		log.Printf("create standard attachment %q: %v", name, err)
		jsonError(c, http.StatusInternalServerError, "Failed to create attachment")
		return
	}

	c.Header("HX-Trigger", "attachmentCreated")
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Attachment created successfully",
		"data":    gin.H{"id": id, "name": name, "filename": filename},
	})
}

// handleAdminAttachmentUpdate updates an existing standard attachment.
func handleAdminAttachmentUpdate(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonError(c, http.StatusBadRequest, "Invalid attachment ID")
		return
	}

	_ = c.Request.ParseMultipartForm(maxStandardAttachmentBytes) //nolint:errcheck // file is optional

	actorID, ok := auditUserID(c)
	if !ok {
		return
	}

	db, err := database.GetDB()
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Database connection failed")
		return
	}

	updates := []string{"change_time = CURRENT_TIMESTAMP", "change_by = ?"}
	args := []interface{}{actorID}

	if rawName, hasName := c.GetPostForm("name"); hasName {
		name := strings.TrimSpace(rawName)
		if name == "" {
			jsonError(c, http.StatusBadRequest, "Name cannot be empty")
			return
		}
		var exists bool
		dupeQuery := database.ConvertPlaceholders(
			"SELECT EXISTS(SELECT 1 FROM standard_attachment WHERE name = ? AND id != ?)")
		if err := db.QueryRow(dupeQuery, name, id).Scan(&exists); err != nil {
			jsonError(c, http.StatusInternalServerError, "Failed to check for duplicate")
			return
		}
		if exists {
			jsonError(c, http.StatusBadRequest, "Attachment with this name already exists")
			return
		}
		updates = append(updates, "name = ?")
		args = append(args, name)
	}

	if comments := c.PostForm("comments"); comments != "" {
		updates = append(updates, "comments = ?")
		args = append(args, comments)
	} else if c.PostForm("clear_comments") == "1" {
		updates = append(updates, "comments = ?")
		args = append(args, nil)
	}

	if validIDStr := strings.TrimSpace(c.PostForm("valid_id")); validIDStr != "" {
		parsedValidID, err := strconv.Atoi(validIDStr)
		if err != nil || !isValidStandardValidID(parsedValidID) {
			jsonError(c, http.StatusBadRequest, "Invalid valid_id")
			return
		}
		updates = append(updates, "valid_id = ?")
		args = append(args, parsedValidID)
	}

	if content, header, err := readFormFile(c, "file"); err == nil {
		filename := sanitizeAttachmentFilename(header.Filename)
		contentType := strings.TrimSpace(header.Header.Get("Content-Type"))
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		updates = append(updates, "filename = ?")
		args = append(args, filename)
		updates = append(updates, "content_type = ?")
		args = append(args, contentType)
		updates = append(updates, "content = ?")
		args = append(args, content)
	} else if errors.Is(err, errAttachmentTooLarge) {
		jsonError(c, http.StatusRequestEntityTooLarge, err.Error())
		return
	} else if !errors.Is(err, http.ErrMissingFile) && !errors.Is(err, http.ErrNotMultipart) {
		jsonError(c, http.StatusBadRequest, "Failed to read file")
		return
	}

	args = append(args, id)
	query := fmt.Sprintf(
		"UPDATE standard_attachment SET %s WHERE id = ?",
		strings.Join(updates, ", ")) //nolint:gk-sql-sprintf // hardcoded column fragments; user values bound via ?

	result, err := db.Exec(database.ConvertPlaceholders(query), args...)
	if err != nil {
		log.Printf("update standard attachment %d: %v", id, err)
		jsonError(c, http.StatusInternalServerError, "Failed to update attachment")
		return
	}

	if rowsAffected, err := result.RowsAffected(); err != nil || rowsAffected == 0 {
		jsonError(c, http.StatusNotFound, "Attachment not found")
		return
	}

	c.Header("HX-Trigger", "attachmentUpdated")
	c.JSON(http.StatusOK, gin.H{"success": true, "message": "Attachment updated successfully"})
}

// handleAdminAttachmentDelete soft deletes an attachment (sets valid_id = 2).
func handleAdminAttachmentDelete(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Invalid attachment ID",
		})
		return
	}

	actorID, ok := auditUserID(c)
	if !ok {
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Database connection failed",
		})
		return
	}

	// Soft delete by setting valid_id = 2
	result, err := db.Exec(database.ConvertPlaceholders(`
		UPDATE standard_attachment
		SET valid_id = 2, change_time = CURRENT_TIMESTAMP, change_by = ?
		WHERE id = ?
	`), actorID, id)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Failed to delete attachment",
		})
		return
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil || rowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"error":   "Attachment not found",
		})
		return
	}

	c.Header("HX-Trigger", "attachmentDeleted")
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Attachment deleted successfully",
	})
}

// handleAdminAttachmentDownload downloads an attachment.
func handleAdminAttachmentDownload(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		c.String(http.StatusBadRequest, "Invalid attachment ID")
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.String(http.StatusInternalServerError, "Database connection failed")
		return
	}

	var filename, contentType string
	var content []byte

	err = db.QueryRow(database.ConvertPlaceholders(`
		SELECT filename, content_type, content 
		FROM standard_attachment 
		WHERE id = ?
	`), id).Scan(&filename, &contentType, &content)

	if err == sql.ErrNoRows {
		c.String(http.StatusNotFound, "Attachment not found")
		return
	}
	if err != nil {
		c.String(http.StatusInternalServerError, "Failed to fetch attachment")
		return
	}

	// Set headers for file download: sanitised disposition (a filename
	// containing a quote must not break out of the header value) and
	// nosniff, like the preview handler.
	c.Header("Content-Type", contentType)
	c.Header("Content-Disposition", contentDisposition("attachment", filename))
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Length", strconv.Itoa(len(content)))

	// Send the file content
	c.Data(http.StatusOK, contentType, content)
}

// handleAdminAttachmentPreview serves an attachment inline for preview.
func handleAdminAttachmentPreview(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		c.String(http.StatusBadRequest, "Invalid attachment ID")
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.String(http.StatusInternalServerError, "Database connection failed")
		return
	}

	var filename, contentType string
	var content []byte

	err = db.QueryRow(database.ConvertPlaceholders(`
		SELECT filename, content_type, content 
		FROM standard_attachment 
		WHERE id = ?
	`), id).Scan(&filename, &contentType, &content)

	if err == sql.ErrNoRows {
		c.String(http.StatusNotFound, "Attachment not found")
		return
	}
	if err != nil {
		c.String(http.StatusInternalServerError, "Failed to fetch attachment")
		return
	}

	// Set safe headers for preview: only allowlisted non-script types (PDF,
	// raster images) render inline; HTML/SVG/active types are forced to download.
	disposition := "attachment"
	if inlineSafe(contentType) {
		disposition = "inline"
	} else {
		contentType = "application/octet-stream"
	}
	c.Header("Content-Type", contentType)
	c.Header("Content-Disposition", contentDisposition(disposition, filename))
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "default-src 'none'; script-src 'none'; sandbox")
	c.Header("Content-Length", strconv.Itoa(len(content)))
	c.Header("Cache-Control", "private, max-age=3600")

	// Send the file content
	c.Data(http.StatusOK, contentType, content)
}

// handleAdminAttachmentToggle toggles the validity of an attachment.
func handleAdminAttachmentToggle(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Invalid attachment ID",
		})
		return
	}

	var input struct {
		ValidID int `json:"valid_id"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Invalid input",
		})
		return
	}
	if !isValidStandardValidID(input.ValidID) {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Invalid valid_id",
		})
		return
	}

	actorID, ok := auditUserID(c)
	if !ok {
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Database connection failed",
		})
		return
	}

	result, err := db.Exec(database.ConvertPlaceholders(`
		UPDATE standard_attachment
		SET valid_id = ?, change_time = CURRENT_TIMESTAMP, change_by = ?
		WHERE id = ?
	`), input.ValidID, actorID, id)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Failed to update attachment status",
		})
		return
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil || rowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"error":   "Attachment not found",
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Attachment status updated successfully",
	})
}

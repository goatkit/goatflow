package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/flosch/pongo2/v6"
	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/routing"
	"github.com/goatkit/goatflow/internal/process"
	"github.com/goatkit/goatflow/internal/services"
)

const maxProcessImportBytes = 2 << 20 // 2 MiB limit for YAML/JSON uploads

func init() {
	routing.RegisterHandler("handleAdminProcesses", handleAdminProcesses)
	routing.RegisterHandler("handleAdminProcessImportPage", handleAdminProcessImportPage)
	routing.RegisterHandler("handleAdminProcessImport", handleAdminProcessImport)
	routing.RegisterHandler("handleAdminProcessDelete", handleAdminProcessDelete)
	routing.RegisterHandler("handleAdminProcessPipelineBoard", handleAdminProcessPipelineBoard)
	routing.RegisterHandler("handleAdminProcessSLAPage", handleAdminProcessSLAPage)
	routing.RegisterHandler("handleAdminProcessSLASave", handleAdminProcessSLASave)
	routing.RegisterHandler("handleAdminProcessTemplatesPage", handleAdminProcessTemplatesPage)
	routing.RegisterHandler("handleAdminProcessTemplateSave", handleAdminProcessTemplateSave)
	routing.RegisterHandler("handleAdminProcessTemplateDelete", handleAdminProcessTemplateDelete)
	routing.RegisterHandler("handleAgentTicketProcessStart", handleAgentTicketProcessStart)
	routing.RegisterHandler("handleAgentTicketProcessStep", handleAgentTicketProcessStep)
	routing.RegisterHandler("handleAgentTicketProcessEvaluate", handleAgentTicketProcessEvaluate)
	routing.RegisterHandler("handleAgentInstantiateProcessTemplate", handleAgentInstantiateProcessTemplate)
	routing.RegisterHandler("handleAgentTicketProcessDialogGet", handleAgentTicketProcessDialogGet)
	routing.RegisterHandler("handleAgentTicketProcessDialogSubmit", handleAgentTicketProcessDialogSubmit)
	routing.RegisterHandler("handleCustomerTicketProcessDialogGet", handleCustomerTicketProcessDialogGet)
	routing.RegisterHandler("handleCustomerTicketProcessDialogSubmit", handleCustomerTicketProcessDialogSubmit)
	routing.RegisterHandler("HandleAPIListProcesses", HandleAPIListProcesses)
	routing.RegisterHandler("HandleAPIGetProcess", HandleAPIGetProcess)
	routing.RegisterHandler("HandleAPIImportProcess", HandleAPIImportProcess)
	routing.RegisterHandler("HandleAPIDeleteProcess", HandleAPIDeleteProcess)
	routing.RegisterHandler("HandleAPICreatePipeline", HandleAPICreatePipeline)
	routing.RegisterHandler("HandleAPIGetProcessPipeline", HandleAPIGetProcessPipeline)
	routing.RegisterHandler("HandleAPIGetProcessSLAs", HandleAPIGetProcessSLAs)
	routing.RegisterHandler("HandleAPIUpdateProcessSLAs", HandleAPIUpdateProcessSLAs)
	routing.RegisterHandler("HandleAPIListProcessTemplates", HandleAPIListProcessTemplates)
	routing.RegisterHandler("HandleAPICreateProcessTemplate", HandleAPICreateProcessTemplate)
	routing.RegisterHandler("HandleAPIGetProcessTemplate", HandleAPIGetProcessTemplate)
	routing.RegisterHandler("HandleAPIUpdateProcessTemplate", HandleAPIUpdateProcessTemplate)
	routing.RegisterHandler("HandleAPIDeleteProcessTemplate", HandleAPIDeleteProcessTemplate)
	routing.RegisterHandler("HandleAPIInstantiateProcessTemplate", HandleAPIInstantiateProcessTemplate)
	routing.RegisterHandler("HandleAPIGetTicketProcess", HandleAPIGetTicketProcess)
	routing.RegisterHandler("HandleAPIStartTicketProcess", HandleAPIStartTicketProcess)
	routing.RegisterHandler("HandleAPIStepTicketProcess", HandleAPIStepTicketProcess)
	routing.RegisterHandler("HandleAPIEvaluateTicketProcess", HandleAPIEvaluateTicketProcess)
	routing.RegisterHandler("HandleAPIGetTicketPipelineProgress", HandleAPIGetTicketPipelineProgress)
	routing.RegisterHandler("HandleAPIGetTicketProcessDialog", HandleAPIGetTicketProcessDialog)
	routing.RegisterHandler("HandleAPISubmitTicketProcessDialog", HandleAPISubmitTicketProcessDialog)
}

func getProcessService() (*process.Service, error) {
	db, err := database.GetDB()
	if err != nil {
		return nil, err
	}
	return process.NewService(db), nil
}

func processErrorStatus(err error) int {
	switch {
	case errors.Is(err, process.ErrProcessNotFound),
		errors.Is(err, process.ErrTicketNotFound),
		errors.Is(err, process.ErrDialogNotFound),
		errors.Is(err, process.ErrTemplateNotFound):
		return http.StatusNotFound
	case errors.Is(err, process.ErrDialogForbidden):
		return http.StatusForbidden
	case errors.Is(err, process.ErrDialogValidation):
		return http.StatusUnprocessableEntity
	case errors.Is(err, process.ErrInvalidProcessExport), errors.Is(err, process.ErrInvalidTransition):
		return http.StatusBadRequest
	case errors.Is(err, process.ErrProcessExists),
		errors.Is(err, process.ErrTemplateExists),
		errors.Is(err, process.ErrProcessNotActive),
		errors.Is(err, process.ErrProcessInactive),
		errors.Is(err, process.ErrTicketAlreadyInProcess),
		errors.Is(err, process.ErrTicketNotInProcess),
		errors.Is(err, process.ErrTransitionConditionNotMet):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

func respondProcessError(c *gin.Context, err error) {
	status := processErrorStatus(err)
	var valErr *process.DialogValidationError
	if errors.As(err, &valErr) {
		c.JSON(status, gin.H{
			"success":      false,
			"error":        valErr.Error(),
			"field_errors": valErr.FieldErrors,
		})
		return
	}
	c.JSON(status, gin.H{"success": false, "error": err.Error()})
}

func boolParamTrue(val string) bool {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// handleAdminProcesses renders the admin process list page.
func handleAdminProcesses(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		sendErrorResponse(c, http.StatusInternalServerError, "Database connection failed")
		return
	}

	processes, err := svc.ListProcesses(c.Request.Context(), false)
	if err != nil {
		log.Printf("handleAdminProcesses: list failed: %v", err)
		sendErrorResponse(c, http.StatusInternalServerError, "Failed to load processes")
		return
	}

	getPongo2Renderer().HTML(c, http.StatusOK, "pages/admin/processes.pongo2", pongo2.Context{
		"Processes":  processes,
		"User":       getUserMapForTemplate(c),
		"ActivePage": "admin",
	})
}

// handleAdminProcessImportPage renders the OTRS process YAML import page.
func handleAdminProcessImportPage(c *gin.Context) {
	getPongo2Renderer().HTML(c, http.StatusOK, "pages/admin/process_import.pongo2", pongo2.Context{
		"User":       getUserMapForTemplate(c),
		"ActivePage": "admin",
	})
}

func readProcessImportPayloadFromRequest(c *gin.Context) ([]byte, process.ImportOptions, error) {
	userID := GetUserIDFromCtx(c, 1)
	opts := process.ImportOptions{
		Overwrite: boolParamTrue(c.Query("overwrite")),
		DryRun:    boolParamTrue(c.Query("dry_run")),
		UserID:    userID,
	}

	contentType := strings.ToLower(c.ContentType())
	if strings.Contains(contentType, "application/json") {
		var body struct {
			YAML      string `json:"yaml"`
			Overwrite *bool  `json:"overwrite,omitempty"`
			DryRun    *bool  `json:"dry_run,omitempty"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			return nil, opts, err
		}
		if body.Overwrite != nil {
			opts.Overwrite = *body.Overwrite
		}
		if body.DryRun != nil {
			opts.DryRun = *body.DryRun
		}
		return []byte(body.YAML), opts, nil
	}

	if strings.Contains(contentType, "application/x-yaml") || strings.Contains(contentType, "text/yaml") || strings.Contains(contentType, "text/plain") {
		raw, err := io.ReadAll(io.LimitReader(c.Request.Body, maxProcessImportBytes+1))
		if err != nil {
			return nil, opts, err
		}
		if len(raw) > maxProcessImportBytes {
			return nil, opts, errors.New("import payload exceeds 2 MiB limit")
		}
		return raw, opts, nil
	}

	// Multipart form or URL-encoded form upload.
	if val := c.PostForm("overwrite"); val != "" {
		opts.Overwrite = boolParamTrue(val)
	}
	if val := c.PostForm("dry_run"); val != "" {
		opts.DryRun = boolParamTrue(val)
	} else if action := strings.ToLower(strings.TrimSpace(c.PostForm("action"))); action == "dry_run" {
		opts.DryRun = true
	}

	for _, fieldName := range []string{"yaml_file", "file"} {
		fh, err := c.FormFile(fieldName)
		if err == nil && fh != nil {
			f, openErr := fh.Open()
			if openErr != nil {
				return nil, opts, openErr
			}
			defer f.Close()
			raw, readErr := io.ReadAll(io.LimitReader(f, maxProcessImportBytes+1))
			if readErr != nil {
				return nil, opts, readErr
			}
			if len(raw) > maxProcessImportBytes {
				return nil, opts, errors.New("uploaded YAML file exceeds 2 MiB limit")
			}
			if len(strings.TrimSpace(string(raw))) > 0 {
				return raw, opts, nil
			}
		}
	}

	if yamlText := c.PostForm("yaml_content"); strings.TrimSpace(yamlText) != "" {
		return []byte(yamlText), opts, nil
	}

	return nil, opts, errors.New("YAML file or yaml_content is required")
}

// handleAdminProcessImport processes an OTRS YAML upload or pasted YAML form submission.
func handleAdminProcessImport(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		sendErrorResponse(c, http.StatusInternalServerError, "Database connection failed")
		return
	}

	payload, opts, err := readProcessImportPayloadFromRequest(c)
	if err != nil {
		if wantsJSONResponse(c) {
			c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
			return
		}
		getPongo2Renderer().HTML(c, http.StatusBadRequest, "pages/admin/process_import.pongo2", pongo2.Context{
			"Error":      err.Error(),
			"Overwrite":  opts.Overwrite,
			"DryRun":     opts.DryRun,
			"User":       getUserMapForTemplate(c),
			"ActivePage": "admin",
		})
		return
	}

	res, err := svc.ImportYAML(c.Request.Context(), payload, opts)
	if err != nil {
		status := processErrorStatus(err)
		if wantsJSONResponse(c) {
			c.JSON(status, gin.H{"success": false, "error": err.Error()})
			return
		}
		getPongo2Renderer().HTML(c, status, "pages/admin/process_import.pongo2", pongo2.Context{
			"Error":       err.Error(),
			"YAMLContent": string(payload),
			"Overwrite":   opts.Overwrite,
			"DryRun":      opts.DryRun,
			"User":        getUserMapForTemplate(c),
			"ActivePage":  "admin",
		})
		return
	}

	if wantsJSONResponse(c) {
		c.JSON(http.StatusOK, gin.H{"success": true, "result": res})
		return
	}

	getPongo2Renderer().HTML(c, http.StatusOK, "pages/admin/process_import.pongo2", pongo2.Context{
		"Result":      res,
		"YAMLContent": string(payload),
		"Overwrite":   opts.Overwrite,
		"DryRun":      opts.DryRun,
		"User":        getUserMapForTemplate(c),
		"ActivePage":  "admin",
	})
}

// handleAdminProcessDelete deletes a process definition from the admin UI.
func handleAdminProcessDelete(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}

	entityID := c.Param("entity_id")
	if err := svc.DeleteProcess(c.Request.Context(), entityID); err != nil {
		c.JSON(processErrorStatus(err), gin.H{"success": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "entity_id": entityID})
}

func bindProcessEntityIDParam(c *gin.Context) string {
	var body struct {
		ProcessEntityID string `json:"process_entity_id"`
	}
	if strings.Contains(strings.ToLower(c.ContentType()), "application/json") {
		if err := c.ShouldBindJSON(&body); err == nil {
			return strings.TrimSpace(body.ProcessEntityID)
		}
	}
	return strings.TrimSpace(c.PostForm("process_entity_id"))
}

func bindTransitionEntityIDParam(c *gin.Context) string {
	var body struct {
		TransitionEntityID string `json:"transition_entity_id"`
	}
	if strings.Contains(strings.ToLower(c.ContentType()), "application/json") {
		if err := c.ShouldBindJSON(&body); err == nil {
			return strings.TrimSpace(body.TransitionEntityID)
		}
	}
	return strings.TrimSpace(c.PostForm("transition_entity_id"))
}

func resolveProcessTicketAndService(c *gin.Context) (*process.Service, int, bool) {
	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return nil, 0, false
	}
	ticketID, err := resolveTicketID(c.Request.Context(), db, c.Param("id"))
	if errors.Is(err, errTicketNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"success": false, "error": "Ticket not found"})
		return nil, 0, false
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Failed to resolve ticket"})
		return nil, 0, false
	}
	return process.NewService(db), ticketID, true
}

// handleAgentTicketProcessStart starts a process on an existing ticket from the agent ticket view.
func handleAgentTicketProcessStart(c *gin.Context) {
	svc, ticketID, ok := resolveProcessTicketAndService(c)
	if !ok {
		return
	}
	processEntityID := bindProcessEntityIDParam(c)
	if processEntityID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "process_entity_id is required"})
		return
	}

	status, err := svc.StartProcess(c.Request.Context(), ticketID, processEntityID, GetUserIDFromCtx(c, 1))
	if err != nil {
		c.JSON(processErrorStatus(err), gin.H{"success": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "process": status})
}

// handleAgentTicketProcessStep advances a ticket along a transition from the agent ticket view.
func handleAgentTicketProcessStep(c *gin.Context) {
	svc, ticketID, ok := resolveProcessTicketAndService(c)
	if !ok {
		return
	}
	transitionEntityID := bindTransitionEntityIDParam(c)
	if transitionEntityID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "transition_entity_id is required"})
		return
	}

	status, err := svc.StepProcess(c.Request.Context(), ticketID, transitionEntityID, GetUserIDFromCtx(c, 1))
	if err != nil {
		c.JSON(processErrorStatus(err), gin.H{"success": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "process": status})
}

// HandleAPIListProcesses handles GET /api/v1/processes.
func HandleAPIListProcesses(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}

	stateFilter := strings.ToUpper(strings.TrimSpace(c.Query("state")))
	activeOnly := boolParamTrue(c.Query("active_only")) || stateFilter == process.StateActive
	processes, err := svc.ListProcesses(c.Request.Context(), activeOnly)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": err.Error()})
		return
	}
	if stateFilter != "" && stateFilter != process.StateActive {
		filtered := make([]process.ProcessSummary, 0, len(processes))
		for _, p := range processes {
			if strings.EqualFold(p.StateEntityID, stateFilter) {
				filtered = append(filtered, p)
			}
		}
		processes = filtered
	}
	if processes == nil {
		processes = []process.ProcessSummary{}
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": processes})
}

// HandleAPIGetProcess handles GET /api/v1/processes/:entity_id.
func HandleAPIGetProcess(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}

	def, err := svc.LoadProcess(c.Request.Context(), c.Param("entity_id"))
	if err != nil {
		c.JSON(processErrorStatus(err), gin.H{"success": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": def})
}

// HandleAPIImportProcess handles POST /api/v1/processes/import.
func HandleAPIImportProcess(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}

	payload, opts, err := readProcessImportPayloadFromRequest(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return
	}

	res, err := svc.ImportYAML(c.Request.Context(), payload, opts)
	if err != nil {
		c.JSON(processErrorStatus(err), gin.H{"success": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": res})
}

// HandleAPIDeleteProcess handles DELETE /api/v1/processes/:entity_id.
func HandleAPIDeleteProcess(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}

	entityID := c.Param("entity_id")
	if err := svc.DeleteProcess(c.Request.Context(), entityID); err != nil {
		c.JSON(processErrorStatus(err), gin.H{"success": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "entity_id": entityID})
}

// HandleAPIGetTicketProcess handles GET /api/v1/tickets/:id/process.
func HandleAPIGetTicketProcess(c *gin.Context) {
	svc, ticketID, ok := resolveProcessTicketAndService(c)
	if !ok {
		return
	}

	status, err := svc.GetTicketProcess(c.Request.Context(), ticketID)
	if err != nil {
		c.JSON(processErrorStatus(err), gin.H{"success": false, "error": err.Error()})
		return
	}
	if status == nil {
		c.JSON(http.StatusOK, gin.H{"success": true, "enrolled": false, "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "enrolled": true, "data": status})
}

// HandleAPIStartTicketProcess handles POST /api/v1/tickets/:id/process/start.
func HandleAPIStartTicketProcess(c *gin.Context) {
	svc, ticketID, ok := resolveProcessTicketAndService(c)
	if !ok {
		return
	}
	processEntityID := bindProcessEntityIDParam(c)
	if processEntityID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "process_entity_id is required"})
		return
	}

	status, err := svc.StartProcess(c.Request.Context(), ticketID, processEntityID, GetUserIDFromCtx(c, 1))
	if err != nil {
		c.JSON(processErrorStatus(err), gin.H{"success": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": status})
}

// HandleAPIStepTicketProcess handles POST /api/v1/tickets/:id/process/step.
func HandleAPIStepTicketProcess(c *gin.Context) {
	svc, ticketID, ok := resolveProcessTicketAndService(c)
	if !ok {
		return
	}
	transitionEntityID := bindTransitionEntityIDParam(c)
	if transitionEntityID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "transition_entity_id is required"})
		return
	}

	status, err := svc.StepProcess(c.Request.Context(), ticketID, transitionEntityID, GetUserIDFromCtx(c, 1))
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": status})
}

type dialogSubmitPayload struct {
	Values             map[string]any `json:"values"`
	TransitionEntityID string         `json:"transition_entity_id"`
	Advance            *bool          `json:"advance,omitempty"`
}

func bindDialogSubmitPayload(c *gin.Context) (dialogSubmitPayload, error) {
	var out dialogSubmitPayload
	if strings.Contains(strings.ToLower(c.ContentType()), "application/json") {
		if err := c.ShouldBindJSON(&out); err != nil {
			return out, err
		}
		if out.Values == nil {
			out.Values = make(map[string]any)
		}
		return out, nil
	}

	if err := c.Request.ParseForm(); err != nil {
		return out, err
	}
	out.Values = make(map[string]any)
	for key, vals := range c.Request.PostForm {
		switch key {
		case "transition_entity_id":
			if len(vals) > 0 {
				out.TransitionEntityID = strings.TrimSpace(vals[0])
			}
		case "advance":
			if len(vals) > 0 {
				b := boolParamTrue(vals[0])
				out.Advance = &b
			}
		default:
			cleanKey := strings.TrimSuffix(key, "[]")
			if strings.HasSuffix(key, "[]") || len(vals) > 1 {
				out.Values[cleanKey] = vals
			} else if len(vals) == 1 {
				out.Values[cleanKey] = vals[0]
			}
		}
	}
	return out, nil
}

// handleAgentTicketProcessDialogGet handles GET /agent/tickets/:id/process/dialogs/:dialog_id.
func handleAgentTicketProcessDialogGet(c *gin.Context) {
	svc, ticketID, ok := resolveProcessTicketAndService(c)
	if !ok {
		return
	}

	spec, err := svc.GetActivityDialog(c.Request.Context(), ticketID, c.Param("dialog_id"), process.InterfaceAgent)
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "dialog": spec})
}

// handleAgentTicketProcessDialogSubmit handles POST /agent/tickets/:id/process/dialogs/:dialog_id.
func handleAgentTicketProcessDialogSubmit(c *gin.Context) {
	svc, ticketID, ok := resolveProcessTicketAndService(c)
	if !ok {
		return
	}
	payload, err := bindDialogSubmitPayload(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "invalid request body"})
		return
	}

	res, err := svc.SubmitActivityDialog(c.Request.Context(), process.DialogSubmitRequest{
		TicketID:           ticketID,
		DialogEntityID:     c.Param("dialog_id"),
		Interface:          process.InterfaceAgent,
		Values:             payload.Values,
		TransitionEntityID: payload.TransitionEntityID,
		Advance:            payload.Advance,
		ActorUserID:        GetUserIDFromCtx(c, 1),
	})
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "result": res})
}

// HandleAPIGetTicketProcessDialog handles GET /api/v1/tickets/:id/process/dialogs/:dialog_id.
func HandleAPIGetTicketProcessDialog(c *gin.Context) {
	svc, ticketID, ok := resolveProcessTicketAndService(c)
	if !ok {
		return
	}

	spec, err := svc.GetActivityDialog(c.Request.Context(), ticketID, c.Param("dialog_id"), process.InterfaceAgent)
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": spec})
}

// HandleAPISubmitTicketProcessDialog handles POST /api/v1/tickets/:id/process/dialogs/:dialog_id.
func HandleAPISubmitTicketProcessDialog(c *gin.Context) {
	svc, ticketID, ok := resolveProcessTicketAndService(c)
	if !ok {
		return
	}
	payload, err := bindDialogSubmitPayload(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "invalid request body"})
		return
	}

	res, err := svc.SubmitActivityDialog(c.Request.Context(), process.DialogSubmitRequest{
		TicketID:           ticketID,
		DialogEntityID:     c.Param("dialog_id"),
		Interface:          process.InterfaceAgent,
		Values:             payload.Values,
		TransitionEntityID: payload.TransitionEntityID,
		Advance:            payload.Advance,
		ActorUserID:        GetUserIDFromCtx(c, 1),
	})
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": res})
}

func resolveCustomerProcessTicket(c *gin.Context) (*process.Service, int, string, string, bool) {
	if !requireCustomerAuth(c) {
		return nil, 0, "", "", false
	}
	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return nil, 0, "", "", false
	}
	ticketID, err := resolveTicketID(c.Request.Context(), db, c.Param("id"))
	if errors.Is(err, errTicketNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"success": false, "error": "Ticket not found"})
		return nil, 0, "", "", false
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Failed to resolve ticket"})
		return nil, 0, "", "", false
	}

	username := c.GetString("username")
	var exists bool
	if err := db.QueryRowContext(c.Request.Context(), database.ConvertPlaceholders(`
		SELECT EXISTS(SELECT 1 FROM ticket WHERE id = ? AND customer_user_id = ?)
	`), ticketID, username).Scan(&exists); err != nil || !exists {
		c.JSON(http.StatusForbidden, gin.H{"success": false, "error": "Access denied"})
		return nil, 0, "", "", false
	}

	var customerEmail string
	_ = db.QueryRowContext(c.Request.Context(), database.ConvertPlaceholders(`
		SELECT COALESCE(email, '') FROM customer_user WHERE login = ?
	`), username).Scan(&customerEmail)

	return process.NewService(db), ticketID, username, customerEmail, true
}

// handleCustomerTicketProcessDialogGet handles GET /customer/tickets/:id/process/dialogs/:dialog_id.
func handleCustomerTicketProcessDialogGet(c *gin.Context) {
	svc, ticketID, _, _, ok := resolveCustomerProcessTicket(c)
	if !ok {
		return
	}
	spec, err := svc.GetActivityDialog(c.Request.Context(), ticketID, c.Param("dialog_id"), process.InterfaceCustomer)
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "dialog": spec})
}

// handleCustomerTicketProcessDialogSubmit handles POST /customer/tickets/:id/process/dialogs/:dialog_id.
func handleCustomerTicketProcessDialogSubmit(c *gin.Context) {
	svc, ticketID, username, customerEmail, ok := resolveCustomerProcessTicket(c)
	if !ok {
		return
	}
	payload, err := bindDialogSubmitPayload(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "invalid request body"})
		return
	}

	res, err := svc.SubmitActivityDialog(c.Request.Context(), process.DialogSubmitRequest{
		TicketID:           ticketID,
		DialogEntityID:     c.Param("dialog_id"),
		Interface:          process.InterfaceCustomer,
		Values:             payload.Values,
		TransitionEntityID: payload.TransitionEntityID,
		Advance:            payload.Advance,
		ActorUserID:        1,
		CustomerLogin:      username,
		CustomerEmail:      customerEmail,
	})
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "result": res})
}

// handleAdminProcessPipelineBoard renders GET /admin/processes/:entity_id/pipeline.
func handleAdminProcessPipelineBoard(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		sendErrorResponse(c, http.StatusInternalServerError, "Database connection failed")
		return
	}

	board, err := svc.GetProcessPipelineBoard(c.Request.Context(), c.Param("entity_id"))
	if err != nil {
		if errors.Is(err, process.ErrProcessNotFound) {
			sendErrorResponse(c, http.StatusNotFound, "Process not found")
			return
		}
		sendErrorResponse(c, http.StatusInternalServerError, "Failed to load pipeline board")
		return
	}

	getPongo2Renderer().HTML(c, http.StatusOK, "pages/admin/process_pipeline.pongo2", pongo2.Context{
		"Board":      board,
		"User":       getUserMapForTemplate(c),
		"ActivePage": "admin",
	})
}

// handleAgentTicketProcessEvaluate handles POST /agent/tickets/:id/process/evaluate.
func handleAgentTicketProcessEvaluate(c *gin.Context) {
	svc, ticketID, ok := resolveProcessTicketAndService(c)
	if !ok {
		return
	}
	res, err := svc.EvaluateAndAdvance(c.Request.Context(), ticketID, GetUserIDFromCtx(c, 1))
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "evaluation": res})
}

// HandleAPICreatePipeline handles POST /api/v1/processes/pipelines.
func HandleAPICreatePipeline(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}

	var req process.PipelineCreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return
	}

	res, err := svc.CreatePipeline(c.Request.Context(), req, GetUserIDFromCtx(c, 1))
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": res})
}

// HandleAPIGetProcessPipeline handles GET /api/v1/processes/:entity_id/pipeline.
func HandleAPIGetProcessPipeline(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}

	board, err := svc.GetProcessPipelineBoard(c.Request.Context(), c.Param("entity_id"))
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": board})
}

// HandleAPIEvaluateTicketProcess handles POST /api/v1/tickets/:id/process/evaluate.
func HandleAPIEvaluateTicketProcess(c *gin.Context) {
	svc, ticketID, ok := resolveProcessTicketAndService(c)
	if !ok {
		return
	}
	res, err := svc.EvaluateAndAdvance(c.Request.Context(), ticketID, GetUserIDFromCtx(c, 1))
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": res})
}

// HandleAPIGetTicketPipelineProgress handles GET /api/v1/tickets/:id/process/pipeline.
func HandleAPIGetTicketPipelineProgress(c *gin.Context) {
	svc, ticketID, ok := resolveProcessTicketAndService(c)
	if !ok {
		return
	}
	status, err := svc.GetTicketProcessForInterface(c.Request.Context(), ticketID, process.InterfaceAgent)
	if err != nil {
		respondProcessError(c, err)
		return
	}
	if status == nil || status.Pipeline == nil {
		c.JSON(http.StatusOK, gin.H{"success": true, "enrolled": false, "data": nil})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "enrolled": true, "data": status.Pipeline})
}

type lookupOption struct {
	ID   int
	Name string
}

func loadProcessLookupOptions(ctx context.Context, db *sql.DB, table string) []lookupOption {
	if db == nil {
		return nil
	}
	var query string
	switch table {
	case "sla":
		query = `SELECT id, name FROM sla WHERE valid_id = 1 ORDER BY name, id`
	case "queue":
		query = `SELECT id, name FROM queue WHERE valid_id = 1 ORDER BY name, id`
	case "ticket_priority":
		query = `SELECT id, name FROM ticket_priority WHERE valid_id = 1 ORDER BY id`
	case "service":
		query = `SELECT id, name FROM service WHERE valid_id = 1 ORDER BY name, id`
	default:
		return nil
	}
	rows, err := db.QueryContext(ctx, database.ConvertPlaceholders(query))
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []lookupOption
	for rows.Next() {
		var opt lookupOption
		if err := rows.Scan(&opt.ID, &opt.Name); err == nil {
			out = append(out, opt)
		}
	}
	return out
}

// handleAdminProcessSLAPage renders GET /admin/processes/:entity_id/sla.
func handleAdminProcessSLAPage(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		sendErrorResponse(c, http.StatusInternalServerError, "Database connection failed")
		return
	}
	def, err := svc.LoadProcess(c.Request.Context(), c.Param("entity_id"))
	if err != nil {
		if errors.Is(err, process.ErrProcessNotFound) {
			sendErrorResponse(c, http.StatusNotFound, "Process not found")
			return
		}
		sendErrorResponse(c, http.StatusInternalServerError, "Failed to load process")
		return
	}
	steps, err := svc.GetProcessStepSLAs(c.Request.Context(), def.Process.EntityID)
	if err != nil {
		sendErrorResponse(c, http.StatusInternalServerError, "Failed to load step SLAs")
		return
	}
	db, _ := database.GetDB()
	getPongo2Renderer().HTML(c, http.StatusOK, "pages/admin/process_sla.pongo2", pongo2.Context{
		"Process":    def.Process,
		"Steps":      steps,
		"SLAs":       loadProcessLookupOptions(c.Request.Context(), db, "sla"),
		"User":       getUserMapForTemplate(c),
		"ActivePage": "admin",
	})
}

// handleAdminProcessSLASave saves per-step SLAs from POST /admin/processes/:entity_id/sla.
func handleAdminProcessSLASave(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}
	var req process.ProcessStepSLAUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return
	}
	steps, err := svc.SetProcessStepSLAs(c.Request.Context(), c.Param("entity_id"), req.Steps, GetUserIDFromCtx(c, 1))
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "steps": steps})
}

// handleAdminProcessTemplatesPage renders GET /admin/processes/templates.
func handleAdminProcessTemplatesPage(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		sendErrorResponse(c, http.StatusInternalServerError, "Database connection failed")
		return
	}
	ctx := c.Request.Context()
	templates, err := svc.ListProcessTemplates(ctx, "", false)
	if err != nil {
		log.Printf("handleAdminProcessTemplatesPage: list failed: %v", err)
		sendErrorResponse(c, http.StatusInternalServerError, "Failed to load process templates")
		return
	}
	processes, err := svc.ListProcesses(ctx, false)
	if err != nil {
		sendErrorResponse(c, http.StatusInternalServerError, "Failed to load processes")
		return
	}
	db, _ := database.GetDB()
	getPongo2Renderer().HTML(c, http.StatusOK, "pages/admin/process_templates.pongo2", pongo2.Context{
		"Templates":  templates,
		"Processes":  processes,
		"Queues":     loadProcessLookupOptions(ctx, db, "queue"),
		"Priorities": loadProcessLookupOptions(ctx, db, "ticket_priority"),
		"Services":   loadProcessLookupOptions(ctx, db, "service"),
		"SLAs":       loadProcessLookupOptions(ctx, db, "sla"),
		"User":       getUserMapForTemplate(c),
		"ActivePage": "admin",
	})
}

// handleAdminProcessTemplateSave creates or updates a process template via POST /admin/api/processes/templates.
func handleAdminProcessTemplateSave(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}
	var req process.ProcessTemplateUpsertRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return
	}
	tmpl, err := svc.SaveProcessTemplate(c.Request.Context(), req, GetUserIDFromCtx(c, 1))
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "template": tmpl})
}

// handleAdminProcessTemplateDelete deletes a process template via DELETE /admin/api/processes/templates/:entity_id.
func handleAdminProcessTemplateDelete(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}
	if err := svc.DeleteProcessTemplate(c.Request.Context(), c.Param("entity_id")); err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}

func instantiateTemplateHTTP(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}
	var req process.InstantiateTemplateRequest
	if c.Request != nil && c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
			return
		}
	}
	tmpl, err := svc.GetProcessTemplate(c.Request.Context(), c.Param("entity_id"))
	if err != nil {
		respondProcessError(c, err)
		return
	}
	targetQueueID := req.QueueID
	if targetQueueID <= 0 {
		targetQueueID = tmpl.Config.QueueID
	}
	if targetQueueID <= 0 {
		targetQueueID = 1
	}
	userID := GetUserIDFromCtx(c, 1)
	if db, dbErr := database.GetDB(); dbErr == nil && db != nil {
		permSvc := services.NewPermissionService(db)
		allowed, pErr := permSvc.CanCreate(userID, targetQueueID)
		if pErr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Failed to verify queue permissions"})
			return
		}
		if !allowed {
			c.JSON(http.StatusForbidden, gin.H{"success": false, "error": "No create permission on target queue"})
			return
		}
	}

	res, err := svc.InstantiateTemplate(c.Request.Context(), c.Param("entity_id"), req, userID)
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success":      true,
		"data":         res,
		"redirect_url": fmt.Sprintf("/ticket/%d", res.TicketID),
	})
}

// handleAgentInstantiateProcessTemplate handles POST /agent/processes/templates/:entity_id/instantiate.
func handleAgentInstantiateProcessTemplate(c *gin.Context) {
	instantiateTemplateHTTP(c)
}

// HandleAPIGetProcessSLAs handles GET /api/v1/processes/:entity_id/sla.
func HandleAPIGetProcessSLAs(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}
	steps, err := svc.GetProcessStepSLAs(c.Request.Context(), c.Param("entity_id"))
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": steps})
}

// HandleAPIUpdateProcessSLAs handles PUT /api/v1/processes/:entity_id/sla.
func HandleAPIUpdateProcessSLAs(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}
	var req process.ProcessStepSLAUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return
	}
	steps, err := svc.SetProcessStepSLAs(c.Request.Context(), c.Param("entity_id"), req.Steps, GetUserIDFromCtx(c, 1))
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": steps})
}

// HandleAPIListProcessTemplates handles GET /api/v1/processes/templates.
func HandleAPIListProcessTemplates(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}
	templates, err := svc.ListProcessTemplates(
		c.Request.Context(),
		c.Query("process_entity_id"),
		boolParamTrue(c.Query("valid_only")),
	)
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": templates})
}

// HandleAPICreateProcessTemplate handles POST /api/v1/processes/templates.
func HandleAPICreateProcessTemplate(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}
	var req process.ProcessTemplateUpsertRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return
	}
	tmpl, err := svc.SaveProcessTemplate(c.Request.Context(), req, GetUserIDFromCtx(c, 1))
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": tmpl})
}

// HandleAPIGetProcessTemplate handles GET /api/v1/processes/templates/:entity_id.
func HandleAPIGetProcessTemplate(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}
	tmpl, err := svc.GetProcessTemplate(c.Request.Context(), c.Param("entity_id"))
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": tmpl})
}

// HandleAPIUpdateProcessTemplate handles PUT /api/v1/processes/templates/:entity_id.
func HandleAPIUpdateProcessTemplate(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}
	var req process.ProcessTemplateUpsertRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return
	}
	req.EntityID = c.Param("entity_id")
	tmpl, err := svc.SaveProcessTemplate(c.Request.Context(), req, GetUserIDFromCtx(c, 1))
	if err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": tmpl})
}

// HandleAPIDeleteProcessTemplate handles DELETE /api/v1/processes/templates/:entity_id.
func HandleAPIDeleteProcessTemplate(c *gin.Context) {
	svc, err := getProcessService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}
	if err := svc.DeleteProcessTemplate(c.Request.Context(), c.Param("entity_id")); err != nil {
		respondProcessError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// HandleAPIInstantiateProcessTemplate handles POST /api/v1/processes/templates/:entity_id/instantiate.
func HandleAPIInstantiateProcessTemplate(c *gin.Context) {
	instantiateTemplateHTTP(c)
}

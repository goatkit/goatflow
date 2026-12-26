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
	"github.com/goatkit/goatflow/internal/service"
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

// processErrorMessage maps a process error to a client-safe generic message.
// The underlying error (which may contain internal details) is logged
// server-side by respondProcessError and never sent to clients.
func processErrorMessage(err error) string {
	switch {
	case errors.Is(err, process.ErrProcessNotFound),
		errors.Is(err, process.ErrTicketNotFound),
		errors.Is(err, process.ErrDialogNotFound),
		errors.Is(err, process.ErrTemplateNotFound):
		return "not found"
	case errors.Is(err, process.ErrDialogForbidden):
		return "forbidden"
	case errors.Is(err, process.ErrDialogValidation):
		return "validation failed"
	case errors.Is(err, process.ErrInvalidProcessExport), errors.Is(err, process.ErrInvalidTransition):
		return "invalid request"
	case errors.Is(err, process.ErrProcessExists),
		errors.Is(err, process.ErrTemplateExists),
		errors.Is(err, process.ErrProcessNotActive),
		errors.Is(err, process.ErrProcessInactive),
		errors.Is(err, process.ErrTicketAlreadyInProcess),
		errors.Is(err, process.ErrTicketNotInProcess),
		errors.Is(err, process.ErrTransitionConditionNotMet):
		return "conflict"
	default:
		return "internal server error"
	}
}

func respondProcessError(c *gin.Context, err error) {
	log.Printf("process error: %v", err)
	status := processErrorStatus(err)
	var valErr *process.DialogValidationError
	if errors.As(err, &valErr) {
		c.JSON(status, gin.H{
			"success":      false,
			"error":        processErrorMessage(err),
			"field_errors": valErr.FieldErrors,
		})
		return
	}
	c.JSON(status, gin.H{"success": false, "error": processErrorMessage(err)})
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
		if len(body.YAML) > maxProcessImportBytes {
			return nil, opts, errors.New("import payload exceeds 2 MiB limit")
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
		if len(yamlText) > maxProcessImportBytes {
			return nil, opts, errors.New("import payload exceeds 2 MiB limit")
		}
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
		respondStepError(c, svc, ticketID, err, "process")
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "process": status})
}

// respondStepError reports a step failure. When the transition condition is
// unmet the client needs the fresh status (with per-transition matched flags)
// to restore condition-unmet buttons to disabled instead of re-enabling them.
func respondStepError(c *gin.Context, svc *process.Service, ticketID int, err error, statusKey string) {
	if errors.Is(err, process.ErrTransitionConditionNotMet) {
		if status, serr := svc.GetTicketProcess(c.Request.Context(), ticketID); serr == nil && status != nil {
			c.JSON(http.StatusConflict, gin.H{
				"success": false,
				"error":   processErrorMessage(err),
				statusKey: status,
			})
			return
		}
	}
	respondProcessError(c, err)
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
		respondStepError(c, svc, ticketID, err, "data")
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

	spec, err := svc.GetActivityDialogForUser(c.Request.Context(), ticketID, c.Param("dialog_id"), process.InterfaceAgent, GetUserIDFromCtx(c, 0))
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

	spec, err := svc.GetActivityDialogForUser(c.Request.Context(), ticketID, c.Param("dialog_id"), process.InterfaceAgent, GetUserIDFromCtx(c, 0))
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

// resolveCustomerProcessTicket resolves the ticket and the owning customer.
// It returns the service, ticket ID, customer login, customer email and the
// customer's own customer_user ID so submissions are attributed to that
// customer rather than a placeholder account.
func resolveCustomerProcessTicket(c *gin.Context) (*process.Service, int, string, string, int, bool) {
	if !requireCustomerAuth(c) {
		return nil, 0, "", "", 0, false
	}
	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return nil, 0, "", "", 0, false
	}
	ticketID, err := resolveTicketID(c.Request.Context(), db, c.Param("id"))
	if errors.Is(err, errTicketNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"success": false, "error": "Ticket not found"})
		return nil, 0, "", "", 0, false
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Failed to resolve ticket"})
		return nil, 0, "", "", 0, false
	}

	username := c.GetString("username")
	var exists bool
	if err := db.QueryRowContext(c.Request.Context(), database.ConvertPlaceholders(`
		SELECT EXISTS(SELECT 1 FROM ticket WHERE id = ? AND customer_user_id = ?)
	`), ticketID, username).Scan(&exists); err != nil {
		log.Printf("resolveCustomerProcessTicket: ownership check failed: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Failed to verify ticket access"})
		return nil, 0, "", "", 0, false
	}
	if !exists {
		c.JSON(http.StatusForbidden, gin.H{"success": false, "error": "Access denied"})
		return nil, 0, "", "", 0, false
	}

	var customerID int
	var customerEmail string
	if err := db.QueryRowContext(c.Request.Context(), database.ConvertPlaceholders(`
		SELECT id, COALESCE(email, '') FROM customer_user WHERE login = ?
	`), username).Scan(&customerID, &customerEmail); err != nil {
		log.Printf("resolveCustomerProcessTicket: customer lookup failed for %q: %v", username, err)
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Failed to load customer"})
		return nil, 0, "", "", 0, false
	}

	return process.NewService(db), ticketID, username, customerEmail, customerID, true
}

// customerVisibleTransitions restricts a dialog spec to transitions customers
// may take: unconditional transitions only. Condition-gated transitions are
// evaluated server-side for agents and must not leak their evaluation state
// (matched/unmatched) to the customer portal.
func customerVisibleTransitions(spec *process.DialogSpec) {
	if spec == nil {
		return
	}
	visible := make([]process.AvailableTransition, 0, len(spec.AvailableTransitions))
	for _, tr := range spec.AvailableTransitions {
		if tr.HasConditions {
			continue
		}
		visible = append(visible, tr)
	}
	spec.AvailableTransitions = visible
	if spec.AutoAdvanceTransitionID != "" {
		allowed := false
		for _, tr := range visible {
			if tr.TransitionEntityID == spec.AutoAdvanceTransitionID {
				allowed = true
				break
			}
		}
		if !allowed {
			spec.AutoAdvanceTransitionID = ""
		}
	}
}

// handleCustomerTicketProcessDialogGet handles GET /customer/tickets/:id/process/dialogs/:dialog_id.
func handleCustomerTicketProcessDialogGet(c *gin.Context) {
	svc, ticketID, _, _, _, ok := resolveCustomerProcessTicket(c)
	if !ok {
		return
	}
	spec, err := svc.GetActivityDialog(c.Request.Context(), ticketID, c.Param("dialog_id"), process.InterfaceCustomer)
	if err != nil {
		respondProcessError(c, err)
		return
	}
	customerVisibleTransitions(spec)
	c.JSON(http.StatusOK, gin.H{"success": true, "dialog": spec})
}

// handleCustomerTicketProcessDialogSubmit handles POST /customer/tickets/:id/process/dialogs/:dialog_id.
func handleCustomerTicketProcessDialogSubmit(c *gin.Context) {
	svc, ticketID, username, customerEmail, customerID, ok := resolveCustomerProcessTicket(c)
	if !ok {
		return
	}
	payload, err := bindDialogSubmitPayload(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "invalid request body"})
		return
	}
	if strings.TrimSpace(payload.TransitionEntityID) != "" {
		spec, err := svc.GetActivityDialog(c.Request.Context(), ticketID, c.Param("dialog_id"), process.InterfaceCustomer)
		if err != nil {
			respondProcessError(c, err)
			return
		}
		customerVisibleTransitions(spec)
		allowed := false
		for _, tr := range spec.AvailableTransitions {
			if tr.TransitionEntityID == payload.TransitionEntityID {
				allowed = true
				break
			}
		}
		if !allowed {
			c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "transition is not available for this dialog"})
			return
		}
	}

	// ActorUserID must be a users.id: article and ticket_history create_by
	// columns carry FKs to users, and customer_user.id is not a users.id.
	// Attribute customer submissions to the dedicated system user (not the
	// admin); the customer's own identity rides along in
	// CustomerLogin/CustomerEmail.
	actorUserID := 1
	if db, dbErr := database.GetDB(); dbErr == nil {
		actorUserID = resolveCustomerSystemUserID(c.Request.Context(), db)
	} else {
		log.Printf("customer dialog submit: resolve system user failed: %v", dbErr)
	}
	_ = customerID
	res, err := svc.SubmitActivityDialog(c.Request.Context(), process.DialogSubmitRequest{
		TicketID:           ticketID,
		DialogEntityID:     c.Param("dialog_id"),
		Interface:          process.InterfaceCustomer,
		Values:             payload.Values,
		TransitionEntityID: payload.TransitionEntityID,
		Advance:            payload.Advance,
		ActorUserID:        actorUserID,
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

// filterPipelineBoardForUser restricts a pipeline board to tickets in queues
// the current user may read (ro), mirroring the agent ticket-list visibility
// rules: queue admins see everything; other users only see tickets in their
// accessible queues. DB failures fail closed.
func filterPipelineBoardForUser(c *gin.Context, db *sql.DB, board *process.PipelineBoard) (*process.PipelineBoard, error) {
	if board == nil {
		return board, nil
	}
	var hasTickets bool
	for _, stage := range board.Stages {
		if len(stage.Tickets) > 0 {
			hasTickets = true
			break
		}
	}
	if !hasTickets {
		return board, nil
	}

	allowed, err := visibleQueueIDsForUser(c, db)
	if err != nil {
		return nil, err
	}
	if allowed == nil {
		// Queue admin: no filtering.
		return board, nil
	}
	allowedSet := make(map[uint]struct{}, len(allowed))
	for _, id := range allowed {
		allowedSet[id] = struct{}{}
	}

	// Resolve each board ticket's queue in one query.
	ids := make([]int, 0)
	for _, stage := range board.Stages {
		for _, tk := range stage.Tickets {
			ids = append(ids, tk.TicketID)
		}
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := db.QueryContext(c.Request.Context(), database.ConvertPlaceholders(
		"SELECT id, queue_id FROM ticket WHERE id IN ("+strings.Join(placeholders, ", ")+")"), args...)
	if err != nil {
		return nil, fmt.Errorf("load ticket queues for pipeline board: %w", err)
	}
	queueByTicket := make(map[int]uint, len(ids))
	for rows.Next() {
		var tid int
		var qid uint
		if err := rows.Scan(&tid, &qid); err != nil {
			_ = rows.Close() // #nosec G104 -- closing an already-erroring result set; the scan error is returned
			return nil, fmt.Errorf("scan ticket queue for pipeline board: %w", err)
		}
		queueByTicket[tid] = qid
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close() // #nosec G104 -- closing an already-erroring result set; the iteration error is returned
		return nil, fmt.Errorf("iterate ticket queues for pipeline board: %w", err)
	}
	_ = rows.Close() // #nosec G104 -- rows.Close error is not actionable after successful iteration

	total, completed := 0, 0
	for i := range board.Stages {
		kept := board.Stages[i].Tickets[:0]
		for _, tk := range board.Stages[i].Tickets {
			if _, ok := allowedSet[queueByTicket[tk.TicketID]]; !ok {
				continue
			}
			kept = append(kept, tk)
		}
		if kept == nil {
			kept = []process.PipelineBoardTicket{}
		}
		board.Stages[i].Tickets = kept
		board.Stages[i].TicketCount = len(kept)
		total += len(kept)
		if board.Stages[i].IsTerminal {
			completed += len(kept)
		}
	}
	board.TotalTickets = total
	board.CompletedTickets = completed
	board.CompletionPercent = 0
	if total > 0 {
		board.CompletionPercent = (completed * 100) / total
	}
	return board, nil
}

// visibleQueueIDsForUser returns the queue IDs the user may read, or nil when
// the user is a queue admin (unrestricted). The middleware-populated context
// values win when present; otherwise the queue access service is consulted.
func visibleQueueIDsForUser(c *gin.Context, db *sql.DB) ([]uint, error) {
	if val, exists := c.Get("is_queue_admin"); exists {
		if admin, ok := val.(bool); ok && admin {
			return nil, nil
		}
	}
	if val, exists := c.Get("accessible_queue_ids"); exists {
		if ids, ok := val.([]uint); ok {
			return ids, nil
		}
	}
	userID := GetUserIDFromCtx(c, 0)
	if userID <= 0 {
		return []uint{}, nil
	}
	access := service.NewQueueAccessService(db)
	isAdmin, err := access.IsAdmin(c.Request.Context(), uint(userID))
	if err != nil {
		return nil, fmt.Errorf("check queue admin status: %w", err)
	}
	if isAdmin {
		return nil, nil
	}
	ids, err := access.GetAccessibleQueueIDs(c.Request.Context(), uint(userID), "ro")
	if err != nil {
		return nil, fmt.Errorf("load accessible queues: %w", err)
	}
	return ids, nil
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
	db, dbErr := database.GetDB()
	if dbErr != nil || db == nil {
		log.Printf("HandleAPIGetProcessPipeline: database unavailable: %v", dbErr)
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Database connection failed"})
		return
	}
	board, err = filterPipelineBoardForUser(c, db, board)
	if err != nil {
		log.Printf("HandleAPIGetProcessPipeline: queue visibility filter failed: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Failed to load pipeline board"})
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

func loadProcessLookupOptions(ctx context.Context, db *sql.DB, table string) ([]lookupOption, error) {
	if db == nil {
		return nil, errors.New("database unavailable")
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
		return nil, fmt.Errorf("unknown lookup table %q", table)
	}
	rows, err := db.QueryContext(ctx, database.ConvertPlaceholders(query))
	if err != nil {
		return nil, fmt.Errorf("load %s lookup options: %w", table, err)
	}
	defer rows.Close()
	var out []lookupOption
	for rows.Next() {
		var opt lookupOption
		if err := rows.Scan(&opt.ID, &opt.Name); err != nil {
			return nil, fmt.Errorf("scan %s lookup option: %w", table, err)
		}
		out = append(out, opt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate %s lookup options: %w", table, err)
	}
	return out, nil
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
	db, dbErr := database.GetDB()
	if dbErr != nil || db == nil {
		log.Printf("handleAdminProcessSLAPage: database unavailable: %v", dbErr)
		sendErrorResponse(c, http.StatusInternalServerError, "Database connection failed")
		return
	}
	slaOptions, err := loadProcessLookupOptions(c.Request.Context(), db, "sla")
	if err != nil {
		log.Printf("handleAdminProcessSLAPage: %v", err)
		sendErrorResponse(c, http.StatusInternalServerError, "Failed to load SLA lookup options")
		return
	}
	getPongo2Renderer().HTML(c, http.StatusOK, "pages/admin/process_sla.pongo2", pongo2.Context{
		"Process":    def.Process,
		"Steps":      steps,
		"SLAs":       slaOptions,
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
	db, dbErr := database.GetDB()
	if dbErr != nil || db == nil {
		log.Printf("handleAdminProcessTemplatesPage: database unavailable: %v", dbErr)
		sendErrorResponse(c, http.StatusInternalServerError, "Database connection failed")
		return
	}
	queues, err := loadProcessLookupOptions(ctx, db, "queue")
	if err != nil {
		log.Printf("handleAdminProcessTemplatesPage: %v", err)
		sendErrorResponse(c, http.StatusInternalServerError, "Failed to load queue lookup options")
		return
	}
	priorities, err := loadProcessLookupOptions(ctx, db, "ticket_priority")
	if err != nil {
		log.Printf("handleAdminProcessTemplatesPage: %v", err)
		sendErrorResponse(c, http.StatusInternalServerError, "Failed to load priority lookup options")
		return
	}
	servicesList, err := loadProcessLookupOptions(ctx, db, "service")
	if err != nil {
		log.Printf("handleAdminProcessTemplatesPage: %v", err)
		sendErrorResponse(c, http.StatusInternalServerError, "Failed to load service lookup options")
		return
	}
	slaOptions, err := loadProcessLookupOptions(ctx, db, "sla")
	if err != nil {
		log.Printf("handleAdminProcessTemplatesPage: %v", err)
		sendErrorResponse(c, http.StatusInternalServerError, "Failed to load SLA lookup options")
		return
	}
	getPongo2Renderer().HTML(c, http.StatusOK, "pages/admin/process_templates.pongo2", pongo2.Context{
		"Templates":  templates,
		"Processes":  processes,
		"Queues":     queues,
		"Priorities": priorities,
		"Services":   servicesList,
		"SLAs":       slaOptions,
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
	db, dbErr := database.GetDB()
	if dbErr != nil || db == nil {
		log.Printf("instantiateTemplateHTTP: database unavailable: %v", dbErr)
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Failed to verify queue permissions"})
		return
	}
	allowed, permErr := checkTemplateInstantiatePermission(c.Request.Context(), services.NewPermissionService(db), userID, targetQueueID)
	if permErr != nil {
		log.Printf("instantiateTemplateHTTP: queue permission check failed: %v", permErr)
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "Failed to verify queue permissions"})
		return
	}
	if !allowed {
		c.JSON(http.StatusForbidden, gin.H{"success": false, "error": "No create permission on target queue"})
		return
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

// checkTemplateInstantiatePermission reports whether userID may create
// tickets in targetQueueID. Any DB error is returned (fail closed) so the
// caller denies instantiation instead of skipping the check.
func checkTemplateInstantiatePermission(ctx context.Context, permSvc *services.PermissionService, userID, targetQueueID int) (bool, error) {
	if permSvc == nil {
		return false, errors.New("permission service unavailable")
	}
	allowed, err := permSvc.CanCreate(userID, targetQueueID)
	if err != nil {
		return false, err
	}
	return allowed, nil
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

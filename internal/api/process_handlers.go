package api

import (
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/flosch/pongo2/v6"
	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/routing"
	"github.com/goatkit/goatflow/internal/process"
)

const maxProcessImportBytes = 2 << 20 // 2 MiB limit for YAML/JSON uploads

func init() {
	routing.RegisterHandler("handleAdminProcesses", handleAdminProcesses)
	routing.RegisterHandler("handleAdminProcessImportPage", handleAdminProcessImportPage)
	routing.RegisterHandler("handleAdminProcessImport", handleAdminProcessImport)
	routing.RegisterHandler("handleAdminProcessDelete", handleAdminProcessDelete)
	routing.RegisterHandler("handleAgentTicketProcessStart", handleAgentTicketProcessStart)
	routing.RegisterHandler("handleAgentTicketProcessStep", handleAgentTicketProcessStep)
	routing.RegisterHandler("HandleAPIListProcesses", HandleAPIListProcesses)
	routing.RegisterHandler("HandleAPIGetProcess", HandleAPIGetProcess)
	routing.RegisterHandler("HandleAPIImportProcess", HandleAPIImportProcess)
	routing.RegisterHandler("HandleAPIDeleteProcess", HandleAPIDeleteProcess)
	routing.RegisterHandler("HandleAPIGetTicketProcess", HandleAPIGetTicketProcess)
	routing.RegisterHandler("HandleAPIStartTicketProcess", HandleAPIStartTicketProcess)
	routing.RegisterHandler("HandleAPIStepTicketProcess", HandleAPIStepTicketProcess)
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
	case errors.Is(err, process.ErrProcessNotFound), errors.Is(err, process.ErrTicketNotFound):
		return http.StatusNotFound
	case errors.Is(err, process.ErrInvalidProcessExport), errors.Is(err, process.ErrInvalidTransition):
		return http.StatusBadRequest
	case errors.Is(err, process.ErrProcessExists),
		errors.Is(err, process.ErrProcessNotActive),
		errors.Is(err, process.ErrProcessInactive),
		errors.Is(err, process.ErrTicketAlreadyInProcess),
		errors.Is(err, process.ErrTicketNotInProcess):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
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
		c.JSON(processErrorStatus(err), gin.H{"success": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": status})
}

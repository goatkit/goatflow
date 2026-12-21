package process_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/plugin"
	"github.com/goatkit/goatflow/internal/platform/plugin/loader"
	"github.com/goatkit/goatflow/internal/process"
	"github.com/goatkit/goatflow/internal/repository"
	"github.com/goatkit/goatflow/internal/ticketnumber"
)

type designerEnv struct {
	t   *testing.T
	ctx context.Context
	mgr *plugin.Manager
}

func loadProcessDesignerPlugin(t *testing.T) *designerEnv {
	t.Helper()
	if err := database.InitTestDB(); err != nil {
		t.Skipf("test database not available: %v", err)
	}
	db, err := database.GetDB()
	require.NoError(t, err)

	_, filename, _, _ := runtime.Caller(0)
	wasmPath := filepath.Join(filepath.Dir(filename), "..", "..", "plugins", "process-designer", "process-designer.wasm")

	prod := plugin.NewProdHostAPI(plugin.WithDB("default", db))
	mgr := plugin.NewManager(prod)
	prod.PluginManager = mgr
	ctx := context.Background()
	l := loader.NewLoader(t.TempDir(), mgr, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, l.LoadWASMFromPath(ctx, wasmPath))
	t.Cleanup(func() { _ = mgr.Unregister(ctx, "process-designer") })
	return &designerEnv{t: t, ctx: ctx, mgr: mgr}
}

func (e *designerEnv) callMap(fn string, args map[string]any) map[string]any {
	e.t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	if _, has := args["_user_id"]; !has {
		args["_user_id"] = 1
		args["_is_admin"] = true
		args["_user_role"] = "admin"
	}
	raw, err := json.Marshal(args)
	require.NoError(e.t, err)
	out, err := e.mgr.Call(e.ctx, "process-designer", fn, raw)
	require.NoError(e.t, err)
	var parsed map[string]any
	require.NoError(e.t, json.Unmarshal(out, &parsed), string(out))
	return parsed
}

func TestProcessDesignerPlugin_CRUDValidationDiagramAndCoreInterop(t *testing.T) {
	e := loadProcessDesignerPlugin(t)
	db, err := database.GetDB()
	require.NoError(t, err)
	ctx := context.Background()

	// 1. Verify manifest capabilities & admin security.
	p, ok := e.mgr.Get("process-designer")
	require.True(t, ok)
	reg := p.GKRegister()
	assert.Equal(t, "process-designer", reg.Name)
	assert.Equal(t, "Apache-2.0", reg.License)
	require.NotEmpty(t, reg.MenuItems)
	assert.Equal(t, "admin", reg.MenuItems[0].Location)
	assert.Equal(t, "/admin/process-designer", reg.MenuItems[0].Path)
	for _, r := range reg.Routes {
		assert.Contains(t, r.Middleware, "admin", "route %s must require admin", r.Path)
	}

	sfx := fmt.Sprintf("pd%d", time.Now().UnixNano()%100000000)
	dlgID := "ActivityDialog-PD-" + sfx
	act1ID := "Activity-PD-Start-" + sfx
	act2ID := "Activity-PD-Done-" + sfx
	trID := "Transition-PD-Approve-" + sfx
	actnID := "TransitionAction-PD-Title-" + sfx
	procID := "Process-PD-" + sfx

	var ticketID int
	t.Cleanup(func() {
		if ticketID > 0 {
			_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM dynamic_field_value WHERE object_id = ?`), ticketID)
			_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket_history WHERE ticket_id = ?`), ticketID)
			_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)`), ticketID)
			_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM article WHERE ticket_id = ?`), ticketID)
			_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket WHERE id = ?`), ticketID)
		}
		_ = e.callMap("api_delete_process", map[string]any{"entity_id": procID})
		_ = e.callMap("api_delete_activity", map[string]any{"entity_id": act1ID})
		_ = e.callMap("api_delete_activity", map[string]any{"entity_id": act2ID})
		_ = e.callMap("api_delete_transition", map[string]any{"entity_id": trID})
		_ = e.callMap("api_delete_transition_action", map[string]any{"entity_id": actnID})
		_ = e.callMap("api_delete_dialog", map[string]any{"entity_id": dlgID})
	})

	// 2. Server-side validation checks.
	badTr := e.callMap("api_save_transition", map[string]any{
		"name":              "Bad Regex",
		"condition_linking": "and",
		"conditions": []map[string]any{
			{
				"type": "and",
				"matchers": []map[string]any{
					{"field": "Title", "type": "Regexp", "match": "[unclosed"},
				},
			},
		},
	})
	assert.EqualValues(t, 422, badTr["status"])
	assert.NotEmpty(t, badTr["field_errors"])

	badDlg := e.callMap("api_save_dialog", map[string]any{
		"name":      "No Interface",
		"interface": []string{},
	})
	assert.EqualValues(t, 422, badDlg["status"])

	badProc := e.callMap("api_save_process", map[string]any{
		"name":           "Broken Process",
		"start_activity": "Activity-Does-Not-Exist-" + sfx,
	})
	assert.EqualValues(t, 422, badProc["status"])

	// 3. Create valid dialog, action, conditional transition, activities, and process.
	resDlg := e.callMap("api_save_dialog", map[string]any{
		"entity_id":          dlgID,
		"name":               "Intake Dialog " + sfx,
		"description_short":  "Collect intake title",
		"interface":          []string{"AgentInterface"},
		"submit_button_text": "Continue",
		"fields": []map[string]any{
			{"key": "Title", "display": 2},
			{"key": "Article", "display": 1},
		},
	})
	require.Equal(t, true, resDlg["success"], resDlg)

	resActn := e.callMap("api_save_transition_action", map[string]any{
		"entity_id": actnID,
		"name":      "Stamp Designer Title " + sfx,
		"module":    "TicketTitleSet",
		"params": []map[string]string{
			{"key": "Title", "value": "Designer Approved " + sfx},
		},
	})
	require.Equal(t, true, resActn["success"], resActn)

	resTr := e.callMap("api_save_transition", map[string]any{
		"entity_id":         trID,
		"name":              "Auto Approve " + sfx,
		"condition_linking": "and",
		"conditions": []map[string]any{
			{
				"type": "and",
				"matchers": []map[string]any{
					{"field": "PriorityID", "type": "String", "match": "4"},
				},
			},
		},
	})
	require.Equal(t, true, resTr["success"], resTr)

	resAct1 := e.callMap("api_save_activity", map[string]any{
		"entity_id":        act1ID,
		"name":             "Intake " + sfx,
		"activity_dialogs": []string{dlgID},
		"sla": map[string]any{
			"deadline_minutes": 30,
			"notify_percent":   80,
		},
	})
	require.Equal(t, true, resAct1["success"], resAct1)

	resAct2 := e.callMap("api_save_activity", map[string]any{
		"entity_id": act2ID,
		"name":      "Done " + sfx,
	})
	require.Equal(t, true, resAct2["success"], resAct2)

	resProc := e.callMap("api_save_process", map[string]any{
		"entity_id":       procID,
		"name":            "Designer Process " + sfx,
		"state_entity_id": "S1",
		"description":     "Authored via WASM plugin",
		"start_activity":  act1ID,
		"paths": []map[string]any{
			{
				"from_activity":        act1ID,
				"transition_entity_id": trID,
				"to_activity":          act2ID,
				"transition_actions":   []string{actnID},
			},
		},
	})
	require.Equal(t, true, resProc["success"], resProc)

	// 4. Referential integrity blocks deleting referenced entities.
	conflictAct := e.callMap("api_delete_activity", map[string]any{"entity_id": act1ID})
	assert.EqualValues(t, 409, conflictAct["status"])
	conflictTr := e.callMap("api_delete_transition", map[string]any{"entity_id": trID})
	assert.EqualValues(t, 409, conflictTr["status"])
	conflictActn := e.callMap("api_delete_transition_action", map[string]any{"entity_id": actnID})
	assert.EqualValues(t, 409, conflictActn["status"])

	// 5. Read-only diagram returns positioned nodes + edges.
	diag := e.callMap("api_process_diagram", map[string]any{"entity_id": procID})
	require.Equal(t, true, diag["success"], diag)
	nodes, _ := diag["nodes"].([]any)
	edges, _ := diag["edges"].([]any)
	require.Len(t, nodes, 2)
	require.Len(t, edges, 1)

	node0 := nodes[0].(map[string]any)
	node1 := nodes[1].(map[string]any)
	assert.Equal(t, true, node0["is_start"])
	assert.EqualValues(t, 30, node0["sla_minutes"])
	assert.Equal(t, true, node1["is_terminal"])
	edge0 := edges[0].(map[string]any)
	assert.Equal(t, true, edge0["has_conditions"])
	assert.EqualValues(t, 1, edge0["action_count"])

	// 6. Core process engine loads and executes the plugin-authored process cleanly.
	procSvc := process.NewService(db)
	loaded, err := procSvc.LoadProcess(ctx, procID)
	require.NoError(t, err)
	assert.Equal(t, "Designer Process "+sfx, loaded.Process.Name)
	assert.Equal(t, act1ID, loaded.Process.Config.StartActivity)

	if genName, _ := repository.TicketNumberGeneratorInfo(); genName == "" {
		gen, gErr := ticketnumber.Resolve("DateChecksum", "10", nil)
		require.NoError(t, gErr)
		repository.SetTicketNumberGenerator(gen, ticketnumber.NewDBStore(db, "10"))
	}
	now := time.Now().UTC()
	ownerID := 1
	typeID := 1
	tkt := &models.Ticket{
		Title:             "Before Designer " + sfx,
		QueueID:           1,
		TypeID:            &typeID,
		TicketLockID:      1,
		TicketStateID:     1,
		TicketPriorityID:  4,
		UserID:            &ownerID,
		ResponsibleUserID: &ownerID,
		CreateBy:          1,
		ChangeBy:          1,
		CreateTime:        now,
		ChangeTime:        now,
	}
	require.NoError(t, repository.NewTicketRepository(db).Create(tkt))
	ticketID = tkt.ID

	status, err := procSvc.StartProcess(ctx, ticketID, procID, 1)
	require.NoError(t, err)
	require.NotNil(t, status.StepSLA)
	assert.Equal(t, 30, status.StepSLA.DeadlineMinutes)

	evalRes, err := procSvc.EvaluateAndAdvance(ctx, ticketID, 1)
	require.NoError(t, err)
	assert.True(t, evalRes.Stepped)
	assert.Equal(t, act2ID, evalRes.Status.ActivityEntityID)
	assert.True(t, evalRes.Status.IsComplete)

	var updatedTitle string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT title FROM ticket WHERE id = ?`), ticketID).Scan(&updatedTitle))
	assert.Equal(t, "Designer Approved "+sfx, updatedTitle)
}

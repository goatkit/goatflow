package ticketattributerelations

import (
	"context"
	"database/sql"
	"encoding/base64"
	"testing"
	"time"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"
)

func wave3RelationsDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(database.ConvertPlaceholders(`
		CREATE TABLE acl_ticket_attribute_relations (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			filename TEXT NOT NULL,
			attribute_1 TEXT NOT NULL,
			attribute_2 TEXT NOT NULL,
			acl_data TEXT NOT NULL,
			priority INTEGER NOT NULL,
			create_time DATETIME NOT NULL,
			create_by INTEGER NOT NULL,
			change_time DATETIME NOT NULL,
			change_by INTEGER NOT NULL
		)`))
	require.NoError(t, err)
	return db
}

func TestWave3RelationsCRUDSQLite(t *testing.T) {
	db := wave3RelationsDB(t)
	svc := NewService(db)
	ctx := context.Background()

	next, err := svc.GetNextPriority(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), next)
	opts, err := svc.GetPriorityOptions(ctx)
	require.NoError(t, err)
	assert.Equal(t, []int64{1}, opts)

	csvData := "Queue;DynamicField_Category\nSales;Quote\nSales;Opportunity\nSupport;Bug"
	id, err := svc.Create(ctx, &models.TicketAttributeRelation{
		Filename: "wave3_sales.csv", Attribute1: "Queue", Attribute2: "DynamicField_Category",
		ACLData: csvData, Priority: 1,
	}, 1)
	require.NoError(t, err)
	require.NotZero(t, id)

	// Create with a larger priority keeps sequential priorities.
	id2, err := svc.Create(ctx, &models.TicketAttributeRelation{
		Filename: "wave3_support.csv", Attribute1: "Queue", Attribute2: "DynamicField_Category",
		ACLData: "Queue;DynamicField_Category\nSupport;Feature", Priority: 2,
	}, 1)
	require.NoError(t, err)
	require.NotZero(t, id2)

	all, err := svc.GetAll(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, int64(1), all[0].Priority)
	assert.Equal(t, int64(2), all[1].Priority)
	assert.Len(t, all[0].Data, 3, "CSV data parsed on read")
	assert.Equal(t, "Sales", all[0].Data[0].Attribute1Value)

	byID, err := svc.GetByID(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, byID)
	assert.Equal(t, "wave3_sales.csv", byID.Filename)
	byName, err := svc.GetByFilename(ctx, "wave3_support.csv")
	require.NoError(t, err)
	require.NotNil(t, byName)
	assert.Equal(t, id2, byName.ID)
	if got, err := svc.GetByID(ctx, 99999); err != nil || got != nil {
		t.Fatalf("missing GetByID=%v %v", got, err)
	}
	if got, err := svc.GetByFilename(ctx, "nope.csv"); err != nil || got != nil {
		t.Fatalf("missing GetByFilename=%v %v", got, err)
	}
	exists, err := svc.FilenameExists(ctx, "wave3_sales.csv")
	require.NoError(t, err)
	assert.True(t, exists)
	exists, err = svc.FilenameExists(ctx, "absent.csv")
	require.NoError(t, err)
	assert.False(t, exists)

	next, err = svc.GetNextPriority(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(3), next)
	opts, err = svc.GetPriorityOptions(ctx)
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 2, 3}, opts)

	// Update filename only.
	require.NoError(t, svc.Update(ctx, id, map[string]interface{}{"filename": "wave3_renamed.csv"}, 1))
	if got, _ := svc.GetByID(ctx, id); got.Filename != "wave3_renamed.csv" {
		t.Fatalf("Update filename=%q", got.Filename)
	}
	// Update priority keeps sequential priorities (pre/post reorder).
	require.NoError(t, svc.Update(ctx, id, map[string]interface{}{"priority": 2}, 1))
	all, err = svc.GetAll(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, id, all[0].ID)
	assert.Equal(t, int64(1), all[0].Priority)
	assert.Equal(t, int64(2), all[1].Priority)

	// EvaluateRelations intersects allowed values across relations.
	eval, err := svc.EvaluateRelations(ctx, "Queue", "Sales")
	require.NoError(t, err)
	assert.Equal(t, []string{"Quote", "Opportunity"}, eval["DynamicField_Category"])
	// Support maps to Bug in the first relation and Feature in the
	// second; EvaluateRelations intersects, so no value survives.
	eval, err = svc.EvaluateRelations(ctx, "Queue", "Support")
	require.NoError(t, err)
	assert.Empty(t, eval["DynamicField_Category"], "intersection of Bug and Feature is empty")
	if eval, err := svc.EvaluateRelations(ctx, "OtherAttr", "x"); err != nil || len(eval) != 0 {
		t.Fatalf("unknown attribute eval=%v %v", eval, err)
	}

	// Reorder: put renamed relation first.
	require.NoError(t, svc.ReorderPriorities(ctx, []int64{id, id2}, 1))
	all, err = svc.GetAll(ctx)
	require.NoError(t, err)
	assert.Equal(t, id, all[0].ID)
	require.NoError(t, svc.ReorderPriorities(ctx, nil, 1), "empty reorder is a no-op")

	// Delete renumbers remaining priorities.
	require.NoError(t, svc.Delete(ctx, id))
	all, err = svc.GetAll(ctx)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, int64(1), all[0].Priority)

	// Cache refresh/clear.
	require.NoError(t, svc.RefreshCache(ctx))
	assert.Len(t, svc.cachedRelations, 1)
	svc.ClearCache()
	assert.Nil(t, svc.cachedRelations)

	// Closed DB service errors, not panics.
	closedDB, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	require.NoError(t, closedDB.Close())
	closedSvc := NewService(closedDB)
	_, err = closedSvc.GetAll(ctx)
	require.Error(t, err)
	_, err = closedSvc.GetNextPriority(ctx)
	require.Error(t, err)
	_, err = closedSvc.Create(ctx, &models.TicketAttributeRelation{Priority: 1}, 1)
	require.Error(t, err)
}

func TestWave3ParseUploadedExcelAndStorage(t *testing.T) {
	svc := NewService(nil)
	// Build a real XLSX in memory.
	f := excelize.NewFile()
	defer f.Close()
	_ = f.SetCellValue("Sheet1", "A1", "Queue")
	_ = f.SetCellValue("Sheet1", "B1", "DynamicField_Category")
	_ = f.SetCellValue("Sheet1", "A2", "Sales")
	_ = f.SetCellValue("Sheet1", "B2", "Quote")
	_ = f.SetCellValue("Sheet1", "A3", "-")
	_ = f.SetCellValue("Sheet1", "B3", "Empty")
	buf, err := f.WriteToBuffer()
	require.NoError(t, err)
	xlsx := buf.Bytes()

	attr1, attr2, pairs, err := svc.ParseUploadedFile("rel.xlsx", xlsx)
	require.NoError(t, err)
	assert.Equal(t, "Queue", attr1)
	assert.Equal(t, "DynamicField_Category", attr2)
	require.Len(t, pairs, 2)
	assert.Equal(t, "", pairs[1].Attribute1Value, "'-' means empty")
	assert.Equal(t, "Empty", pairs[1].Attribute2Value)

	// Storage round-trip: Excel is base64, CSV is verbatim.
	stored := svc.PrepareDataForStorage("rel.xlsx", xlsx)
	decoded, err := base64.StdEncoding.DecodeString(stored)
	require.NoError(t, err)
	assert.Equal(t, xlsx, decoded)
	assert.Equal(t, "Queue;X\nA;B", svc.PrepareDataForStorage("rel.csv", []byte("Queue;X\nA;B")))

	rel := &models.TicketAttributeRelation{Filename: "rel.xlsx", ACLData: stored}
	raw, err := svc.GetRawDataForDownload(rel)
	require.NoError(t, err)
	assert.Equal(t, xlsx, raw)
	relCSV := &models.TicketAttributeRelation{Filename: "rel.csv", ACLData: "Queue;X\nA;B"}
	raw, err = svc.GetRawDataForDownload(relCSV)
	require.NoError(t, err)
	assert.Equal(t, "Queue;X\nA;B", string(raw))

	// parseACLData via GetByID path is exercised in CRUD; here direct:
	parsed, err := svc.parseACLData("rel.xlsx", stored, "Queue", "DynamicField_Category")
	require.NoError(t, err)
	require.Len(t, parsed, 2)
	parsed, err = svc.parseACLData("rel.csv", "Queue;X\nA;B\nC;-", "Queue", "X")
	require.NoError(t, err)
	assert.Equal(t, "", parsed[1].Attribute2Value)
	parsed, err = svc.parseACLData("rel.csv", "", "Queue", "X")
	require.NoError(t, err)
	assert.Nil(t, parsed)
	_, err = svc.parseACLData("bad.xlsx", "not-base64!!", "Queue", "X")
	require.Error(t, err)

	// Excel upload errors.
	_, _, _, err = svc.ParseUploadedFile("bad.xlsx", []byte("not an excel file"))
	require.Error(t, err)
	_, _, _, err = svc.ParseUploadedFile("bad.csv", []byte(""))
	require.Error(t, err)
	_, _, _, err = svc.ParseUploadedFile("bad.csv", []byte("OnlyOneColumn"))
	require.Error(t, err)
	_, _, _, err = svc.ParseUploadedFile("bad.csv", []byte("Queue;Nope\nA;B"))
	require.Error(t, err, "second header must be a valid attribute")

	// CSV upload with a header-only file yields no pairs but valid attrs.
	attr1, attr2, pairs, err = svc.ParseUploadedFile("h.csv", []byte("Queue;DynamicField_Category"))
	require.NoError(t, err)
	assert.Equal(t, "Queue", attr1)
	assert.Equal(t, "DynamicField_Category", attr2)
	assert.Empty(t, pairs)
}

func TestWave3RelationsHelpers(t *testing.T) {
	assert.True(t, isExcelFilename("a.XLSX"))
	assert.True(t, isExcelFilename("a.xls"))
	assert.False(t, isExcelFilename("a.csv"))
	assert.Equal(t, []string{"b"}, intersectSlices([]string{"a", "b"}, []string{"b", "c"}))
	assert.Nil(t, intersectSlices([]string{"a"}, []string{"b"}))
	assert.Equal(t, []string{"a", "a"}, intersectSlices([]string{"a"}, []string{"a", "a"}))
	// WithLogger option installs the logger.
	svc := NewService(nil, WithLogger(nil))
	assert.Nil(t, svc.logger)
	assert.NotNil(t, svc)
	_ = time.Now()
}

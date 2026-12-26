package customfields

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWave2TypesHelpers(t *testing.T) {
	assert.Equal(t, []string{"increment", "append", "remove", "cas", "toggle"}, ValidFieldOps())
	assert.Equal(t, []string{"eq", "neq", "gt", "lt", "gte", "lte", "like", "in", "between", "near"}, ValidFilterOperators())
	assert.Equal(t, "val_text", StorageColumn(FieldText))
	assert.Equal(t, "val_int", StorageColumn(FieldInteger))
	assert.Equal(t, "val_int", StorageColumn(FieldBoolean))
	assert.Equal(t, "val_decimal", StorageColumn(FieldDecimal))
	assert.Equal(t, "val_date", StorageColumn(FieldDate))
	assert.Equal(t, "val_datetime", StorageColumn(FieldDateTime))
	assert.Equal(t, "val_json", StorageColumn(FieldMultiSelect))
	assert.Equal(t, "val_text", StorageColumn("unknown"))

	op, ok := AsFieldOp(FieldOp{Op: OpIncrement, Value: 1.0})
	require.True(t, ok)
	assert.Equal(t, OpIncrement, op.Op)
	op, ok = AsFieldOp(map[string]any{"op": "append", "value": "x", "floor": 1.5, "ceiling": 9})
	require.True(t, ok)
	assert.Equal(t, "x", op.Value)
	assert.Equal(t, 1.5, *op.Floor)
	assert.Equal(t, float64(9), *op.Ceiling)
	_, ok = AsFieldOp(map[string]any{"value": 1})
	assert.False(t, ok)
	_, ok = AsFieldOp(42)
	assert.False(t, ok)

	// fieldValueColumn returns nil for unset columns.
	fv := &FieldValue{}
	assert.Nil(t, fieldValueColumn(fv, "val_text"))
	s := "hello"
	fv.ValText = &s
	assert.Equal(t, "hello", fieldValueColumn(fv, "val_text"))

	// assignValue / extractValue round trip for text and integer.
	fv = &FieldValue{}
	require.NoError(t, assignValue(fv, FieldText, "abc"))
	assert.Equal(t, "abc", extractValue(FieldText, fv.ValText, fv.ValInt, fv.ValDecimal, fv.ValDecimal2, fv.ValDate, fv.ValDatetime, fv.ValJSON))
	require.Error(t, assignValue(&FieldValue{}, FieldText, 42))
	fv = &FieldValue{}
	require.NoError(t, assignValue(fv, FieldInteger, int64(7)))
	assert.Equal(t, int64(7), extractValue(FieldInteger, fv.ValText, fv.ValInt, fv.ValDecimal, fv.ValDecimal2, fv.ValDate, fv.ValDatetime, fv.ValJSON))

	assert.Equal(t, "lower_snake_case", toLowerSnake("LowerSnakeCase"))
	assert.Equal(t, "already_snake", toLowerSnake("already_snake"))
}

func TestWave2ToConverters(t *testing.T) {
	v, err := toInt64(int(42))
	require.NoError(t, err)
	assert.Equal(t, int64(42), v)
	v, err = toInt64(float64(7))
	require.NoError(t, err)
	assert.Equal(t, int64(7), v)
	_, err = toInt64("42")
	require.Error(t, err)
	f, err := toFloat64(int(3))
	require.NoError(t, err)
	assert.Equal(t, 3.0, f)
	_, err = toFloat64("1.5")
	require.Error(t, err)
	b, err := toBool("true")
	require.NoError(t, err)
	assert.True(t, b)
	b, err = toBool("0")
	require.NoError(t, err)
	assert.False(t, b)
	b, err = toBool("maybe")
	require.NoError(t, err)
	assert.False(t, b, "unrecognised string values are false, not an error")
	d, err := toDate("2026-01-02")
	require.NoError(t, err)
	assert.Equal(t, 2, d.Day())
	dt, err := toDateTime("2026-01-02T03:04:05Z")
	require.NoError(t, err)
	assert.Equal(t, 3, dt.Hour())
}

func TestWave2MigrateLegacyHelpers(t *testing.T) {
	// convertLegacyConfig maps a legacy field type to a new config blob.
	cfg, err := convertLegacyConfig("Text", []byte("MaxLength: 20\n"))
	if err != nil {
		t.Fatalf("convertLegacyConfig: %v", err)
	}
	require.NotNil(t, cfg)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(*cfg, &decoded))
	assert.Equal(t, float64(20), decoded["max_length"])
	empty, err := convertLegacyConfig("TextArea", []byte("Foo: bar\n"))
	require.NoError(t, err)
	assert.Nil(t, empty, "empty config is not stored")

	// tableExists against a real DB (skips when unavailable, like other tests).
	db := getTestDB(t)
	assert.True(t, tableExists(db, "gk_custom_field_def"))
	assert.False(t, tableExists(db, "wave2_no_such_table_xyz"))
}

func TestWave2AtomicOpsRealDB(t *testing.T) {
	db := getTestDB(t)
	repo := NewRepositoryWithDB(db)
	prefix := fmt.Sprintf("wave2_%d_", time.Now().UnixNano()%1000000)
	t.Cleanup(func() { cleanupTestFields(t, db, prefix) })

	mkDef := func(name, fieldType string) *FieldDef {
		def := &FieldDef{Name: prefix + name, Label: name, EntityType: EntityAgent, FieldType: fieldType, OwnerType: OwnerAdmin, ValidID: 1}
		id, err := repo.CreateDef(def, 1)
		require.NoError(t, err)
		def.ID = id
		return def
	}

	// Increment: insert on first use, then update; floor breach fails.
	counter := mkDef("counter", FieldInteger)
	require.NoError(t, repo.atomicIncrement(counter, 424242, &FieldOp{Op: OpIncrement, Value: 5.0}))
	require.NoError(t, repo.atomicIncrement(counter, 424242, &FieldOp{Op: OpIncrement, Value: 3.0}))
	vals, err := repo.GetValues(EntityAgent, 424242, []string{counter.Name})
	require.NoError(t, err)
	assert.Equal(t, int64(8), vals[counter.Name])
	floor := -1.0
	err = repo.atomicIncrement(counter, 424242, &FieldOp{Op: OpIncrement, Value: -20.0, Floor: &floor})
	require.ErrorContains(t, err, "breach")

	// CAS: succeeds only when the current value matches.
	require.NoError(t, repo.atomicCAS(counter, 424242, &FieldOp{Op: OpCAS, Expect: int64(8), Value: int64(10)}))
	require.Error(t, repo.atomicCAS(counter, 424242, &FieldOp{Op: OpCAS, Expect: int64(8), Value: int64(11)}))
	vals, err = repo.GetValues(EntityAgent, 424242, []string{counter.Name})
	require.NoError(t, err)
	assert.Equal(t, int64(10), vals[counter.Name])

	// Toggle: insert as true, then flip.
	flag := mkDef("flag", FieldBoolean)
	require.NoError(t, repo.atomicToggle(flag, 424243))
	vals, err = repo.GetValues(EntityAgent, 424243, []string{flag.Name})
	require.NoError(t, err)
	assert.Equal(t, true, vals[flag.Name])
	require.NoError(t, repo.atomicToggle(flag, 424243))
	vals, err = repo.GetValues(EntityAgent, 424243, []string{flag.Name})
	require.NoError(t, err)
	assert.Equal(t, false, vals[flag.Name])

	// Append / Remove on a multi-select value; append is idempotent.
	tags := mkDef("tags", FieldMultiSelect)
	require.NoError(t, repo.atomicAppend(tags, 424244, &FieldOp{Op: OpAppend, Value: "red"}))
	require.NoError(t, repo.atomicAppend(tags, 424244, &FieldOp{Op: OpAppend, Value: "red"}))
	require.NoError(t, repo.atomicAppend(tags, 424244, &FieldOp{Op: OpAppend, Value: "blue"}))
	require.Error(t, repo.atomicAppend(tags, 424244, &FieldOp{Op: OpAppend, Value: 42}))
	require.NoError(t, repo.atomicRemove(tags, 424244, &FieldOp{Op: OpRemove, Value: "red"}))
	require.NoError(t, repo.atomicRemove(tags, 424244, &FieldOp{Op: OpRemove, Value: "absent"}))
	vals, err = repo.GetValues(EntityAgent, 424244, []string{tags.Name})
	require.NoError(t, err)
	assert.Equal(t, []string{"blue"}, vals[tags.Name])

	// atomicUpdate dispatch: unknown op errors.
	require.Error(t, repo.atomicUpdate(counter, 424242, &FieldOp{Op: "explode"}))

	// getDefsByNames returns only active defs by name.
	defs, err := repo.getDefsByNames(EntityAgent, []string{counter.Name, "no_such_name"})
	require.NoError(t, err)
	require.Len(t, defs, 1)
	assert.Equal(t, counter.ID, defs[counter.Name].ID)

	// upsertValue clears when value is nil.
	require.NoError(t, repo.upsertValue(counter, 424245, int64(1)))
	require.NoError(t, repo.upsertValue(counter, 424245, nil))
	vals, err = repo.GetValues(EntityAgent, 424245, []string{counter.Name})
	require.NoError(t, err)
	_, present := vals[counter.Name]
	assert.False(t, present)
}

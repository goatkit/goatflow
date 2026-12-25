package api

import (
	"database/sql"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Functional tests for BuildDynamicFieldFilterSQL: every operator must match
// exactly the tickets whose dynamic field value satisfies it, executed against
// the real database through the generated WHERE fragment.

type dfFilterFixture struct {
	db     *sql.DB
	text   int // field id
	cb     int // field id
	date   int // field id
	empt   int // field id
	t1, t2 int
}

func newDFFilterFixture(t *testing.T) dfFilterFixture {
	t.Helper()
	db := isolatedDB(t)
	sfx := fmt.Sprintf("%d", time.Now().UnixNano())
	mk := func(name, ftype string) int {
		id, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
			INSERT INTO dynamic_field (internal_field, name, label, field_order, field_type, object_type, config, valid_id, create_time, create_by, change_time, change_by)
			VALUES (0, ?, ?, 100, ?, 'Ticket', ?, 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`),
			name, name, ftype, []byte("DefaultValue: \"\""))
		require.NoError(t, err)
		return int(id)
	}
	f := dfFilterFixture{db: db}
	f.text = mk("DFSqlFltTxt"+sfx, DFTypeText)
	f.cb = mk("DFSqlFltCb"+sfx, DFTypeCheckbox)
	f.date = mk("DFSqlFltDate"+sfx, DFTypeDate)
	f.empt = mk("DFSqlFltEmp"+sfx, DFTypeText)

	queueID, _ := createIsolatedQueue(t, "dfsqlq")
	f.t1, _ = coverInsertTicket(t, db, queueID, coverStateIDByType(t, db, "new"))
	f.t2, _ = coverInsertTicket(t, db, queueID, coverStateIDByType(t, db, "new"))

	val := func(fieldID, objectID int, col, value string) {
		_, err := db.Exec(database.ConvertPlaceholders(
			fmt.Sprintf("INSERT INTO dynamic_field_value (field_id, object_id, %s) VALUES (?, ?, ?)", col)),
			fieldID, objectID, value)
		require.NoError(t, err)
	}
	val(f.text, f.t1, "value_text", "alpha")
	val(f.text, f.t2, "value_text", "beta")
	val(f.cb, f.t1, "value_int", "1")
	val(f.cb, f.t2, "value_int", "0")
	val(f.date, f.t1, "value_date", "2026-01-15 00:00:00")
	val(f.date, f.t2, "value_date", "2026-06-15 00:00:00")
	val(f.empt, f.t1, "value_text", "x")
	val(f.empt, f.t2, "value_text", "")

	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(
			`DELETE FROM dynamic_field_value WHERE field_id IN (?, ?, ?, ?)`), f.text, f.cb, f.date, f.empt)
		_, _ = db.Exec(database.ConvertPlaceholders(
			`DELETE FROM dynamic_field WHERE id IN (?, ?, ?, ?)`), f.text, f.cb, f.date, f.empt)
	})
	return f
}

// runFilter executes the built fragment against the two fixture tickets and
// returns the matching ticket ids sorted.
func (f dfFilterFixture) runFilter(t *testing.T, filters []DynamicFieldFilter) []int {
	t.Helper()
	frag, args, err := BuildDynamicFieldFilterSQL(filters, 0)
	require.NoError(t, err)
	// Scope to the fixture tickets: NOT EXISTS-style operators (empty) also
	// match every seeded ticket that carries no value for the field.
	query := "SELECT t.id FROM ticket t WHERE t.id IN (?, ?)" + frag + " ORDER BY t.id"
	rows, err := f.db.Query(database.ConvertPlaceholders(query), append([]interface{}{f.t1, f.t2}, args...)...)
	require.NoError(t, err, "query: %s", query)
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		require.NoError(t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(t, rows.Err())
	sort.Ints(ids)
	return ids
}

func TestBuildDynamicFieldFilterSQLOperators(t *testing.T) {
	f := newDFFilterFixture(t)

	// No filters → no fragment.
	frag, args, err := BuildDynamicFieldFilterSQL(nil, 0)
	require.NoError(t, err)
	assert.Empty(t, frag)
	assert.Empty(t, args)

	cases := []struct {
		name    string
		filter  DynamicFieldFilter
		wantIDs []int
	}{
		{"eq text", DynamicFieldFilter{FieldName: fieldNameOf(t, f.db, f.text), Operator: "eq", Value: "alpha"}, []int{f.t1}},
		{"eq text miss", DynamicFieldFilter{FieldName: fieldNameOf(t, f.db, f.text), Operator: "eq", Value: "gamma"}, nil},
		{"empty operator defaults to eq", DynamicFieldFilter{FieldName: fieldNameOf(t, f.db, f.text), Operator: "", Value: "beta"}, []int{f.t2}},
		{"ne", DynamicFieldFilter{FieldName: fieldNameOf(t, f.db, f.text), Operator: "ne", Value: "alpha"}, []int{f.t2}},
		{"contains", DynamicFieldFilter{FieldName: fieldNameOf(t, f.db, f.text), Operator: "contains", Value: "a"}, []int{f.t1, f.t2}},
		{"checkbox checked", DynamicFieldFilter{FieldID: f.cb, Operator: "eq", Value: "1"}, []int{f.t1}},
		{"checkbox unchecked", DynamicFieldFilter{FieldID: f.cb, Operator: "eq", Value: "0"}, []int{f.t2}},
		{"gt date", DynamicFieldFilter{FieldID: f.date, Operator: "gt", Value: "2026-03-01 00:00:00"}, []int{f.t2}},
		{"lt date", DynamicFieldFilter{FieldID: f.date, Operator: "lt", Value: "2026-03-01 00:00:00"}, []int{f.t1}},
		{"gte date", DynamicFieldFilter{FieldID: f.date, Operator: "gte", Value: "2026-01-15 00:00:00"}, []int{f.t1, f.t2}},
		{"lte date", DynamicFieldFilter{FieldID: f.date, Operator: "lte", Value: "2026-01-15 00:00:00"}, []int{f.t1}},
		{"in", DynamicFieldFilter{FieldName: fieldNameOf(t, f.db, f.text), Operator: "in", Value: "alpha, gamma"}, []int{f.t1}},
		{"notin", DynamicFieldFilter{FieldName: fieldNameOf(t, f.db, f.text), Operator: "notin", Value: "alpha"}, []int{f.t2}},
		{"empty", DynamicFieldFilter{FieldID: f.empt, Operator: "empty"}, []int{f.t2}},
		{"notempty", DynamicFieldFilter{FieldID: f.empt, Operator: "notempty"}, []int{f.t1}},
		{"unknown operator falls back to eq", DynamicFieldFilter{FieldName: fieldNameOf(t, f.db, f.text), Operator: "bogus", Value: "beta"}, []int{f.t2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.wantIDs, f.runFilter(t, []DynamicFieldFilter{tc.filter}))
		})
	}

	// Unknown field name is skipped: no fragment, no args.
	frag, args, err = BuildDynamicFieldFilterSQL([]DynamicFieldFilter{{FieldName: "DFNoSuchField", Operator: "eq", Value: "x"}}, 0)
	require.NoError(t, err)
	assert.Empty(t, frag)
	assert.Empty(t, args)

	// Multiple filters are ANDed.
	ids := f.runFilter(t, []DynamicFieldFilter{
		{FieldID: f.cb, Operator: "eq", Value: "1"},
		{FieldID: f.date, Operator: "lt", Value: "2026-03-01 00:00:00"},
	})
	assert.Equal(t, []int{f.t1}, ids)
}

func fieldNameOf(t *testing.T, db *sql.DB, fieldID int) string {
	t.Helper()
	var name string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT name FROM dynamic_field WHERE id = ?`), fieldID).Scan(&name))
	return name
}

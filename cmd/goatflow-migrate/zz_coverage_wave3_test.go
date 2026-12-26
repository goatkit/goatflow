package main

import (
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWave3SourceDriverAndIdent(t *testing.T) {
	d, ds := sourceDriver("mysql://user:pw@tcp(h:3306)/otrs")
	assert.Equal(t, "mysql", d)
	assert.Equal(t, "user:pw@tcp(h:3306)/otrs", ds)
	d, _ = sourceDriver("user:pw@tcp(h:3306)/otrs")
	assert.Equal(t, "mysql", d)
	d, _ = sourceDriver("user:pw@unix(/sock)/otrs")
	assert.Equal(t, "mysql", d)
	d, ds = sourceDriver("postgres://u:p@h/db")
	assert.Equal(t, "postgres", d)
	assert.Equal(t, "postgres://u:p@h/db", ds)
	// ident quotes per dialect and doubles embedded quotes.
	assert.Equal(t, "`we``ird`", (&dbSource{driver: "mysql"}).ident("we`ird"))
	assert.Equal(t, `"we""ird"`, (&dbSource{driver: "postgres"}).ident(`we"ird`))
	// rows() on unknown table is a no-op, not an error.
	require.NoError(t, (&dbSource{tabs: map[string]*sourceTable{}}).rows("nope", func([]string, []dumpValue) error { return assertAnError() }))
	// openSource both/neither.
	_, err := openSource("postgres://x", "file.sql")
	require.ErrorContains(t, err, "not both")
	_, err = openSource("", "")
	require.Error(t, err)
	_, err = openSource("", "/nonexistent/dump.sql")
	require.Error(t, err)
}

func assertAnError() error { return nil }

func TestWave3PlanHelpers(t *testing.T) {
	assert.Equal(t, "merge", merge("t", "name").mode.String())
	assert.Equal(t, "replace", replace("t").mode.String())
	assert.Equal(t, "import", data("t").mode.String())
	assert.Equal(t, "sysconfig", tablePlan{mode: modeSysconfig}.mode.String())
	assert.Equal(t, "skip", skip("t", "why").mode.String())
	assert.Equal(t, "goatflow", goatflowOnly("t").mode.String())
	assert.Equal(t, "goatflow", tablePlan{mode: tableMode(99)}.mode.String())
	p, ok := planFor("users")
	require.True(t, ok)
	assert.Equal(t, modeMerge, p.mode)
	_, ok = planFor("not-a-table")
	assert.False(t, ok)
	assert.True(t, tablePlan{mode: modeData}.imported())
	assert.True(t, tablePlan{mode: modeSysconfig}.imported())
	assert.False(t, tablePlan{mode: modeSkip}.imported())
	assert.False(t, tablePlan{mode: modeGoatFlow}.imported())
	assert.Equal(t, "id", merge("t", "login").key)
	assert.Equal(t, "login", merge("t", "login").unique)
}

func TestWave3TargetTableAndImportOrder(t *testing.T) {
	tt := &targetTable{columns: []string{"id", "create_by", "name"}, refs: map[string]string{"create_by": "users", "name": "users"}}
	assert.True(t, tt.has("id"))
	assert.False(t, tt.has("missing"))
	assert.Equal(t, []string{"create_by", "name"}, tt.selfRefs("users"))
	assert.Empty(t, tt.selfRefs("groups"))
	// users first, then dependents in FK order.
	schema := targetSchema{
		"users":   {columns: []string{"id"}, refs: map[string]string{}},
		"groups":  {columns: []string{"id"}, refs: map[string]string{}},
		"ticket":  {columns: []string{"id", "create_by"}, refs: map[string]string{"create_by": "users", "queue_id": "queue"}},
		"queue":   {columns: []string{"id"}, refs: map[string]string{}},
		"unknown": nil,
	}
	order, err := importOrder([]tablePlan{{name: "ticket"}, {name: "users"}, {name: "queue"}, {name: "groups"}, {name: "unknown"}}, schema)
	require.NoError(t, err)
	require.Len(t, order, 5)
	assert.Equal(t, "users", order[0].name)
	// ticket must come after queue (and users).
	idx := map[string]int{}
	for i, p := range order {
		idx[p.name] = i
	}
	assert.Greater(t, idx["ticket"], idx["queue"])
	assert.Greater(t, idx["ticket"], idx["users"])
	// Cycle detection.
	cyc := targetSchema{
		"a": {refs: map[string]string{"b_id": "b"}},
		"b": {refs: map[string]string{"a_id": "a"}},
	}
	_, err = importOrder([]tablePlan{{name: "a"}, {name: "b"}}, cyc)
	require.ErrorContains(t, err, "cycle")
}

func TestWave3TicketNumberParsing(t *testing.T) {
	uid, n, ok := parseTicketNumber("AutoIncrement", "10", "100234")
	assert.True(t, ok)
	assert.Equal(t, "10", uid)
	assert.Equal(t, int64(234), n)
	_, _, ok = parseTicketNumber("AutoIncrement", "10", "200234")
	assert.False(t, ok)
	_, _, ok = parseTicketNumber("AutoIncrement", "10", "10abc")
	assert.False(t, ok)
	uid, n, ok = parseTicketNumber("Date", "10", "2026011510234")
	assert.True(t, ok)
	assert.Equal(t, "10_20260115", uid)
	assert.Equal(t, int64(234), n)
	uid, n, ok = parseTicketNumber("DateChecksum", "10", "20260115102345")
	assert.True(t, ok)
	assert.Equal(t, "10_20260115", uid)
	assert.Equal(t, int64(234), n) // trailing checksum digit stripped
	_, _, ok = parseTicketNumber("Date", "10", "2026130110234") // invalid month
	assert.False(t, ok)
	_, _, ok = parseTicketNumber("Date", "10", "short")
	assert.False(t, ok)
	_, _, ok = parseTicketNumber("Bogus", "10", "1001")
	assert.False(t, ok)
	assert.Equal(t, "10", otrsYAMLScalar("--- 10\n"))
	assert.Equal(t, "10", otrsYAMLScalar("--- '10'"))
	assert.Equal(t, `hi`, otrsYAMLScalar(`--- "hi"`))
	assert.Equal(t, "plain", otrsYAMLScalar("plain"))
	assert.Equal(t, "", otrsYAMLScalar(""))
}

func TestWave3MysqlDumpOpenAndRows(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "dump.sql")
	content := "CREATE TABLE `users` (\n  `id` int,\n  `login` varchar(64)\n);\nINSERT INTO `users` (`id`,`login`) VALUES (1,'alice'),(2,'bob');\nINSERT INTO `users` VALUES (3,'carol');\n"
	require.NoError(t, os.WriteFile(plain, []byte(content), 0o600))
	d, err := openMySQLDump(plain)
	require.NoError(t, err)
	assert.Equal(t, "mysqldump file "+plain, d.describe())
	tables := d.tables()
	require.Contains(t, tables, "users")
	assert.Equal(t, []string{"id", "login"}, tables["users"].columns)
	var rows [][]dumpValue
	require.NoError(t, d.rows("users", func(columns []string, row []dumpValue) error {
		assert.Equal(t, []string{"id", "login"}, columns)
		rows = append(rows, row)
		return nil
	}))
	require.Len(t, rows, 3)
	assert.Equal(t, "carol", string(rows[2][1].data))
	require.NoError(t, d.rows("missing", func([]string, []dumpValue) error { return assertAnError() }))
	n, err := d.count("users")
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	assert.NotNil(t, d.table("fresh")) // lazily created empty entry
	require.NoError(t, d.Close())
	// Gzipped dump decompresses.
	gzPath := filepath.Join(dir, "dump.sql.gz")
	f, err := os.Create(gzPath)
	require.NoError(t, err)
	gw := gzip.NewWriter(f)
	_, err = gw.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, gw.Close())
	require.NoError(t, f.Close())
	d2, err := openMySQLDump(gzPath)
	require.NoError(t, err)
	assert.Contains(t, d2.tables(), "users")
	require.NoError(t, d2.Close())
	// Missing file.
	_, err = openMySQLDump(filepath.Join(dir, "nope.sql"))
	require.Error(t, err)
	// decompressDump rejects non-gzip input.
	_, _, err = decompressDump(mustOpen(t, plain), plain)
	require.Error(t, err)
}

func mustOpen(t *testing.T, p string) *os.File {
	t.Helper()
	f, err := os.Open(p)
	require.NoError(t, err)
	return f
}

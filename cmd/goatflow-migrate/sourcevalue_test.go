package main

import (
	"testing"
	"time"
)

func TestDBSourceDescribeAndTables(t *testing.T) {
	tabs := map[string]*sourceTable{"ticket": {columns: []string{"id"}}}
	s := &dbSource{driver: "postgres", name: "otrs", tabs: tabs}
	if got := s.describe(); got != "postgres database otrs" {
		t.Errorf("describe = %q", got)
	}
	got := s.tables()
	if len(got) != 1 || len(got["ticket"].columns) != 1 {
		t.Errorf("tables = %v", got)
	}
}

func TestSourceDriver(t *testing.T) {
	cases := []struct{ dsn, driver, source string }{
		{"mysql://user:pw@tcp(h:3306)/db", "mysql", "user:pw@tcp(h:3306)/db"},
		{"user:pw@tcp(h:3306)/db", "mysql", "user:pw@tcp(h:3306)/db"},
		{"root@unix(/run/mysqld/mysqld.sock)/db", "mysql", "root@unix(/run/mysqld/mysqld.sock)/db"},
		{"postgres://u:p@h:5432/db", "postgres", "postgres://u:p@h:5432/db"},
		{"host=h port=5432 user=u dbname=d", "postgres", "host=h port=5432 user=u dbname=d"},
	}
	for _, tc := range cases {
		driver, source := sourceDriver(tc.dsn)
		if driver != tc.driver || source != tc.source {
			t.Errorf("sourceDriver(%q) = %q, %q; want %q, %q", tc.dsn, driver, source, tc.driver, tc.source)
		}
	}
}

func TestSourceValue(t *testing.T) {
	// The []byte case must copy: the import owns the value, not the driver.
	raw := []byte{1, 2, 3}
	v := sourceValue(raw)
	raw[0] = 9
	if len(v.data) != 3 || v.data[0] != 1 {
		t.Errorf("[]byte value = %v, want a copy", v.data)
	}

	cases := []struct {
		in   interface{}
		null bool
		want string
	}{
		{nil, true, ""},
		{"str", false, "str"},
		{int64(42), false, "42"},
		{float64(1.5), false, "1.5"},
		{float64(2), false, "2"},
		{true, false, "1"},
		{false, false, "0"},
		{int(7), false, "7"}, // unlisted driver types go through fmt.Sprint
		{time.Date(2025, 11, 30, 10, 0, 0, 0, time.UTC), false, "2025-11-30 10:00:00"},
		{time.Date(2025, 11, 30, 10, 0, 0, 123456789, time.UTC), false, "2025-11-30 10:00:00.123456"},
	}
	for _, tc := range cases {
		got := sourceValue(tc.in)
		if got.null != tc.null || string(got.data) != tc.want {
			t.Errorf("sourceValue(%#v) = null:%v %q; want null:%v %q", tc.in, got.null, string(got.data), tc.null, tc.want)
		}
	}
}

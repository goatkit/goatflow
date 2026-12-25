package main

import (
	"strings"
	"testing"
	"time"
)

func TestParseCallArgs(t *testing.T) {
	a := parseCallArgs(`{"range":"30d","limit":25,"_user_id":42,"_is_admin":true}`)
	if a.Range != "30d" || a.Limit != float64(25) || a.UserID != float64(42) || !a.IsAdmin {
		t.Fatalf("parsed %+v", a)
	}
	// Malformed JSON yields a zero value, not a panic.
	if got := parseCallArgs("{oops"); got != (callArgs{}) {
		t.Fatalf("malformed args: %+v", got)
	}
	if got := parseCallArgs(""); got != (callArgs{}) {
		t.Fatalf("empty args: %+v", got)
	}
}

func TestScopeAndQueueFilter(t *testing.T) {
	if sc := (callArgs{IsAdmin: true, UserID: float64(7)}).scope(); !sc.admin || sc.userID != 7 {
		t.Fatalf("admin scope: %+v", sc)
	}
	if sc := (callArgs{UserID: "9"}).scope(); sc.admin || sc.userID != 9 {
		t.Fatalf("string user id scope: %+v", sc)
	}
	if f, args := (scope{admin: true}).queueFilter(); f != "" || args != nil {
		t.Fatalf("admin filter = %q %v", f, args)
	}
	// Unidentified callers see nothing.
	if f, args := (scope{}).queueFilter(); f != " AND 1=0" || args != nil {
		t.Fatalf("anon filter = %q %v", f, args)
	}
	if f, _ := (scope{userID: -3}).queueFilter(); f != " AND 1=0" {
		t.Fatalf("negative user filter = %q", f)
	}
	f, args := (scope{userID: 5}).queueFilter()
	if len(args) != 2 || args[0] != 5 || args[1] != 5 {
		t.Fatalf("agent filter args = %v", args)
	}
	if !strings.Contains(f, "group_user") || !strings.Contains(f, "role_user") || !strings.Contains(f, "'rw'") {
		t.Fatalf("agent filter missing rw branches: %s", f)
	}
}

func TestParseRange(t *testing.T) {
	r, err := parseRange("30d", statRanges, "all")
	if err != nil || r != (dateRange{name: "30d", days: 30}) {
		t.Fatalf("30d: %+v %v", r, err)
	}
	// Empty / non-string fall back to the default.
	for _, v := range []any{"", nil, 42, float64(30)} {
		if r, err := parseRange(v, statRanges, "all"); err != nil || r.days != 0 {
			t.Fatalf("default for %v: %+v %v", v, r, err)
		}
	}
	// Unknown range is a 400 requestError naming the value.
	_, err = parseRange("13d", statRanges, "all")
	re, ok := err.(*requestError)
	if !ok || re.code != "invalid_range" || re.status != 400 || !strings.Contains(re.message, "13d") {
		t.Fatalf("invalid range err: %#v", err)
	}
	// A range allowed for one route but not another is rejected there.
	if _, err := parseRange("365d", map[string]int{"7d": 7, "30d": 30, "90d": 90}, "30d"); err == nil {
		t.Fatal("365d accepted by timeline allowed set")
	}
}

func TestDateRangeFilter(t *testing.T) {
	now := time.Date(2026, 12, 25, 13, 45, 30, 0, time.UTC)
	if f, args := (dateRange{name: "all"}).filter("t.create_time", now); f != "" || args != nil {
		t.Fatalf("all filter = %q %v", f, args)
	}
	f, args := (dateRange{name: "7d", days: 7}).filter("t.create_time", now)
	if f != " AND t.create_time >= ?" || len(args) != 1 || args[0] != "2026-12-18 13:45:30" {
		t.Fatalf("7d filter = %q %v", f, args)
	}
	// Leap-year boundary: 2024-03-01 minus 30 days is 2024-01-31.
	now = time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	_, args = (dateRange{days: 30}).filter("c", now)
	if args[0] != "2024-01-31 00:00:00" {
		t.Fatalf("leap filter arg = %v", args[0])
	}
}

func TestConversions(t *testing.T) {
	cases := []struct {
		in   any
		want int
	}{
		{float64(42.9), 42}, {float64(-1.5), -1}, {int(7), 7}, {int64(-3), -3},
		{"42", 42}, {"42.9", 42}, {" 42 ", 0}, {"-12", -12}, {"", 0}, {"abc", 0},
		{nil, 0}, {true, 0}, {[]any{1}, 0},
	}
	for _, c := range cases {
		if got := toInt(c.in); got != c.want {
			t.Errorf("toInt(%#v) = %d, want %d", c.in, got, c.want)
		}
	}
	// Note: " 42 " is not trimmed by toInt (strconv.Atoi fails, ParseFloat
	// also fails on surrounding spaces) — pinned as current behaviour.
	for in, want := range map[any]float64{
		float64(1.5): 1.5, int(3): 3, int64(4): 4, "2.5": 2.5, "bad": 0, nil: 0, true: 0,
	} {
		if got := toFloat(in); got != want {
			t.Errorf("toFloat(%#v) = %v, want %v", in, got, want)
		}
	}
	if toStr(nil) != "" || toStr("x") != "x" || toStr(42) != "42" {
		t.Fatal("toStr mismatch")
	}
}

func TestEscAndPersonName(t *testing.T) {
	if got := esc(`<script>"x"&'y'`); got != `&lt;script&gt;&#34;x&#34;&amp;&#39;y&#39;` {
		t.Fatalf("esc = %q", got)
	}
	if got := esc(nil); got != "" {
		t.Fatalf("esc(nil) = %q", got)
	}
	if got := personName("  Jane Doe "); got != "Jane Doe" {
		t.Fatalf("personName = %q", got)
	}
}

func TestWallAndStartOfDay(t *testing.T) {
	loc := time.FixedZone("TEST", 2*3600)
	tm := time.Date(2026, 1, 2, 3, 4, 5, 0, loc)
	if got := wall(tm); got != "2026-01-02 03:04:05" {
		t.Fatalf("wall = %q", got)
	}
	if got := startOfDay(tm); got != time.Date(2026, 1, 2, 0, 0, 0, 0, loc) {
		t.Fatalf("startOfDay = %v", got)
	}
}

func TestParseRecentLimit(t *testing.T) {
	for in, want := range map[any]int{
		nil: 10, float64(1): 1, float64(50): 50, float64(25): 25, "30": 30,
	} {
		got, err := parseRecentLimit(callArgs{Limit: in})
		if err != nil || got != want {
			t.Fatalf("parseRecentLimit(%#v) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []any{float64(0), float64(51), float64(-1), "abc", float64(100)} {
		_, err := parseRecentLimit(callArgs{Limit: bad})
		re, ok := err.(*requestError)
		if !ok || re.code != "invalid_limit" || re.status != 400 {
			t.Fatalf("parseRecentLimit(%#v) err = %#v", bad, err)
		}
	}
}

func TestHoursAndSLARate(t *testing.T) {
	if hours(90) != "1.5" || hours(0) != "0.0" || hours(61) != "1.0" {
		t.Fatalf("hours: %q %q %q", hours(90), hours(0), hours(61))
	}
	if slaRate(0, 0) != 0 || slaRate(0, 5) != 0 {
		t.Fatal("slaRate with zero total must not panic / divide")
	}
	if slaRate(4, 1) != 75 || slaRate(3, 1) != 66 || slaRate(10, 10) != 0 || slaRate(10, 0) != 100 {
		t.Fatalf("slaRate values wrong")
	}
}

package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/goatkit/goatflow/internal/platform/plugin"
)

func TestWave4DashboardRegistrationAndLifecycle(t *testing.T) {
	p := NewDashboardPlugin()
	if p == nil {
		t.Fatal("nil plugin")
	}
	reg := p.GKRegister()
	if reg.Name != "dashboard-core" || len(reg.Widgets) != 2 {
		t.Errorf("registration = %+v", reg)
	}
	if reg.Widgets[0].Handler != "widget_recent_tickets" || reg.Widgets[1].Handler != "widget_queue_status" {
		t.Errorf("widget handlers = %+v", reg.Widgets)
	}
	if err := p.Init(context.Background(), plugin.NewDefaultHostAPI()); err != nil {
		t.Fatal(err)
	}
	if err := p.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Call(context.Background(), "nope", nil); err == nil {
		t.Error("expected unknown function error")
	}
	// Unauthenticated widgets must return empty HTML without touching DB.
	for _, fn := range []string{"widget_recent_tickets", "widget_queue_status"} {
		out, err := p.Call(context.Background(), fn, json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("%s unauth: %v", fn, err)
		}
		if len(out) == 0 {
			t.Errorf("%s empty output", fn)
		}
	}
	// Nil-host Shutdown is safe.
	if err := NewDashboardPlugin().Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestWave4CoreHelpers(t *testing.T) {
	if got := widgetArgsUserID(nil); got != 0 {
		t.Errorf("nil args = %d", got)
	}
	if got := widgetArgsUserID(json.RawMessage(`{"_user_id": 7}`)); got != 7 {
		t.Errorf("numeric user = %d", got)
	}
	if got := widgetArgsUserID(json.RawMessage(`{"_user_id": "9"}`)); got != 9 {
		t.Errorf("string user = %d", got)
	}
	if got := widgetArgsUserID(json.RawMessage(`bad`)); got != 0 {
		t.Errorf("bad json = %d", got)
	}
	if toString(nil) != "" || toString([]byte("x")) != "x" || toString(42) != "42" {
		t.Error("toString")
	}
	if toInt(nil) != 0 || toInt(int64(5)) != 5 || toInt(3.9) != 3 || toInt([]byte("12")) != 12 || toInt("8") != 8 || toInt(true) != 0 {
		t.Error("toInt")
	}
	if !toTime(nil).IsZero() || toTime("bad").IsZero() == false {
		t.Error("toTime nil/bad")
	}
	parsed := toTime("2026-12-26T10:00:00Z")
	if parsed.Year() != 2026 {
		t.Errorf("toTime parsed = %v", parsed)
	}
	if toTime(parsed) != parsed {
		t.Error("toTime passthrough")
	}
	if formatTimeAgo(time.Time{}) != "" {
		t.Error("zero time ago")
	}
	if got := formatTimeAgo(time.Now().Add(-30 * time.Second)); got != "just now" {
		t.Errorf("just now = %q", got)
	}
	if got := formatTimeAgo(time.Now().Add(-90 * time.Second)); got != "1 min ago" {
		t.Errorf("1 min = %q", got)
	}
	if got := formatTimeAgo(time.Now().Add(-5 * time.Minute)); got != "5 mins ago" {
		t.Errorf("mins = %q", got)
	}
	if got := formatTimeAgo(time.Now().Add(-2 * time.Hour)); got != "2 hours ago" {
		t.Errorf("hrs = %q", got)
	}
	if got := formatTimeAgo(time.Now().Add(-48 * time.Hour)); !strings.Contains(got, "day") {
		t.Errorf("days = %q", got)
	}
	if got := formatTimeAgo(time.Now().Add(-400 * 24 * time.Hour)); !strings.Contains(got, "days ago") {
		t.Errorf("far days = %q", got)
	}
	if escapeHTML(`<a href="x">&'`) != `&lt;a href=&quot;x&quot;&gt;&amp;&#39;` {
		t.Errorf("escape = %q", escapeHTML(`<a href="x">&'`))
	}
	for _, st := range []string{"new", "open", "pending", "closed", "other"} {
		b := statusBadge(3, st)
		if !strings.Contains(b, "3") {
			t.Errorf("badge %s = %q", st, b)
		}
	}
}

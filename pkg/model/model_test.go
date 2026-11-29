package model

import (
	"encoding/json"
	"strings"
	"testing"
)

func obj(t *testing.T, s string) map[string]any {
	t.Helper()
	var o map[string]any
	if err := json.Unmarshal([]byte(s), &o); err != nil {
		t.Fatal(err)
	}
	return o
}

func TestGroupFrom(t *testing.T) {
	g, err := GroupFrom(obj(t, `{
		"id":"g1","error_class":"TypeError","message":"x is undefined","context":"/reservas",
		"severity":"error","status":"open","release_stages":["production","development"],
		"first_seen":"2026-11-20T00:00:00Z","first_seen_unfiltered":"2026-11-01T00:00:00Z",
		"last_seen":"2026-11-28T10:00:00.123Z","events":42,"users":7}`), "p1", "https://app.bugsnag.com/bogy/api/")
	if err != nil {
		t.Fatal(err)
	}
	if g.ErrorClass != "TypeError" || g.Status != "open" || g.EventsTotal != 42 || g.UsersTotal != 7 {
		t.Fatalf("%+v", g)
	}
	if g.FirstSeen.Format("2006-01-02") != "2026-11-01" {
		t.Fatalf("debió preferir first_seen_unfiltered: %v", g.FirstSeen)
	}
	if g.LastSeen == nil || g.LastSeen.Hour() != 10 {
		t.Fatalf("last_seen: %v", g.LastSeen)
	}
	if g.HTMLURL != "https://app.bugsnag.com/bogy/api/errors/g1" {
		t.Fatal(g.HTMLURL)
	}
	if len(g.ReleaseStages) != 2 {
		t.Fatal(g.ReleaseStages)
	}
}

func TestEventFromQuitaLasIP(t *testing.T) {
	o := obj(t, `{
		"id":"e1","error_id":"g1","received_at":"2026-11-28T10:00:00Z","context":"GET /x",
		"severity":"error","unhandled":true,
		"exceptions":[{"errorClass":"TypeError","message":"boom","stacktrace":[]}],
		"app":{"releaseStage":"production","version":"1.2.0"},
		"device":{"browserName":"Safari","browserVersion":"18.1","osName":"iOS","osVersion":"18.1"},
		"request":{"url":"https://bogy.cl/x","clientIp":"1.2.3.4","headers":{"X-Forwarded-For":"1.2.3.4","Accept":"*/*"}},
		"metaData":{"request":{"clientIp":"1.2.3.4","ip":"1.2.3.4"}},
		"user":{"id":"u-123","ip":"1.2.3.4"},
		"breadcrumbs":[{"name":"Click","metaData":{"remoteAddr":"1.2.3.4"}}]}`)
	e, err := EventFrom(o, "p1", false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(e.Raw), "1.2.3.4") {
		t.Fatalf("quedó una IP: %s", e.Raw)
	}
	if !strings.Contains(string(e.Raw), `"Accept":"*/*"`) || !strings.Contains(string(e.Raw), "Click") {
		t.Fatalf("borró de más: %s", e.Raw)
	}
	if e.ErrorClass != "TypeError" || e.Message != "boom" || !e.Unhandled || e.UserID != "u-123" {
		t.Fatalf("%+v", e)
	}
	if e.Browser != "Safari 18.1" || e.OS != "iOS 18.1" || e.ReleaseStage != "production" || e.AppVersion != "1.2.0" || e.URL != "https://bogy.cl/x" {
		t.Fatalf("%+v", e)
	}
}

func TestEventFromConservaIPSiSePide(t *testing.T) {
	e, _ := EventFrom(obj(t, `{"id":"e1","received_at":"2026-11-28T10:00:00Z","request":{"clientIp":"1.2.3.4"}}`), "p1", true)
	if !strings.Contains(string(e.Raw), "1.2.3.4") {
		t.Fatal("KEEP_IP debía conservarla")
	}
}

func TestEventFromSinCamposOpcionales(t *testing.T) {
	e, err := EventFrom(obj(t, `{"id":"e1","received_at":"2026-11-28T10:00:00Z"}`), "p1", false)
	if err != nil || e.Browser != "" || e.UserID != "" || e.ReceivedAt.IsZero() {
		t.Fatalf("%+v %v", e, err)
	}
}

func TestEventFromQuitaUserIDCuandoEsIP(t *testing.T) {
	for _, ip := range []string{"190.5.33.12", "2800:150:1::1"} {
		e, _ := EventFrom(obj(t, `{"id":"e1","received_at":"2026-11-28T10:00:00Z","user":{"id":"`+ip+`","name":"x"}}`), "p1", false)
		if e.UserID != "" || strings.Contains(string(e.Raw), ip) {
			t.Fatalf("%s: user_id=%q raw=%s", ip, e.UserID, e.Raw)
		}
	}
	e, _ := EventFrom(obj(t, `{"id":"e1","received_at":"2026-11-28T10:00:00Z","user":{"id":"190.5.33.12"}}`), "p1", true)
	if e.UserID != "190.5.33.12" {
		t.Fatal("con KEEP_IP se conserva")
	}
}

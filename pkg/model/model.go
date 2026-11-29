// Package model convierte lo que devuelve Bugsnag en las filas que guarda sync.
// Es puro (sin red ni base) para poder probarlo con datos de ejemplo.
package model

import (
	"encoding/json"
	"net"
	"strings"
	"time"
)

type Project struct {
	ID      string
	Name    string
	Slug    string
	HTMLURL string // https://app.bugsnag.com/<org>/<proyecto>
}

type Group struct {
	ID            string
	ProjectID     string
	ErrorClass    string
	Message       string
	Context       string
	Severity      string
	Status        string // open | fixed | snoozed | ignored
	ReleaseStages []string
	FirstSeen     *time.Time
	LastSeen      *time.Time
	EventsTotal   int64
	UsersTotal    int64
	HTMLURL       string
	Raw           []byte
}

type Event struct {
	ID           string
	ErrorID      string
	ProjectID    string
	ReceivedAt   time.Time
	ReleaseStage string
	AppVersion   string
	URL          string
	Context      string
	Severity     string
	Unhandled    bool
	ErrorClass   string
	Message      string
	Browser      string
	OS           string
	UserID       string
	Raw          []byte
}

func ProjectFrom(o map[string]any) Project {
	return Project{ID: str(o["id"]), Name: str(o["name"]), Slug: str(o["slug"]), HTMLURL: str(o["html_url"])}
}

// GroupFrom arma la fila de un grupo. projectHTML es el html_url del proyecto,
// para el link "ver en Bugsnag" (la API solo trae URLs de la API).
func GroupFrom(o map[string]any, projectID, projectHTML string) (Group, error) {
	raw, err := json.Marshal(o)
	if err != nil {
		return Group{}, err
	}
	g := Group{
		ID:            str(o["id"]),
		ProjectID:     projectID,
		ErrorClass:    str(o["error_class"]),
		Message:       str(o["message"]),
		Context:       str(o["context"]),
		Severity:      str(o["severity"]),
		Status:        str(o["status"]),
		ReleaseStages: strs(o["release_stages"]),
		FirstSeen:     firstTime(o["first_seen_unfiltered"], o["first_seen"]),
		LastSeen:      firstTime(o["last_seen_unfiltered"], o["last_seen"]),
		EventsTotal:   num(o["events"]),
		UsersTotal:    num(o["users"]),
		Raw:           raw,
	}
	if projectHTML != "" && g.ID != "" {
		g.HTMLURL = strings.TrimRight(projectHTML, "/") + "/errors/" + g.ID
	}
	return g, nil
}

// EventFrom arma la fila de una ocurrencia. Con keepIP=false quita las IP del
// JSON antes de guardarlo (ScrubIPs).
func EventFrom(o map[string]any, projectID string, keepIP bool) (Event, error) {
	if !keepIP {
		ScrubIPs(o)
	}
	raw, err := json.Marshal(o)
	if err != nil {
		return Event{}, err
	}
	app, _ := o["app"].(map[string]any)
	device, _ := o["device"].(map[string]any)
	request, _ := o["request"].(map[string]any)
	user, _ := o["user"].(map[string]any)
	received, _ := parse(o["received_at"])
	e := Event{
		ID:           str(o["id"]),
		ErrorID:      str(o["error_id"]),
		ProjectID:    projectID,
		ReceivedAt:   received,
		ReleaseStage: str(app["releaseStage"]),
		AppVersion:   str(app["version"]),
		URL:          str(request["url"]),
		Context:      str(o["context"]),
		Severity:     str(o["severity"]),
		Unhandled:    o["unhandled"] == true,
		Browser:      join(str(device["browserName"]), str(device["browserVersion"])),
		OS:           join(str(device["osName"]), str(device["osVersion"])),
		UserID:       str(user["id"]),
		Raw:          raw,
	}
	if ex, ok := o["exceptions"].([]any); ok && len(ex) > 0 {
		if first, ok := ex[0].(map[string]any); ok {
			e.ErrorClass = str(first["errorClass"])
			e.Message = str(first["message"])
		}
	}
	return e, nil
}

// Claves que guardan una IP, en cualquier nivel del evento (request, metaData,
// headers, user). Se comparan en minúsculas.
var ipKeys = map[string]bool{
	"clientip": true, "ip": true, "ip_address": true, "ipaddress": true,
	"remoteaddr": true, "remote_addr": true, "remoteaddress": true,
	"x-forwarded-for": true, "x-real-ip": true, "cf-connecting-ip": true,
	"true-client-ip": true, "x-client-ip": true, "forwarded": true,
	"x-envoy-external-address": true, "fly-client-ip": true,
}

// ScrubIPs borra (en el mismo mapa) toda clave que guarde una IP. También el
// user.id cuando es una IP: Bugsnag usa la IP del cliente como id de usuario si
// la app no informa uno.
func ScrubIPs(v any) {
	if root, ok := v.(map[string]any); ok {
		if user, ok := root["user"].(map[string]any); ok {
			if id, ok := user["id"].(string); ok && isIP(id) {
				delete(user, "id")
			}
		}
	}
	scrub(v)
}

func isIP(s string) bool {
	return net.ParseIP(strings.TrimSpace(s)) != nil
}

func scrub(v any) {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if ipKeys[strings.ToLower(k)] {
				delete(t, k)
				continue
			}
			scrub(child)
		}
	case []any:
		for _, child := range t {
			scrub(child)
		}
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func strs(v any) []string {
	arr, _ := v.([]any)
	out := []string{}
	for _, x := range arr {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func num(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return 0
}

func parse(v any) (time.Time, bool) {
	s := str(v)
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil
}

func firstTime(vs ...any) *time.Time {
	for _, v := range vs {
		if t, ok := parse(v); ok {
			return &t
		}
	}
	return nil
}

func join(a, b string) string {
	return strings.TrimSpace(a + " " + b)
}

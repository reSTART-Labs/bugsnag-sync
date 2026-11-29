package client

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testClient(srv *httptest.Server) (*Client, *[]time.Duration) {
	c := New("tok")
	c.BaseURL = srv.URL
	slept := &[]time.Duration{}
	c.Sleep = func(_ context.Context, d time.Duration) error { *slept = append(*slept, d); return nil }
	return c, slept
}

func TestErrorsSeenSinceCortaAlLlegarAGruposAntiguos(t *testing.T) {
	var srv *httptest.Server
	calls := 0
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "token tok" || r.Header.Get("X-Version") != "2" {
			t.Errorf("headers: %v", r.Header)
		}
		if r.URL.Query().Get("page") == "" {
			if r.URL.Query().Get("sort") != "last_seen" || r.URL.Query().Get("direction") != "desc" {
				t.Errorf("query: %s", r.URL.RawQuery)
			}
			w.Header().Set("Link", fmt.Sprintf(`<%s/projects/p1/errors?page=2>; rel="next"`, srv.URL))
			fmt.Fprint(w, `[{"id":"a","last_seen":"2026-11-28T10:00:00.000Z"},{"id":"b","last_seen":"2026-11-28T09:00:00Z"}]`)
			return
		}
		// Segunda página: el primero entra, el segundo ya es anterior al corte.
		w.Header().Set("Link", fmt.Sprintf(`<%s/projects/p1/errors?page=3>; rel="next"`, srv.URL))
		fmt.Fprint(w, `[{"id":"c","last_seen":"2026-11-28T08:30:00Z"},{"id":"d","last_seen":"2026-11-27T00:00:00Z"}]`)
	}))
	defer srv.Close()
	c, _ := testClient(srv)
	since := time.Date(2026, 11, 28, 8, 0, 0, 0, time.UTC)
	got, err := c.ErrorsSeenSince(context.Background(), "p1", since)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[2]["id"] != "c" {
		t.Fatalf("got %v", got)
	}
	if calls != 2 {
		t.Fatalf("no debió pedir la página 3; llamadas = %d", calls)
	}
}

func TestEventsSincePaginaYFiltra(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("full_reports") != "true" || q.Get("filters[event.since][][value]") != "2026-11-28T08:00:00Z" {
			t.Errorf("query: %s", r.URL.RawQuery)
		}
		if q.Get("offset") == "" {
			w.Header().Set("Link", fmt.Sprintf(`<%s/x?offset=1>; rel="prev", <%s/projects/p1/events?offset=1&full_reports=true&filters[event.since][][type]=eq&filters[event.since][][value]=2026-11-28T08:00:00Z>; rel="next"`, srv.URL, srv.URL))
			fmt.Fprint(w, `[{"id":"e1"}]`)
			return
		}
		fmt.Fprint(w, `[{"id":"e2"}]`)
	}))
	defer srv.Close()
	c, _ := testClient(srv)
	got, err := c.EventsSince(context.Background(), "p1", time.Date(2026, 11, 28, 8, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %v", got)
	}
}

func TestReintentaTras429(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if n == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(429)
			return
		}
		if n == 2 {
			w.WriteHeader(429) // sin Retry-After: 60 s
			return
		}
		fmt.Fprint(w, `{"id":"p1","name":"API"}`)
	}))
	defer srv.Close()
	c, slept := testClient(srv)
	p, err := c.Project(context.Background(), "p1")
	if err != nil || p["name"] != "API" {
		t.Fatalf("p=%v err=%v", p, err)
	}
	if len(*slept) != 2 || (*slept)[0] != 7*time.Second || (*slept)[1] != 60*time.Second {
		t.Fatalf("esperas: %v", *slept)
	}
}

func TestDevuelveErrorConEstadoHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		fmt.Fprint(w, `{"errors":["Unauthorized"]}`)
	}))
	defer srv.Close()
	c, _ := testClient(srv)
	_, err := c.Project(context.Background(), "p1")
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") || strings.Contains(err.Error(), "tok") {
		t.Fatalf("err = %v", err)
	}
}

func TestCorta429Infinitos(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) }))
	defer srv.Close()
	c, _ := testClient(srv)
	c.MaxRetries = 2
	if _, err := c.Project(context.Background(), "p1"); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("err = %v", err)
	}
}

func TestNextLink(t *testing.T) {
	if got := NextLink(`<https://a/prev>; rel="prev", <https://a/next>; rel="next"`); got != "https://a/next" {
		t.Fatal(got)
	}
	if NextLink("") != "" || NextLink("basura") != "" {
		t.Fatal("debió ser vacío")
	}
}

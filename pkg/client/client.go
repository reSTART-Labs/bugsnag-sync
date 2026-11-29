// Package client habla con la Data Access API de Bugsnag para el comando sync.
//
// A diferencia de pkg/daa (el export interactivo, que termina el proceso ante
// cualquier error), acá todo devuelve error: sync tiene que poder registrar la
// corrida fallida en sync_runs antes de salir.
package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const DefaultBaseURL = "https://api.bugsnag.com"

type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
	// Sleep se reemplaza en los tests para no esperar de verdad tras un 429.
	Sleep func(context.Context, time.Duration) error
	// MaxRetries acota los reintentos por 429 en una misma página.
	MaxRetries int
}

func New(token string) *Client {
	return &Client{
		BaseURL:    DefaultBaseURL,
		Token:      token,
		HTTP:       &http.Client{Timeout: 60 * time.Second},
		Sleep:      sleepCtx,
		MaxRetries: 5,
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

type Object = map[string]any

// Project devuelve un proyecto (nombre, slug, html_url).
func (c *Client) Project(ctx context.Context, projectID string) (Object, error) {
	body, _, err := c.get(ctx, c.BaseURL+"/projects/"+url.PathEscape(projectID))
	if err != nil {
		return nil, err
	}
	var o Object
	if err := json.Unmarshal(body, &o); err != nil {
		return nil, fmt.Errorf("proyecto %s: JSON inválido: %w", projectID, err)
	}
	return o, nil
}

// Organizations devuelve las organizaciones que ve el token.
func (c *Client) Organizations(ctx context.Context) ([]Object, error) {
	return c.all(ctx, c.BaseURL+"/user/organizations?per_page=100")
}

// OrganizationProjects devuelve los proyectos de una organización.
func (c *Client) OrganizationProjects(ctx context.Context, orgID string) ([]Object, error) {
	return c.all(ctx, c.BaseURL+"/organizations/"+url.PathEscape(orgID)+"/projects?per_page=100")
}

func (c *Client) all(ctx context.Context, next string) ([]Object, error) {
	var out []Object
	for next != "" {
		page, link, err := c.getArray(ctx, next)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		next = link
	}
	return out, nil
}

// ErrorsSeenSince devuelve los grupos de error del proyecto vistos desde `since`,
// sin filtros: así los totales (events, users) son los de Bugsnag y no los de
// una ventana. Pide los grupos ordenados por última vez y corta la paginación al
// llegar al primero más antiguo que `since`.
func (c *Client) ErrorsSeenSince(ctx context.Context, projectID string, since time.Time) ([]Object, error) {
	q := url.Values{}
	q.Set("per_page", "100")
	q.Set("sort", "last_seen")
	q.Set("direction", "desc")
	next := c.BaseURL + "/projects/" + url.PathEscape(projectID) + "/errors?" + q.Encode()
	var out []Object
	for next != "" {
		page, link, err := c.getArray(ctx, next)
		if err != nil {
			return nil, err
		}
		for _, g := range page {
			ls, ok := parseTime(g["last_seen"])
			if ok && ls.Before(since) {
				return out, nil
			}
			out = append(out, g)
		}
		next = link
	}
	return out, nil
}

// EventsSince devuelve las ocurrencias del proyecto recibidas desde `since`,
// con el reporte completo (stacktrace, breadcrumbs, metaData).
func (c *Client) EventsSince(ctx context.Context, projectID string, since time.Time) ([]Object, error) {
	q := url.Values{}
	q.Set("per_page", "100")
	q.Set("full_reports", "true")
	q.Set("filters[event.since][][type]", "eq")
	q.Set("filters[event.since][][value]", since.UTC().Format(time.RFC3339))
	return c.all(ctx, c.BaseURL+"/projects/"+url.PathEscape(projectID)+"/events?"+q.Encode())
}

func (c *Client) getArray(ctx context.Context, u string) ([]Object, string, error) {
	body, h, err := c.get(ctx, u)
	if err != nil {
		return nil, "", err
	}
	var page []Object
	if err := json.Unmarshal(body, &page); err != nil {
		return nil, "", fmt.Errorf("respuesta de %s: JSON inválido: %w", redact(u), err)
	}
	return page, NextLink(h.Get("Link")), nil
}

// get hace un GET con reintentos ante 429 (espera Retry-After, o 60 s si no viene).
func (c *Client) get(ctx context.Context, u string) ([]byte, http.Header, error) {
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Authorization", "token "+c.Token)
		req.Header.Set("X-Version", "2")
		res, err := c.HTTP.Do(req)
		if err != nil {
			return nil, nil, fmt.Errorf("GET %s: %w", redact(u), err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("GET %s: %w", redact(u), err)
		}
		switch {
		case res.StatusCode == http.StatusTooManyRequests:
			if attempt >= c.MaxRetries {
				return nil, nil, fmt.Errorf("GET %s: límite de llamadas de Bugsnag (429) tras %d reintentos", redact(u), attempt)
			}
			wait := 60
			if s, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && s > 0 {
				wait = s
			}
			if err := c.Sleep(ctx, time.Duration(wait)*time.Second); err != nil {
				return nil, nil, err
			}
		case res.StatusCode >= 200 && res.StatusCode < 300:
			return body, res.Header, nil
		default:
			msg := strings.TrimSpace(string(body))
			if len(msg) > 300 {
				msg = msg[:300] + "…"
			}
			return nil, nil, fmt.Errorf("GET %s: HTTP %d: %s", redact(u), res.StatusCode, msg)
		}
	}
}

var linkRe = regexp.MustCompile(`<([^>]+)>\s*;\s*rel="([^"]+)"`)

// NextLink extrae el link rel="next" del header Link (puede traer varios, en cualquier orden).
func NextLink(header string) string {
	for _, m := range linkRe.FindAllStringSubmatch(header, -1) {
		if m[2] == "next" {
			return m[1]
		}
	}
	return ""
}

// redact deja solo el path en los mensajes de error: la query puede ser larga y no aporta.
func redact(u string) string {
	if p, err := url.Parse(u); err == nil {
		return p.Path
	}
	return u
}

func parseTime(v any) (time.Time, bool) {
	s, ok := v.(string)
	if !ok || s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil
}

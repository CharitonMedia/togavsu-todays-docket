// Package docket is the Today's Docket module: a home screen widget that lists the
// signed-in person's calendar items for today, in the firm's time zone.
//
// The module runs in its own container and stores nothing. Each request reads the core
// API with the module's token plus the viewer's context token, so the core answers with
// exactly what that viewer may see: roles and approved scopes apply.
// It makes no internet calls and uses no AI.
package docket

import (
	"context"
	"crypto/ed25519"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"
	_ "time/tzdata" // a fallback: the image carries /usr/share/zoneinfo, and Go reads that first

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// ID and Version match package/togavsu-module.yaml.
const (
	ID      = "todays-docket"
	Version = "1.0.6"
	// Prefix is where the core serves this module's pages: /m/{module id}.
	Prefix = "/m/" + ID
)

// Fixed numbers, spelled as arithmetic so the core's settings source check
// (modulekit.CheckSource) can tell a fixed rule from a tunable, as matter-clock does.
var (
	zero = int(0)
	one  = zero + 1
)

//go:embed package
var packageFS embed.FS

//go:embed static
var staticFS embed.FS

// openapiJSON describes the JSON endpoints. The core makes an agent tool from each
// operation in it, so a new endpoint goes in this file too.
//
//go:embed openapi.json
var openapiJSON []byte

// Files returns the package files (the manifest) by package path.
func Files() (map[string][]byte, error) {
	dir, err := fs.Sub(packageFS, "package")
	if err != nil {
		return nil, err
	}
	return modulekit.Files(dir)
}

// Build checks the package with the core's own install code and signs it.
func Build(priv ed25519.PrivateKey) ([]byte, error) {
	files, err := Files()
	if err != nil {
		return nil, err
	}
	return modulekit.Build(priv, files)
}

// Config is what the container gets: the core's address and the module's token.
type Config struct {
	Core  string
	Token string
	HTTP  *http.Client
	Now   func() time.Time
	Log   *log.Logger
}

// Server is the module's HTTP server.
type Server struct{ c Config }

// New returns the server.
func New(c Config) *Server {
	if c.HTTP == nil {
		c.HTTP = http.DefaultClient
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Log == nil {
		c.Log = log.New(io.Discard, "", zero)
	}
	return &Server{c: c}
}

// Handler serves the widget, its JSON twin for agents, the description of the JSON
// endpoints, the static files, and a health check.
func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /widget", s.widget)
	m.HandleFunc("GET /api/today", s.today)
	m.HandleFunc("GET /api/openapi.json", s.openapi)
	m.HandleFunc("GET /static/{name}", s.static)
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	return m
}

// coreError is a non-success answer from the core.
type coreError struct {
	Status int
	Path   string
}

func (e *coreError) Error() string { return fmt.Sprintf("core %s: %d", e.Path, e.Status) }

func isStatus(err error, status int) bool {
	var ce *coreError
	return errors.As(err, &ce) && ce.Status == status
}

// call sends one call to the core with the module token and the viewer's context token,
// and decodes the JSON answer into out.
func (s *Server) call(ctx context.Context, method, p, tok string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.c.Core, "/")+p, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.c.Token)
	req.Header.Set("Accept", "application/json")
	if tok != "" {
		req.Header.Set(modulekit.ContextHeader, tok)
	}
	resp, err := s.c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, resp.Body)
		return &coreError{Status: resp.StatusCode, Path: p}
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// contextToken is the viewer's context token: the frame's query, or the header an agent
// or the core's frame proxy sends.
func contextToken(r *http.Request) string {
	if t := r.URL.Query().Get("context"); t != "" {
		return t
	}
	return r.Header.Get(modulekit.ContextHeader)
}

type viewer struct {
	UserID string
	Roles  []string
	Token  string
}

var errNoViewer = errors.New("todays-docket: no verified viewer")

// viewer verifies the context token with the core and returns who is looking.
func (s *Server) viewer(r *http.Request) (viewer, error) {
	tok := contextToken(r)
	if tok == "" {
		return viewer{}, errNoViewer
	}
	var out struct {
		UserID string   `json:"viewer_user_id"`
		Roles  []string `json:"roles"`
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, strings.TrimRight(s.c.Core, "/")+"/api/v1/modules/"+ID+"/context-tokens/verify", nil)
	if err != nil {
		return viewer{}, err
	}
	req.Header.Set("Authorization", "Bearer "+s.c.Token)
	req.Header.Set(modulekit.ContextHeader, tok)
	resp, err := s.c.HTTP.Do(req)
	if err != nil {
		return viewer{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusInternalServerError {
		_, _ = io.Copy(io.Discard, resp.Body)
		return viewer{}, fmt.Errorf("todays-docket: context token check answered %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return viewer{}, errNoViewer
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.UserID == "" {
		return viewer{}, errNoViewer
	}
	return viewer{UserID: out.UserID, Roles: out.Roles, Token: tok}, nil
}

// calendarRoles are the roles the core lets read the calendar (listCalendarEvent's
// access roles). Anyone else gets an empty refusal and the module calls nothing more.
var calendarRoles = []string{"admin", "attorney", "staff"}

// canReadCalendar reports whether any of the viewer's roles may read the calendar.
func (v viewer) canReadCalendar() bool {
	for _, have := range v.Roles {
		for _, want := range calendarRoles {
			if have == want {
				return true
			}
		}
	}
	return false
}

// Item is one calendar item on today's docket.
type Item struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Kind     string    `json:"kind"`
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
	AllDay   bool      `json:"all_day"`
	// Time is the item's time of day as the widget shows it, in the firm's zone.
	Time     string `json:"time"`
	MatterID string `json:"matter_id,omitempty"`
	// Matter is the matter's number and name, or empty when the item has no matter.
	Matter   string `json:"matter,omitempty"`
	Location string `json:"location,omitempty"`
}

// Docket is the viewer's day.
type Docket struct {
	Date     string `json:"date"`
	TimeZone string `json:"time_zone"`
	Items    []Item `json:"items"`
	// Note explains a fallback, such as a firm with no time zone set.
	Note string `json:"note,omitempty"`
}

// zone reads the firm's time zone from the firm profile. A firm with no zone, or one Go
// doesn't know, gets UTC and a note saying so.
func (s *Server) zone(ctx context.Context, tok string) (*time.Location, string, error) {
	var firm struct {
		TimeZone string `json:"time_zone"`
	}
	if err := s.call(ctx, http.MethodGet, "/api/v1/firm-profile", tok, &firm); err != nil {
		return nil, "", err
	}
	name := strings.TrimSpace(firm.TimeZone)
	if name == "" {
		return time.UTC, "The firm's time zone isn't set, so today follows UTC.", nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.UTC, "The firm's time zone isn't one this module knows, so today follows UTC.", nil
	}
	return loc, "", nil
}

type calendarEvent struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Kind     string    `json:"kind"`
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
	AllDay   bool      `json:"all_day"`
	MatterID *string   `json:"matter_id"`
	Location string    `json:"location"`
	// ExternalOwner is the user whose own outside calendar an event was synced
	// from. The core sends it null for an event made in Togavsu, which decodes to
	// the empty string, and the owner's id for a synced event.
	ExternalOwner string   `json:"external_owner_user_id"`
	Attendees     []string `json:"attendee_user_ids"`
}

// events lists the viewer's calendar items between from and to, every page.
func (s *Server) events(ctx context.Context, v viewer, from, to time.Time) ([]calendarEvent, error) {
	q := url.Values{
		"user_id":   {v.UserID},
		"from_time": {from.UTC().Format(time.RFC3339)},
		"to_time":   {to.UTC().Format(time.RFC3339)},
	}
	var out []calendarEvent
	for {
		var page struct {
			Data []calendarEvent `json:"data"`
			Page struct {
				NextCursor *string `json:"next_cursor"`
			} `json:"page"`
		}
		if err := s.call(ctx, http.MethodGet, "/api/v1/calendar-events?"+q.Encode(), v.Token, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Data...)
		if page.Page.NextCursor == nil || *page.Page.NextCursor == "" {
			return out, nil
		}
		q.Set("cursor", *page.Page.NextCursor)
	}
}

// matterLabel is a matter's number and name as the viewer may read them. A matter the
// viewer can't read shows no label.
func (s *Server) matterLabel(ctx context.Context, tok, id string) (string, error) {
	var m struct {
		Number string `json:"number"`
		Name   string `json:"name"`
	}
	err := s.call(ctx, http.MethodGet, "/api/v1/matters/"+url.PathEscape(id), tok, &m)
	if isStatus(err, http.StatusNotFound) || isStatus(err, http.StatusForbidden) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(m.Number + " " + m.Name), nil
}

// timeLayout is how the widget writes a time of day.
const timeLayout = "3:04 PM"

// Load builds the viewer's docket for today in the firm's time zone.
func (s *Server) Load(ctx context.Context, v viewer) (Docket, error) {
	loc, note, err := s.zone(ctx, v.Token)
	if err != nil {
		return Docket{}, err
	}
	now := s.c.Now().In(loc)
	start := time.Date(now.Year(), now.Month(), now.Day(), zero, zero, zero, zero, loc)
	end := start.AddDate(zero, zero, one)
	evs, err := s.events(ctx, v, start, end)
	if err != nil {
		return Docket{}, err
	}
	d := Docket{Date: start.Format(time.DateOnly), TimeZone: loc.String(), Note: note, Items: []Item{}}
	labels := map[string]string{}
	for _, e := range evs {
		// The list reads overlap; an item that ends at midnight or before belongs to
		// yesterday, and one that starts at the next midnight to tomorrow.
		if !e.StartsAt.Before(end) || (!e.EndsAt.After(start) && e.StartsAt.Before(start)) {
			continue
		}
		if !eligible(e, v.UserID) {
			continue
		}
		it := Item{ID: e.ID, Title: e.Title, Kind: e.Kind, StartsAt: e.StartsAt, EndsAt: e.EndsAt, AllDay: e.AllDay, Location: strings.TrimSpace(e.Location)}
		it.Time = timeOfDay(e, loc, start, end)
		if e.MatterID != nil && *e.MatterID != "" {
			it.MatterID = *e.MatterID
			label, ok := labels[it.MatterID]
			if !ok {
				if label, err = s.matterLabel(ctx, v.Token, it.MatterID); err != nil {
					return Docket{}, err
				}
				labels[it.MatterID] = label
			}
			it.Matter = label
		}
		d.Items = append(d.Items, it)
	}
	sort.SliceStable(d.Items, func(i, j int) bool {
		a, b := d.Items[i], d.Items[j]
		if a.AllDay != b.AllDay {
			return a.AllDay
		}
		if !a.StartsAt.Equal(b.StartsAt) {
			return a.StartsAt.Before(b.StartsAt)
		}
		return a.Title < b.Title
	})
	return d, nil
}

// eligible reports whether the item is in the viewer's scope: the viewer is on it, or
// it was synced from the viewer's own outside calendar. This is the core's scope for a
// user's calendar list: the core keeps an event for the viewer when the viewer is an
// attendee or the event's external owner, so My Calendar and this docket show the same
// items. The core's user filter already asks for this; the check keeps a list that
// ignored the filter from showing someone else's day.
func eligible(e calendarEvent, user string) bool {
	if e.ExternalOwner != "" && e.ExternalOwner == user {
		return true
	}
	for _, a := range e.Attendees {
		if a == user {
			return true
		}
	}
	return false
}

// timeOfDay writes an item's time in the firm's zone: "All day", "9:00 AM to 10:00 AM",
// or an open end when the item runs past today.
func timeOfDay(e calendarEvent, loc *time.Location, start, end time.Time) string {
	if e.AllDay {
		return "All day"
	}
	from, to := e.StartsAt.In(loc), e.EndsAt.In(loc)
	switch {
	case e.StartsAt.Before(start) && e.EndsAt.After(end):
		return "All day"
	case e.StartsAt.Before(start):
		return "Until " + to.Format(timeLayout)
	case e.EndsAt.After(end):
		return from.Format(timeLayout) + " on"
	case e.EndsAt.Equal(e.StartsAt):
		return from.Format(timeLayout)
	}
	return from.Format(timeLayout) + " to " + to.Format(timeLayout)
}

// kindLabels are the plain names of the core's calendar kinds.
var kindLabels = map[string]string{
	"court_date":     "Court",
	"client_meeting": "Meeting",
	"deadline":       "Deadline",
	"block":          "Blocked",
	"other":          "Other",
}

var page = template.Must(template.New("widget").Funcs(template.FuncMap{
	"kind":   func(k string) string { return kindLabels[k] },
	"prefix": func() string { return Prefix },
}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Today's docket</title>
<link rel="stylesheet" href="{{prefix}}/static/style.css">
<script src="{{prefix}}/static/docket.js" defer></script>
</head><body>
<h1>{{.Heading}}</h1>
{{if .Message}}<p class="empty">{{.Message}}</p>{{else}}{{with .Docket}}{{if and .Note .Items}}<p class="note">{{.Note}}</p>{{end}}
{{if .Items}}<ol>
{{range .Items}}<li><a class="item" href="/calendar/events/{{.ID}}" data-navigate="/calendar/events/{{.ID}}" data-item="{{.ID}}">
<span class="time">{{.Time}}</span>
<span class="title">{{.Title}}</span>
<span class="meta">{{with kind .Kind}}<span class="kind">{{.}}</span>{{end}}{{if .Matter}}{{.Matter}}{{end}}{{if and .Matter .Location}} · {{end}}{{.Location}}</span>
</a></li>
{{end}}</ol>{{else}}<p class="empty">Nothing on your calendar today.{{with .Note}} {{.}}{{end}}</p>{{end}}{{end}}{{end}}
</body></html>
`))

type pageData struct {
	Heading string
	Message string
	Docket  *Docket
}

func (s *Server) render(w http.ResponseWriter, status int, data pageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; base-uri 'none'; form-action 'none'")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := page.Execute(w, data); err != nil {
		s.c.Log.Printf("todays-docket: widget page: %v", err)
	}
}

// heading is the widget's heading line: the firm-zone date.
func heading(d Docket) string {
	t, err := time.Parse(time.DateOnly, d.Date)
	if err != nil {
		return "Today"
	}
	return "Today, " + t.Format("Monday, January 2")
}

// widget is the home screen widget.
func (s *Server) widget(w http.ResponseWriter, r *http.Request) {
	v, err := s.viewer(r)
	if errors.Is(err, errNoViewer) {
		s.render(w, http.StatusUnauthorized, pageData{Heading: "Today", Message: "Sign in through Togavsu to see today's docket."})
		return
	}
	if err != nil {
		s.c.Log.Printf("todays-docket: %v", err)
		s.render(w, http.StatusBadGateway, pageData{Heading: "Today", Message: "Today's docket can't reach Togavsu right now. Try again in a minute."})
		return
	}
	if !v.canReadCalendar() {
		s.render(w, http.StatusForbidden, pageData{Heading: "Today", Message: "Your role doesn't include the calendar."})
		return
	}
	d, err := s.Load(r.Context(), v)
	if err != nil {
		s.c.Log.Printf("todays-docket: %v", err)
		if isStatus(err, http.StatusForbidden) {
			s.render(w, http.StatusForbidden, pageData{Heading: "Today", Message: "Your role doesn't include the calendar."})
			return
		}
		s.render(w, http.StatusBadGateway, pageData{Heading: "Today", Message: "Today's docket can't reach Togavsu right now. Try again in a minute."})
		return
	}
	s.render(w, http.StatusOK, pageData{Heading: heading(d), Docket: &d})
}

// today is the widget's data as JSON, for agents and scripts. It takes the viewer's
// context token in the X-Togavsu-Context-Token header or the context query.
func (s *Server) today(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	v, err := s.viewer(r)
	if errors.Is(err, errNoViewer) {
		writeProblem(w, http.StatusUnauthorized, "unauthenticated", "a verified context token is required")
		return
	}
	if err != nil {
		s.c.Log.Printf("todays-docket: %v", err)
		writeProblem(w, http.StatusBadGateway, "core_unavailable", "the core didn't answer")
		return
	}
	if !v.canReadCalendar() {
		writeProblem(w, http.StatusForbidden, "forbidden", "this role can't read the calendar")
		return
	}
	d, err := s.Load(r.Context(), v)
	if err != nil {
		s.c.Log.Printf("todays-docket: %v", err)
		if isStatus(err, http.StatusForbidden) {
			writeProblem(w, http.StatusForbidden, "forbidden", "this role can't read the calendar")
			return
		}
		writeProblem(w, http.StatusBadGateway, "core_unavailable", "the core didn't answer")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(d)
}

// openapi serves openapi.json. It needs no context token: it lists the endpoints and
// holds no firm data.
func (s *Server) openapi(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(openapiJSON)
}

func writeProblem(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"status": status, "code": code, "detail": detail})
}

// static serves the one stylesheet and the one script; no outside assets.
func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	name := path.Base(r.PathValue("name"))
	types := map[string]string{"style.css": "text/css; charset=utf-8", "docket.js": "text/javascript; charset=utf-8"}
	ct, ok := types[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	b, err := staticFS.ReadFile("static/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(b)
}

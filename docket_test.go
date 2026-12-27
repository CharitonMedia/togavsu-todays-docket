package docket

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// cursorText is the core's calendar cursor shape: base64 (URL alphabet, no padding) of
// "o:<offset>", the offset the next page starts at.
var cursorText = regexp.MustCompile(`^o:(0|[1-9][0-9]*)$`)

// fakeCore answers the four core calls the module makes, as the real core shapes them.
type fakeCore struct {
	mu       sync.Mutex
	viewers  map[string]map[string]any // context token -> verify answer
	zone     string
	events   []map[string]any
	pageSize int
	matters  map[string]map[string]any
	calls    []string
	queries  []url.Values
	fail     bool
}

func (f *fakeCore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	if r.Header.Get("Authorization") != "Bearer module-token" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	tok := r.Header.Get("X-Togavsu-Context-Token")
	v, ok := f.viewers[tok]
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if f.fail && r.URL.Path != "/api/v1/modules/"+ID+"/context-tokens/verify" {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	write := func(body any) { _ = json.NewEncoder(w).Encode(body) }
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/modules/"+ID+"/context-tokens/verify":
		write(v)
	case r.URL.Path == "/api/v1/firm-profile":
		write(map[string]any{"name": "Fictional Firm", "time_zone": f.zone})
	case r.URL.Path == "/api/v1/calendar-events":
		q := r.URL.Query()
		f.queries = append(f.queries, q)
		start := 0
		if c := q.Get("cursor"); c != "" {
			raw, err := base64.RawURLEncoding.DecodeString(c)
			if err != nil || !cursorText.MatchString(string(raw)) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			n, _ := strconv.Atoi(strings.TrimPrefix(string(raw), "o:"))
			start = n
		}
		if start > len(f.events) {
			start = len(f.events)
		}
		size := f.pageSize
		if size == 0 {
			size = len(f.events) + 1
		}
		end := min(start+size, len(f.events))
		var next any
		if end < len(f.events) {
			next = base64.RawURLEncoding.EncodeToString([]byte("o:" + strconv.Itoa(end)))
		}
		data := f.events[start:end]
		if data == nil {
			data = []map[string]any{}
		}
		write(map[string]any{"data": data, "page": map[string]any{"next_cursor": next}})
	case strings.HasPrefix(r.URL.Path, "/api/v1/matters/"):
		m, ok := f.matters[strings.TrimPrefix(r.URL.Path, "/api/v1/matters/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		write(m)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeCore) calendarCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasSuffix(c, "/calendar-events") {
			n++
		}
	}
	return n
}

const (
	attorneyID = "0190a000-0000-7000-8000-000000000001"
	otherID    = "0190a000-0000-7000-8000-000000000002"
	adminID    = "0190a000-0000-7000-8000-000000000003"
	staffID    = "0190a000-0000-7000-8000-000000000004"
	matterID   = "0190a000-0000-7000-8000-0000000000aa"
	unlistedID = "0190a000-0000-7000-8000-0000000000bb"
)

// The clock: 11:30 PM on December 4 in Chicago, already December 5 in UTC.
var testNow = time.Date(2026, 12, 5, 5, 30, 0, 0, time.UTC)

func chicago(t *testing.T, day, hour, minute int) string {
	t.Helper()
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	return time.Date(2026, 12, day, hour, minute, 0, 0, loc).UTC().Format(time.RFC3339)
}

// event is one row of the core's calendar list answer. The core always sends
// external_owner_user_id, null for an event made in Togavsu and the owner's id for one
// synced from a user's own outside calendar.
func event(id, title, kind, starts, ends string, allDay bool, matter string, attendees ...string) map[string]any {
	e := map[string]any{"id": id, "title": title, "kind": kind, "starts_at": starts, "ends_at": ends, "all_day": allDay,
		"location": "", "attendee_user_ids": attendees, "matter_id": nil, "external_owner_user_id": nil}
	if matter != "" {
		e["matter_id"] = matter
	}
	return e
}

func newFake(t *testing.T) *fakeCore {
	t.Helper()
	return &fakeCore{
		zone: "America/Chicago",
		viewers: map[string]map[string]any{
			"ctx-admin":      {"viewer_user_id": adminID, "roles": []string{"admin"}},
			"ctx-attorney":   {"viewer_user_id": attorneyID, "roles": []string{"attorney"}},
			"ctx-staff":      {"viewer_user_id": staffID, "roles": []string{"staff"}},
			"ctx-accountant": {"viewer_user_id": otherID, "roles": []string{"accountant"}},
			"ctx-client":     {"viewer_user_id": otherID, "roles": []string{"client"}},
		},
		matters: map[string]map[string]any{matterID: {"id": matterID, "number": "2026-0007", "name": "Fictional Story estate plan"}},
	}
}

func serve(t *testing.T, f *fakeCore) http.Handler {
	t.Helper()
	return serveAt(t, f, testNow)
}

// serveAt serves the module against the fake core with the module's clock reading now.
func serveAt(t *testing.T, f *fakeCore, now time.Time) http.Handler {
	t.Helper()
	core := httptest.NewServer(f)
	t.Cleanup(core.Close)
	return New(Config{Core: core.URL, Token: "module-token", Now: func() time.Time { return now }}).Handler()
}

func get(h http.Handler, target string, hdr map[string]string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	h.ServeHTTP(rec, req)
	return rec
}

// The widget lists the viewer's items for today in the firm's zone, all-day first, then
// by start time, with the matter number and name and the place. Items from yesterday,
// tomorrow, and other people's days stay off. Titles are escaped.
func TestWidgetListsTodayInFirmZone(t *testing.T) {
	f := newFake(t)
	hearing := event("e2", "Fictional status hearing <b>", "court_date", chicago(t, 4, 11, 30), chicago(t, 4, 12, 30), false, matterID, attorneyID)
	hearing["location"] = "Fictional Courthouse, Courtroom 2"
	f.events = []map[string]any{
		hearing,
		event("e1", "Fictional check-in call", "client_meeting", chicago(t, 4, 9, 0), chicago(t, 4, 10, 0), false, "", attorneyID, otherID),
		event("e3", "Fictional office closed", "block", chicago(t, 4, 0, 0), chicago(t, 5, 0, 0), true, "", attorneyID),
		event("e4", "Fictional yesterday item", "other", chicago(t, 3, 22, 0), chicago(t, 4, 0, 0), false, "", attorneyID),
		event("e5", "Fictional tomorrow item", "other", chicago(t, 5, 0, 0), chicago(t, 5, 1, 0), false, "", attorneyID),
		event("e6", "Fictional someone else's item", "other", chicago(t, 4, 13, 0), chicago(t, 4, 14, 0), false, "", otherID),
		event("e7", "Fictional unlisted matter item", "other", chicago(t, 4, 15, 0), chicago(t, 4, 16, 0), false, unlistedID, attorneyID),
	}
	h := serve(t, f)
	rec := get(h, "/widget?context=ctx-attorney", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("widget: %d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	q := f.queries[0]
	if q.Get("user_id") != attorneyID || q.Get("from_time") != "2026-12-04T06:00:00Z" || q.Get("to_time") != "2026-12-05T06:00:00Z" {
		t.Fatalf("calendar query %v", q)
	}
	for _, want := range []string{
		"Today, Friday, December 4",
		"All day", "9:00 AM to 10:00 AM", "11:30 AM to 12:30 PM", "3:00 PM to 4:00 PM",
		"2026-0007 Fictional Story estate plan", "Fictional Courthouse, Courtroom 2",
		"Fictional status hearing &lt;b&gt;", `data-navigate="/calendar/events/e2"`,
		`<span class="kind">Court</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("widget lacks %q:\n%s", want, body)
		}
	}
	for _, not := range []string{"yesterday item", "tomorrow item", "someone else", "<b>"} {
		if strings.Contains(body, not) {
			t.Errorf("widget shows %q", not)
		}
	}
	order := []string{`data-item="e3"`, `data-item="e1"`, `data-item="e2"`, `data-item="e7"`}
	last := -1
	for _, o := range order {
		i := strings.Index(body, o)
		if i < last {
			t.Fatalf("items out of order at %s:\n%s", o, body)
		}
		last = i
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "unsafe") {
		t.Errorf("CSP %q", csp)
	}
}

// A role the core keeps off the calendar sees no items, and the module never asks the
// core for the calendar on its behalf.
func TestRolesWithoutCalendarSeeNothing(t *testing.T) {
	for _, tok := range []string{"ctx-accountant", "ctx-client"} {
		f := newFake(t)
		f.events = []map[string]any{event("e1", "Fictional secret item", "other", chicago(t, 4, 9, 0), chicago(t, 4, 10, 0), false, "", otherID)}
		h := serve(t, f)
		rec := get(h, "/widget?context="+tok, nil)
		if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "secret item") {
			t.Fatalf("%s widget: %d %s", tok, rec.Code, rec.Body)
		}
		if api := get(h, "/api/today", map[string]string{"X-Togavsu-Context-Token": tok}); api.Code != http.StatusForbidden {
			t.Fatalf("%s api: %d", tok, api.Code)
		}
		if n := f.calendarCalls(); n != 0 {
			t.Fatalf("%s: %d calendar calls", tok, n)
		}
	}
}

// Without a verified viewer, nothing is read.
func TestNoViewer(t *testing.T) {
	f := newFake(t)
	h := serve(t, f)
	for _, target := range []string{"/widget", "/widget?context=forged", "/api/today"} {
		if rec := get(h, target, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: %d", target, rec.Code)
		}
	}
	if rec := get(h, "/api/today", map[string]string{"X-Togavsu-Context-Token": "forged"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("forged header token: %d", rec.Code)
	}
	if f.calendarCalls() != 0 {
		t.Fatal("read the calendar without a viewer")
	}
}

// The JSON twin gives agents the same day, every page of it.
func TestTodayJSON(t *testing.T) {
	f := newFake(t)
	f.pageSize = 1
	f.events = []map[string]any{
		event("e1", "Fictional first", "other", chicago(t, 4, 8, 0), chicago(t, 4, 9, 0), false, matterID, attorneyID),
		event("e2", "Fictional second", "other", chicago(t, 4, 10, 0), chicago(t, 4, 11, 0), false, "", attorneyID),
		event("e3", "Fictional third", "deadline", chicago(t, 4, 17, 0), chicago(t, 4, 17, 0), false, "", attorneyID),
	}
	h := serve(t, f)
	rec := get(h, "/api/today", map[string]string{"X-Togavsu-Context-Token": "ctx-attorney"})
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("api: %d %s", rec.Code, rec.Body)
	}
	var d Docket
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if d.Date != "2026-12-04" || d.TimeZone != "America/Chicago" || len(d.Items) != 3 || f.calendarCalls() != 3 {
		t.Fatalf("docket %+v after %d calls", d, f.calendarCalls())
	}
	if d.Items[0].Matter != "2026-0007 Fictional Story estate plan" || d.Items[0].Time != "8:00 AM to 9:00 AM" || d.Items[2].Time != "5:00 PM" {
		t.Fatalf("items %+v", d.Items)
	}
}

// A firm with no time zone falls back to UTC and says so.
func TestNoFirmZone(t *testing.T) {
	f := newFake(t)
	f.zone = ""
	h := serve(t, f)
	rec := get(h, "/widget?context=ctx-attorney", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "today follows UTC") || !strings.Contains(rec.Body.String(), "Nothing on your calendar today.") {
		t.Fatalf("widget: %d %s", rec.Code, rec.Body)
	}
	if q := f.queries[0]; q.Get("from_time") != "2026-12-05T00:00:00Z" {
		t.Fatalf("UTC day %v", q)
	}
}

// A core that doesn't answer gets a plain message, not a stack of errors.
func TestCoreDown(t *testing.T) {
	f := newFake(t)
	f.fail = true
	h := serve(t, f)
	rec := get(h, "/widget?context=ctx-attorney", nil)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "reach Togavsu right now") {
		t.Fatalf("widget: %d %s", rec.Code, rec.Body)
	}
}

// When the core can't be reached at all, a viewer with a token is told to try again,
// not to sign in.
func TestCoreUnreachable(t *testing.T) {
	srv := New(Config{Core: "http://127.0.0.1:1", Token: "test-token", Log: log.New(io.Discard, "", 0)})
	h := srv.Handler()
	rec := get(h, "/widget?context=ctx-attorney", nil)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "reach Togavsu right now") {
		t.Fatalf("widget: %d %s", rec.Code, rec.Body)
	}
	if rec = get(h, "/api/today?context=ctx-attorney", nil); rec.Code != http.StatusBadGateway {
		t.Fatalf("today: %d %s", rec.Code, rec.Body)
	}
	if rec = get(h, "/widget", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d %s", rec.Code, rec.Body)
	}
}

// An item that started yesterday or runs into tomorrow shows the part that's today.
func TestTimeOfDayAcrossMidnight(t *testing.T) {
	loc, _ := time.LoadLocation("America/Chicago")
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, loc)
	end := start.AddDate(0, 0, 1)
	at := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, loc) }
	for _, c := range []struct {
		from, to time.Time
		want     string
	}{
		{at(3, 22), at(4, 2), "Until 2:00 AM"},
		{at(4, 22), at(5, 2), "10:00 PM on"},
		{at(3, 22), at(5, 2), "All day"},
	} {
		if got := timeOfDay(calendarEvent{StartsAt: c.from, EndsAt: c.to}, loc, start, end); got != c.want {
			t.Errorf("%s to %s: %q, want %q", c.from, c.to, got, c.want)
		}
	}
}

func TestStatic(t *testing.T) {
	h := New(Config{}).Handler()
	for name, ct := range map[string]string{"style.css": "text/css", "docket.js": "text/javascript"} {
		rec := get(h, "/static/"+name, nil)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), ct) {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	if rec := get(h, "/static/secret.txt", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("other file: %d", rec.Code)
	}
	if rec := get(h, "/healthz", nil); rec.Code != http.StatusOK {
		t.Fatalf("healthz: %d", rec.Code)
	}
}

// The repair report's 4 to 4:30 PM court appearance, seeded with the admin, the
// attorney and the staff as participants: each of them sees it on today's docket at
// 4:00 PM, labelled Court and linked to the calendar event, and an item on someone
// else's calendar in the same list stays off every one of them.
func TestCourtEventForParticipants(t *testing.T) {
	f := newFake(t)
	court := event("e1", "Fictional court appearance", "court_date", chicago(t, 4, 16, 0), chicago(t, 4, 16, 30), false, "", attorneyID, adminID, staffID)
	court["location"] = "Fictional Courthouse"
	meeting := event("e0", "Fictional morning meeting", "client_meeting", chicago(t, 4, 9, 0), chicago(t, 4, 10, 0), false, matterID, attorneyID)
	f.events = []map[string]any{court, meeting}
	h := serve(t, f)
	for _, ctx := range []string{"ctx-admin", "ctx-attorney", "ctx-staff"} {
		rec := get(h, "/widget?context="+ctx, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s widget: %d %s", ctx, rec.Code, rec.Body)
		}
		body := rec.Body.String()
		for _, want := range []string{"Fictional court appearance", "4:00 PM to 4:30 PM", `<span class="kind">Court</span>`,
			`data-navigate="/calendar/events/e1"`, "Fictional Courthouse"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s widget lacks %q:\n%s", ctx, want, body)
			}
		}
	}
	// The attorney's docket lists the morning meeting before the court appearance,
	// each item linking to its own calendar event.
	body := get(h, "/widget?context=ctx-attorney", nil).Body.String()
	i0, i1 := strings.Index(body, `data-item="e0"`), strings.Index(body, `data-item="e1"`)
	if i0 < 0 || i1 < 0 || i0 > i1 {
		t.Errorf("the meeting should precede the court appearance:\n%s", body)
	}
	// The fake list ignores the core's user filter, so someone else's item arrives in
	// every answer; the module keeps it off. The real core would not return it at all.
	f.events = append(f.events, event("e2", "Fictional other people's item", "other", chicago(t, 4, 17, 0), chicago(t, 4, 18, 0), false, "", otherID))
	for _, ctx := range []string{"ctx-admin", "ctx-attorney", "ctx-staff"} {
		if body := get(h, "/widget?context="+ctx, nil).Body.String(); strings.Contains(body, "other people") {
			t.Errorf("%s widget shows someone else's item", ctx)
		}
	}
}

// An event synced from the viewer's own outside calendar, with no attendees: the core
// lists it for its external owner (calendar's matchEvent keeps an event when the viewer
// is an attendee or the event's external owner), My Calendar shows it, and the docket
// must too. The owner's docket shows it; nobody else's does. This is the repair
// report's missing 4 PM court event.
func TestOwnedEventShowsOnOwnersDocket(t *testing.T) {
	f := newFake(t)
	owned := event("e1", "Fictional court appearance", "court_date", chicago(t, 4, 16, 0), chicago(t, 4, 16, 30), false, "")
	owned["external_owner_user_id"] = attorneyID
	f.events = []map[string]any{owned}
	h := serve(t, f)
	rec := get(h, "/widget?context=ctx-attorney", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner widget: %d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	for _, want := range []string{"Fictional court appearance", "4:00 PM to 4:30 PM", `<span class="kind">Court</span>`} {
		if !strings.Contains(body, want) {
			t.Errorf("owner widget lacks %q:\n%s", want, body)
		}
	}
	j := get(h, "/api/today", map[string]string{"X-Togavsu-Context-Token": "ctx-attorney"})
	var d Docket
	if j.Code != http.StatusOK || json.Unmarshal(j.Body.Bytes(), &d) != nil || len(d.Items) != one || d.Items[zero].ID != "e1" {
		t.Fatalf("owner api: %d %s", j.Code, j.Body)
	}
	for _, ctx := range []string{"ctx-admin", "ctx-staff"} {
		if body := get(h, "/widget?context="+ctx, nil).Body.String(); strings.Contains(body, "Fictional court appearance") {
			t.Errorf("%s widget shows an event that is not theirs", ctx)
		}
	}
}

// One clear empty state per widget: every state of the page answers with at most one
// message paragraph and never a message beside a list. The firm-zone fallback note
// stands alone beside a list of items, and joins the single empty message when the day
// is empty, so an empty widget says its one clear thing once.
func TestOneEmptyStatePerWidget(t *testing.T) {
	messages := func(body string) int { return strings.Count(body, `class="empty"`) }
	meeting := event("e1", "Fictional meeting", "client_meeting", chicago(t, 4, 9, 0), chicago(t, 4, 10, 0), false, matterID, attorneyID)

	// An empty day: one message, no list, no note.
	f := newFake(t)
	body := get(serve(t, f), "/widget?context=ctx-attorney", nil).Body.String()
	if messages(body) != one || strings.Contains(body, "<ol>") || !strings.Contains(body, "Nothing on your calendar today.") {
		t.Errorf("empty day:\n%s", body)
	}
	// A day with items: the list, and no message.
	f = newFake(t)
	f.events = []map[string]any{meeting}
	body = get(serve(t, f), "/widget?context=ctx-attorney", nil).Body.String()
	if messages(body) != zero || !strings.Contains(body, "<ol>") {
		t.Errorf("items day:\n%s", body)
	}
	// The firm-zone fallback, empty day: the note joins the one empty message.
	f = newFake(t)
	f.zone = ""
	body = get(serve(t, f), "/widget?context=ctx-attorney", nil).Body.String()
	if messages(body) != one || strings.Contains(body, `class="note"`) || !strings.Contains(body, "so today follows UTC") {
		t.Errorf("empty day, no firm zone:\n%s", body)
	}
	// The firm-zone fallback, items day: the note stands alone beside the list. The
	// UTC day is December 5, so the item is on December 5 in UTC.
	f = newFake(t)
	f.zone = ""
	f.events = []map[string]any{event("e2", "Fictional meeting", "client_meeting", chicago(t, 5, 9, 0), chicago(t, 5, 10, 0), false, matterID, attorneyID)}
	body = get(serve(t, f), "/widget?context=ctx-attorney", nil).Body.String()
	if messages(body) != zero || !strings.Contains(body, `class="note"`) || !strings.Contains(body, "so today follows UTC") {
		t.Errorf("items day, no firm zone:\n%s", body)
	}
	// The core not answering: one message, no list.
	f = newFake(t)
	f.fail = true
	body = get(serve(t, f), "/widget?context=ctx-attorney", nil).Body.String()
	if messages(body) != one || strings.Contains(body, "<ol>") {
		t.Errorf("core down:\n%s", body)
	}
}

// The day window across Chicago's daylight transitions: the day before spring forward
// (March 8 2026), the 23-hour spring forward day itself, and the 25-hour fall back day
// (November 1 2026). Today is the firm's calendar day however many UTC hours it holds,
// and the 4 PM court event is on it at its wall-clock time.
func TestFirmDayWindowAtDaylightTransition(t *testing.T) {
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	at := func(month time.Month, day, hr, mi int) string {
		return time.Date(2026, month, day, hr, mi, 0, 0, loc).UTC().Format(time.RFC3339)
	}
	for _, tc := range []struct {
		name    string
		now     time.Time
		from    string
		to      string
		heading string
		starts  string
		ends    string
	}{
		{
			name:    "the day before spring forward",
			now:     time.Date(2026, 3, 7, 22, 0, 0, 0, time.UTC),
			from:    "2026-03-07T06:00:00Z",
			to:      "2026-03-08T06:00:00Z",
			heading: "Today, Saturday, March 7",
			starts:  at(time.March, 7, 16, 0),
			ends:    at(time.March, 7, 16, 30),
		},
		{
			name:    "the 23-hour spring forward day",
			now:     time.Date(2026, 3, 8, 15, 0, 0, 0, time.UTC),
			from:    "2026-03-08T06:00:00Z",
			to:      "2026-03-09T05:00:00Z",
			heading: "Today, Sunday, March 8",
			starts:  at(time.March, 8, 16, 0),
			ends:    at(time.March, 8, 16, 30),
		},
		{
			name:    "the 25-hour fall back day",
			now:     time.Date(2026, 11, 1, 18, 0, 0, 0, time.UTC),
			from:    "2026-11-01T05:00:00Z",
			to:      "2026-11-02T06:00:00Z",
			heading: "Today, Sunday, November 1",
			starts:  at(time.November, 1, 16, 0),
			ends:    at(time.November, 1, 16, 30),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.events = []map[string]any{event("e1", "Fictional court appearance", "court_date", tc.starts, tc.ends, false, "", attorneyID)}
			rec := get(serveAt(t, f, tc.now), "/widget?context=ctx-attorney", nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("widget: %d %s", rec.Code, rec.Body)
			}
			if q := f.queries[zero]; q.Get("from_time") != tc.from || q.Get("to_time") != tc.to {
				t.Errorf("window %s .. %s, want %s .. %s", q.Get("from_time"), q.Get("to_time"), tc.from, tc.to)
			}
			body := rec.Body.String()
			for _, want := range []string{tc.heading, "4:00 PM to 4:30 PM", "Fictional court appearance"} {
				if !strings.Contains(body, want) {
					t.Errorf("widget lacks %q:\n%s", want, body)
				}
			}
		})
	}
}

package docket

import (
	"crypto/ed25519"
	"encoding/json"
	"html"
	"net/http"
	"net/http/cookiejar"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

var frameSrc = regexp.MustCompile(`src="(/m/[^"]+)"`)

// widgetFor opens the home widget as u, follows the frame the core draws to the
// module's page with the viewer's context token, and returns the module's answer. ok
// is false when the core refuses the widget page itself.
func widgetFor(t *testing.T, c *coretest.Core, u *coretest.Client) (coretest.Resp, bool) {
	t.Helper()
	page := u.Do(http.MethodGet, "/modules/"+ID+"/widgets/today", nil)
	if page.Code != http.StatusOK {
		return page, false
	}
	for _, m := range frameSrc.FindAllStringSubmatch(page.Body, -1) {
		src := html.UnescapeString(m[1])
		if strings.HasPrefix(src, Prefix+"/") {
			return u.Do(http.MethodGet, src, nil), true
		}
	}
	t.Fatalf("no %s frame in the widget page: %s", ID, page.Body)
	return coretest.Resp{}, false
}

// widget opens the home widget as who, the way the browser does through the core's
// frame. See widgetFor.
func widget(t *testing.T, c *coretest.Core, who string) (coretest.Resp, bool) {
	return widgetFor(t, c, c.As(who).Client)
}

// signIn signs email in over the core's login API and returns a client for them, for
// a person the test made through the admin API rather than one coretest seeded.
func signIn(t *testing.T, c *coretest.Core, email, password string) *coretest.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	cl := &coretest.Client{T: t, Base: c.URL, HTTP: &http.Client{Jar: jar}}
	login := cl.Must(http.StatusOK, http.MethodPost, "/api/v1/auth/login", map[string]string{"email": email, "password": password})
	if login.JSON["status"] != "authenticated" {
		t.Fatalf("sign-in %s: %s", email, login.Body)
	}
	cl.CSRF, _ = login.JSON["csrf_token"].(string)
	return cl
}

// TestAcceptance runs the module against the real core: signed install, admin approval,
// calendar items made through the core API, and the widget as each role sees it.
func TestAcceptance(t *testing.T) {
	c := coretest.New(t)
	c.Serve(ID, func(m coretest.Module) http.Handler {
		return New(Config{Core: m.CoreURL, Token: m.Token}).Handler()
	})
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := Build(priv)
	if err != nil {
		t.Fatal(err)
	}
	c.TrustKey("Today's Docket test key", pub)
	c.Install(signed)
	c.ApproveAll(ID)
	if dep := c.Last(ID); dep.Version != Version || dep.Secrets["togavsu_api_token"] == "" {
		t.Fatalf("deployment: %+v", dep)
	}

	// Today in the firm's zone, read the way the module reads it.
	firm := c.Admin.Must(http.StatusOK, http.MethodGet, "/api/v1/firm-profile", nil)
	var profile struct {
		TimeZone string `json:"time_zone"`
	}
	if err := json.Unmarshal([]byte(firm.Body), &profile); err != nil {
		t.Fatal(err)
	}
	loc := time.UTC
	if profile.TimeZone != "" {
		if loc, err = time.LoadLocation(profile.TimeZone); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().In(loc)
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	at := func(days, hour int) string {
		return day.AddDate(0, 0, days).Add(time.Duration(hour) * time.Hour).UTC().Format(time.RFC3339)
	}
	add := func(title, matter, place string, days, hour int, who ...string) {
		t.Helper()
		body := map[string]any{"title": title, "kind": "client_meeting", "starts_at": at(days, hour), "ends_at": at(days, hour+1),
			"location": place, "attendee_user_ids": who}
		if matter != "" {
			body["matter_id"] = matter
		}
		c.Admin.Must(http.StatusCreated, http.MethodPost, "/api/v1/calendar-events", body)
	}
	add("Fictional open matter meeting", c.Open, "Fictional Room A", 0, 9, c.Attorney.ID, c.Staff.ID)
	second, _ := c.Matter("Fictional second matter", "", nil)
	add("Fictional second matter hearing", second, "Fictional Courtroom 2", 0, 11, c.Attorney.ID, c.Staff.ID)
	add("Fictional staff only item", "", "", 0, 14, c.Staff.ID)
	add("Fictional tomorrow item", c.Open, "", 1, 9, c.Attorney.ID, c.Staff.ID)
	add("Fictional yesterday item", c.Open, "", -1, 9, c.Attorney.ID, c.Staff.ID)

	// The attorney sees their two items today, with the matter and place.
	r, ok := widget(t, c, coretest.Attorney)
	if !ok || r.Code != http.StatusOK {
		t.Fatalf("attorney widget: %d %s", r.Code, r.Body)
	}
	for _, want := range []string{"Fictional open matter meeting", "Fictional second matter hearing", "Fictional Room A", "Fictional Courtroom 2", "9:00 AM to 10:00 AM"} {
		if !strings.Contains(r.Body, want) {
			t.Errorf("attorney widget lacks %q:\n%s", want, r.Body)
		}
	}
	for _, not := range []string{"staff only", "tomorrow item", "yesterday item"} {
		if strings.Contains(r.Body, not) {
			t.Errorf("attorney widget shows %q", not)
		}
	}
	// Staff see their three items today, on every matter.
	r, ok = widget(t, c, coretest.Staff)
	if !ok || r.Code != http.StatusOK {
		t.Fatalf("staff widget: %d %s", r.Code, r.Body)
	}
	for _, want := range []string{"Fictional open matter meeting", "Fictional second matter hearing", "Fictional staff only item"} {
		if !strings.Contains(r.Body, want) {
			t.Errorf("staff widget lacks %q:\n%s", want, r.Body)
		}
	}
	// The admin is on nothing today.
	if r, ok = widget(t, c, coretest.Admin); !ok || r.Code != http.StatusOK || !strings.Contains(r.Body, "Nothing on your calendar today.") {
		t.Fatalf("admin widget: %d %s", r.Code, r.Body)
	}

	// The widget is in the attorney's catalog and not in the accountant's or client's.
	if l := c.Attorney.Must(http.StatusOK, http.MethodGet, "/api/v1/widgets", nil); !strings.Contains(l.Body, ID+".today") {
		t.Fatalf("attorney catalog: %s", l.Body)
	}
	for _, who := range []string{coretest.Accountant, coretest.ClientRole} {
		if l := c.As(who).Do(http.MethodGet, "/api/v1/widgets", nil); strings.Contains(l.Body, ID+".today") {
			t.Fatalf("%s catalog lists the widget: %s", who, l.Body)
		}
		// Opened by hand, the widget shows them nothing.
		r, _ := widget(t, c, who)
		if r.Code == http.StatusOK || strings.Contains(r.Body, "Fictional") {
			t.Fatalf("%s widget: %d %s", who, r.Code, r.Body)
		}
	}

	// Agents get the same day as JSON with the viewer's context token.
	tok := c.ContextFor(coretest.Attorney, ID, "")
	j := c.Attorney.Do(http.MethodGet, Prefix+"/api/today", nil, coretest.ContextHeader, tok)
	var d Docket
	if j.Code != http.StatusOK || json.Unmarshal([]byte(j.Body), &d) != nil || len(d.Items) != 2 || d.Date != day.Format(time.DateOnly) {
		t.Fatalf("api today: %d %s", j.Code, j.Body)
	}
	if d.Items[0].Matter == "" || d.Items[1].Matter == "" {
		t.Fatalf("items lack matter labels: %+v", d.Items)
	}

	c.Uninstall(ID, true)
	if r := c.Attorney.Do(http.MethodGet, "/modules/"+ID+"/widgets/today", nil); r.Code != http.StatusNotFound {
		t.Fatalf("the widget outlived uninstall: %d", r.Code)
	}
}

// TestCourtEventAcceptance runs the repair report's scenario against the real core: a
// 4 to 4:30 PM court appearance with the admin, the attorney and the staff as
// participants, compared with My Calendar, kept off an unrelated user's docket,
// edited, rescheduled across midnight, cancelled, and the widget kept across a saved
// layout reload.
func TestCourtEventAcceptance(t *testing.T) {
	c := coretest.New(t)
	c.Serve(ID, func(m coretest.Module) http.Handler {
		return New(Config{Core: m.CoreURL, Token: m.Token}).Handler()
	})
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := Build(priv)
	if err != nil {
		t.Fatal(err)
	}
	c.TrustKey("Today's Docket court event key", pub)
	c.Install(signed)
	c.ApproveAll(ID)

	// Today in the firm's zone, read the way the module reads it.
	firm := c.Admin.Must(http.StatusOK, http.MethodGet, "/api/v1/firm-profile", nil)
	var profile struct {
		TimeZone string `json:"time_zone"`
	}
	if err := json.Unmarshal([]byte(firm.Body), &profile); err != nil {
		t.Fatal(err)
	}
	loc := time.UTC
	if profile.TimeZone != "" {
		if loc, err = time.LoadLocation(profile.TimeZone); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().In(loc)
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	at := func(days, hour, min int) string {
		return day.AddDate(0, 0, days).Add(time.Duration(hour)*time.Hour + time.Duration(min)*time.Minute).UTC().Format(time.RFC3339)
	}

	// The 4 to 4:30 PM court appearance, with the admin, the attorney and the staff
	// as participants.
	court := c.Admin.Must(http.StatusCreated, http.MethodPost, "/api/v1/calendar-events", map[string]any{
		"title": "Fictional court appearance", "kind": "court_date",
		"starts_at": at(0, 16, 0), "ends_at": at(0, 16, 30),
		"location":          "Fictional Courthouse",
		"attendee_user_ids": []string{c.Admin.ID, c.Attorney.ID, c.Staff.ID},
	})
	courtID, _ := court.JSON["id"].(string)
	if courtID == "" {
		t.Fatalf("court event: %s", court.Body)
	}

	// Each participant sees it on today's docket: the title, the time, the kind, the
	// place, and a link to the calendar event. My Calendar shows the same event on
	// the same day.
	for _, u := range []*coretest.User{c.Admin, c.Attorney, c.Staff} {
		r, ok := widgetFor(t, c, u.Client)
		if !ok || r.Code != http.StatusOK {
			t.Fatalf("%s widget: %d %s", u.Role, r.Code, r.Body)
		}
		for _, want := range []string{"Fictional court appearance", "4:00 PM to 4:30 PM", `<span class="kind">Court</span>`,
			`data-navigate="/calendar/events/` + courtID + `"`, "Fictional Courthouse"} {
			if !strings.Contains(r.Body, want) {
				t.Errorf("%s widget lacks %q:\n%s", u.Role, want, r.Body)
			}
		}
		page := u.Must(http.StatusOK, http.MethodGet, "/calendar?view=day&date="+day.Format(time.DateOnly), nil)
		if !strings.Contains(page.Body, "Fictional court appearance") {
			t.Errorf("%s My Calendar lacks the court event:\n%s", u.Role, page.Body)
		}
	}

	// A 9 AM meeting for the attorney and the staff: their dockets list it before the
	// court appearance, each item linking to its own calendar event.
	meeting := c.Admin.Must(http.StatusCreated, http.MethodPost, "/api/v1/calendar-events", map[string]any{
		"title": "Fictional morning meeting", "kind": "client_meeting",
		"starts_at": at(0, 9, 0), "ends_at": at(0, 10, 0),
		"attendee_user_ids": []string{c.Attorney.ID, c.Staff.ID},
	})
	meetingID, _ := meeting.JSON["id"].(string)
	for _, u := range []*coretest.User{c.Attorney, c.Staff} {
		r, ok := widgetFor(t, c, u.Client)
		if !ok || r.Code != http.StatusOK {
			t.Fatalf("%s widget: %d %s", u.Role, r.Code, r.Body)
		}
		i0 := strings.Index(r.Body, `data-item="`+meetingID+`"`)
		i1 := strings.Index(r.Body, `data-item="`+courtID+`"`)
		if i0 < 0 || i1 < 0 || i0 > i1 {
			t.Errorf("%s: the meeting should precede the court appearance:\n%s", u.Role, r.Body)
		}
	}

	// An unrelated user who can read the calendar sees nothing of it.
	const unrelatedPassword = "synthetic-unrelated-password"
	c.Admin.Must(http.StatusCreated, http.MethodPost, "/api/v1/users", map[string]any{
		"name": "Fictional Unrelated", "email": "unrelated@example.test", "roles": []string{"staff"},
		"password": unrelatedPassword,
	})
	r, ok := widgetFor(t, c, signIn(t, c, "unrelated@example.test", unrelatedPassword))
	if !ok || r.Code != http.StatusOK || strings.Contains(r.Body, "Fictional court appearance") || !strings.Contains(r.Body, "Nothing on your calendar today.") {
		t.Fatalf("unrelated widget: %d %s", r.Code, r.Body)
	}

	// Edited to 4:15, the docket shows the new time.
	c.Admin.Must(http.StatusOK, http.MethodPatch, "/api/v1/calendar-events/"+courtID, map[string]any{
		"starts_at": at(0, 16, 15), "ends_at": at(0, 16, 45),
	})
	r, _ = widgetFor(t, c, c.Attorney.Client)
	if !strings.Contains(r.Body, "4:15 PM to 4:45 PM") || strings.Contains(r.Body, "4:00 PM to 4:30 PM") {
		t.Fatalf("edited widget: %s", r.Body)
	}

	// Rescheduled across midnight, the item shows its start time and that it runs on.
	c.Admin.Must(http.StatusOK, http.MethodPatch, "/api/v1/calendar-events/"+courtID, map[string]any{
		"starts_at": at(0, 23, 30), "ends_at": at(1, 0, 30),
	})
	r, _ = widgetFor(t, c, c.Attorney.Client)
	if !strings.Contains(r.Body, "11:30 PM on") {
		t.Fatalf("overnight widget: %s", r.Body)
	}

	// Cancelled, the item is off every docket, and the admin's day is empty.
	c.Admin.Must(http.StatusNoContent, http.MethodDelete, "/api/v1/calendar-events/"+courtID, nil)
	for _, u := range []*coretest.User{c.Admin, c.Attorney, c.Staff} {
		r, ok := widgetFor(t, c, u.Client)
		if !ok || r.Code != http.StatusOK || strings.Contains(r.Body, "Fictional court appearance") {
			t.Fatalf("%s widget after cancel: %d %s", u.Role, r.Code, r.Body)
		}
	}
	if r, _ = widgetFor(t, c, c.Admin.Client); !strings.Contains(r.Body, "Nothing on your calendar today.") {
		t.Fatalf("admin widget after cancel: %s", r.Body)
	}

	// The widget survives a saved layout reload: the attorney places it on the home
	// screen, reloads the home screen, and it is still there.
	c.Attorney.Must(http.StatusOK, http.MethodPut, "/api/v1/me/layout", map[string]any{
		"widgets": []map[string]any{{"widget_id": ID + ".today", "x": 0, "y": 0, "w": 6, "h": 3}},
	})
	for range 2 {
		home := c.Attorney.Must(http.StatusOK, http.MethodGet, "/", nil)
		if !strings.Contains(home.Body, ID+".today") {
			t.Fatalf("home without the widget: %s", home.Body)
		}
	}
}

// TestHomeCardFrameRow documents a core-side gap the module cannot fix with the public
// kit, as the repair brief asks: the repair report saw "empty widgets repeated the
// title", and the repetition is in the core's home card, not in the module. The core's
// widget source (internal/modules access.go, widgetSource) answers every module widget
// with one frame row titled the same as the widget, and the home template renders the
// card heading and that row side by side, so the manifest widget title appears twice
// on every home card. The manifest's Widget type has no row fields, WidgetRow.Subtitle
// exists but the core never sets it for a module widget, and modulekit exposes no
// interface for a module to name a widget's row. This test is the minimal fixture: it
// pins the behavior, so a core fix that changes it shows up here first and the gap
// note in docs/build/repair/e02.md can be retired.
func TestHomeCardFrameRow(t *testing.T) {
	c := coretest.New(t)
	c.Serve(ID, func(m coretest.Module) http.Handler {
		return New(Config{Core: m.CoreURL, Token: m.Token}).Handler()
	})
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := Build(priv)
	if err != nil {
		t.Fatal(err)
	}
	c.TrustKey("Today's Docket frame row key", pub)
	c.Install(signed)
	c.ApproveAll(ID)
	c.Attorney.Must(http.StatusOK, http.MethodPut, "/api/v1/me/layout", map[string]any{
		"widgets": []map[string]any{{"widget_id": ID + ".today", "x": 0, "y": 0, "w": 6, "h": 3}},
	})
	home := c.Attorney.Must(http.StatusOK, http.MethodGet, "/", nil)
	i := strings.Index(home.Body, `data-widget-id="`+ID+".today")
	if i < 0 {
		t.Fatalf("no docket card on the home screen: %s", home.Body)
	}
	section := home.Body[i:]
	if j := strings.Index(section, "</section>"); j >= 0 {
		section = section[:j]
	}
	// The card heading and the core-generated frame row both carry the manifest
	// widget's title.
	if !strings.Contains(section, `class="widget-title">Today&#39;s docket</a>`) || !strings.Contains(section, `class="row-title">Today&#39;s docket</span>`) {
		t.Fatalf("the home card no longer repeats the widget title; the core gap may be fixed:\n%s", section)
	}
}

package docket

import (
	"crypto/ed25519"
	"encoding/json"
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

var frameSrc = regexp.MustCompile(`src="(/m/[^"]+)"`)

// widget opens the home widget as who, follows the frame the core draws to the module's
// page with the viewer's context token, and returns the module's answer. ok is false
// when the core refuses the widget page itself.
func widget(t *testing.T, c *coretest.Core, who string) (coretest.Resp, bool) {
	t.Helper()
	u := c.As(who)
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
		// The admin is outside the wall, so the attorney adds the walled matter's item.
		by := c.Admin
		if matter == c.Walled {
			by = c.Attorney
		}
		by.Must(http.StatusCreated, http.MethodPost, "/api/v1/calendar-events", body)
	}
	add("Fictional open matter meeting", c.Open, "Fictional Room A", 0, 9, c.Attorney.ID, c.Staff.ID)
	add("Fictional walled matter hearing", c.Walled, "Fictional Courtroom 2", 0, 11, c.Attorney.ID)
	add("Fictional staff only item", "", "", 0, 14, c.Staff.ID)
	add("Fictional tomorrow item", c.Open, "", 1, 9, c.Attorney.ID, c.Staff.ID)
	add("Fictional yesterday item", c.Open, "", -1, 9, c.Attorney.ID, c.Staff.ID)

	// The attorney inside the wall sees their two items today, with the matter and place.
	r, ok := widget(t, c, coretest.Attorney)
	if !ok || r.Code != http.StatusOK {
		t.Fatalf("attorney widget: %d %s", r.Code, r.Body)
	}
	for _, want := range []string{"Fictional open matter meeting", "Fictional walled matter hearing", "Fictional Room A", "Fictional Courtroom 2", "9:00 AM to 10:00 AM"} {
		if !strings.Contains(r.Body, want) {
			t.Errorf("attorney widget lacks %q:\n%s", want, r.Body)
		}
	}
	for _, not := range []string{"staff only", "tomorrow item", "yesterday item"} {
		if strings.Contains(r.Body, not) {
			t.Errorf("attorney widget shows %q", not)
		}
	}
	// Staff, outside the wall, see their own two items and nothing walled.
	r, ok = widget(t, c, coretest.Staff)
	if !ok || r.Code != http.StatusOK || !strings.Contains(r.Body, "Fictional open matter meeting") || !strings.Contains(r.Body, "Fictional staff only item") {
		t.Fatalf("staff widget: %d %s", r.Code, r.Body)
	}
	if strings.Contains(r.Body, "walled") {
		t.Fatalf("staff see the walled item: %s", r.Body)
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

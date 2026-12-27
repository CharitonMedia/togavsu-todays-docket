package docket

import (
	"crypto/ed25519"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// The E02 repair report (docs/build/repair/e02.md) asks for before and after UI
// evidence with persisted results. These tests render the widget's states and the home
// card that frames it, and persist the HTML when TOGAVSU_EVIDENCE_DIR names a directory
// (docs/build/repair/evidence/before for the shipped code, .../after for the repair).
// Without the variable they skip, so an ordinary go test run persists nothing.

func evidenceDir(t *testing.T) string {
	t.Helper()
	dir := strings.TrimSpace(os.Getenv("TOGAVSU_EVIDENCE_DIR"))
	if dir == "" {
		t.Skip("TOGAVSU_EVIDENCE_DIR is not set")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeEvidence(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestEvidenceWidgetPages persists the widget page in each state it can answer with,
// drawn against the fake core: the repair report's day (a morning meeting and the
// 4 to 4:30 PM court appearance with the admin, the attorney and the staff as
// participants), an empty day, an empty day with no firm zone, an event on the
// viewer's own outside calendar (the core lists it for its owner, so the docket must
// too), and the core not answering.
func TestEvidenceWidgetPages(t *testing.T) {
	dir := evidenceDir(t)

	// Items: the repair report's day, as the attorney sees it.
	items := newFake(t)
	court := event("e2", "Fictional court appearance", "court_date", chicago(t, 4, 16, 0), chicago(t, 4, 16, 30), false, "", attorneyID, adminID, staffID)
	court["location"] = "Fictional Courthouse"
	items.events = []map[string]any{
		event("e1", "Fictional morning meeting", "client_meeting", chicago(t, 4, 9, 0), chicago(t, 4, 10, 0), false, matterID, attorneyID),
		court,
	}
	writeEvidence(t, dir, "widget-items.html", get(serve(t, items), "/widget?context=ctx-attorney", nil).Body.String())

	// Empty: a signed-in viewer with nothing on today's calendar.
	empty := newFake(t)
	writeEvidence(t, dir, "widget-empty.html", get(serve(t, empty), "/widget?context=ctx-attorney", nil).Body.String())

	// Empty with no firm zone: the one empty message carries the UTC fallback note,
	// so the widget says its one clear thing once.
	noZone := newFake(t)
	noZone.zone = ""
	writeEvidence(t, dir, "widget-empty-no-zone.html", get(serve(t, noZone), "/widget?context=ctx-attorney", nil).Body.String())

	// The viewer's own outside calendar: an event synced for the attorney with no
	// attendees. The core's list keeps an event for its external owner (calendar's
	// matchEvent: attendee or external owner), and My Calendar shows it, so the docket
	// must show it too.
	own := newFake(t)
	owned := event("e3", "Fictional court appearance", "court_date", chicago(t, 4, 16, 0), chicago(t, 4, 16, 30), false, "")
	owned["external_owner_user_id"] = attorneyID
	owned["location"] = "Fictional Courthouse"
	own.events = []map[string]any{owned}
	writeEvidence(t, dir, "widget-owned-event.html", get(serve(t, own), "/widget?context=ctx-attorney", nil).Body.String())

	// The core not answering.
	down := newFake(t)
	down.fail = true
	writeEvidence(t, dir, "widget-error.html", get(serve(t, down), "/widget?context=ctx-attorney", nil).Body.String())
}

// TestEvidenceHomeCard persists the home screen that frames the widget, against the
// real core: the attorney's home card, the frame page the card's row opens, and the
// widget page inside that frame. The home card is the core's: its title heading and
// its row are both the manifest widget's title, which is the repeated title the
// repair report saw on an empty widget.
func TestEvidenceHomeCard(t *testing.T) {
	dir := evidenceDir(t)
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
	c.TrustKey("Today's Docket evidence key", pub)
	c.Install(signed)
	c.ApproveAll(ID)

	// The widget on the attorney's home, the way saving a layout places it.
	c.Attorney.Must(http.StatusOK, http.MethodPut, "/api/v1/me/layout", map[string]any{
		"widgets": []map[string]any{{"widget_id": ID + ".today", "x": 0, "y": 0, "w": 6, "h": 3}},
	})
	writeEvidence(t, dir, "home-card.html", c.Attorney.Must(http.StatusOK, http.MethodGet, "/", nil).Body)
	writeEvidence(t, dir, "frame-page.html", c.Attorney.Must(http.StatusOK, http.MethodGet, "/modules/"+ID+"/widgets/today", nil).Body)
	if r, ok := widget(t, c, coretest.Attorney); ok {
		writeEvidence(t, dir, "widget-page.html", r.Body)
	}
}

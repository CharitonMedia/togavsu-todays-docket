package docket

import (
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

func files(t *testing.T) map[string][]byte {
	t.Helper()
	f, err := modulekit.ReadDir("package")
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := Files()
	if err != nil {
		t.Fatal(err)
	}
	if len(f) != len(embedded) {
		t.Fatalf("the package directory has %d files and the embedded package %d", len(f), len(embedded))
	}
	for k, v := range f {
		if string(embedded[k]) != string(v) {
			t.Fatalf("embedded %s differs from the package directory", k)
		}
	}
	return f
}

// The package holds only the manifest, and the manifest asks for the narrowest reads:
// calendar, matter, and firm reads, nothing that writes, no outside hosts, and a widget
// that only admins, attorneys, and staff can add.
func TestManifestShape(t *testing.T) {
	f := files(t)
	if len(f) != 1 {
		t.Fatalf("package files: %d, want only togavsu-module.yaml", len(f))
	}
	m := string(f["togavsu-module.yaml"])
	for _, want := range []string{"id: " + ID + "\n", `version: "` + Version + `"`, "network: []", "roles: [admin, attorney, staff]",
		"page: /calendar", "license: Same as Togavsu", "price: Free"} {
		if !strings.Contains(m, want) {
			t.Errorf("manifest lacks %q", want)
		}
	}
	scopes := regexp.MustCompile(`(?m)^  - scope: (\S+)$`).FindAllStringSubmatch(m, -1)
	var got []string
	for _, s := range scopes {
		got = append(got, s[1])
	}
	if strings.Join(got, " ") != "calendar:read matters:read firm:read" {
		t.Fatalf("scopes %v", got)
	}
	pkg, _, err := modulekit.Check(f)
	if err != nil {
		t.Fatal(err)
	}
	if pkg.Manifest.ID != ID || pkg.Manifest.Version != Version {
		t.Fatalf("checked %s %s", pkg.Manifest.ID, pkg.Manifest.Version)
	}
}

// Every path the manifest declares is served: without a context token a page answers
// 401, never the mux's 404.
func TestManifestPathsServed(t *testing.T) {
	m := string(files(t)["togavsu-module.yaml"])
	h := New(Config{}).Handler()
	for _, match := range regexp.MustCompile(`(?m)^\s+path: (/\S*)$`).FindAllStringSubmatch(m, -1) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, match[1], nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s = %d, want 401", match[1], rec.Code)
		}
	}
}

// The package archived and signed: the core's install checks pass, the signed file
// verifies with its key, and an untrusted signer or a changed package is refused.
func TestBuildSignVerify(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := Build(priv)
	if err != nil {
		t.Fatal(err)
	}
	v, _, err := modulekit.VerifyFile(signed, []modulekit.TrustedKey{modulekit.Trust(pub)})
	if err != nil || v.ModuleID != ID {
		t.Fatalf("verify: %s %v", v.ModuleID, err)
	}
	other, _, _ := ed25519.GenerateKey(nil)
	if _, _, err := modulekit.VerifyFile(signed, []modulekit.TrustedKey{modulekit.Trust(other)}); modulekit.Code(err) != modulekit.CodeUnsigned {
		t.Fatalf("untrusted signer: %q %v", modulekit.Code(err), err)
	}
	f := files(t)
	f["togavsu-module.yaml"] = append(f["togavsu-module.yaml"], []byte("\n# changed\n")...)
	changed, err := modulekit.Archive(f)
	if err != nil {
		t.Fatal(err)
	}
	_, otherPriv, _ := ed25519.GenerateKey(nil)
	resigned, err := modulekit.SignFile(otherPriv, changed)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := modulekit.VerifyFile(resigned, []modulekit.TrustedKey{modulekit.Trust(pub)}); err == nil {
		t.Fatal("a package signed by another key verified")
	}
}

// The module's Go source passes the core's settings source check (AC-030): no
// environment reads and no numeric configuration literal outside a setting.
func TestCheckSource(t *testing.T) {
	if err := modulekit.CheckSource("."); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	src := "package m\n\nimport \"os\"\n\nfunc f() string { return os.Getenv(\"X\") }\n"
	if err := os.WriteFile(filepath.Join(dir, "m.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if modulekit.CheckSource(dir) == nil {
		t.Fatal("the check passed an environment read")
	}
}

package docket

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// openapi.json must list every JSON endpoint, because the core makes an agent tool from
// each operation in it. An endpoint missing from the file is one an agent can't call.

// apiRoutes reads the "METHOD /api/..." patterns registered in the package's Go files.
func apiRoutes(t *testing.T) []string {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	pattern := regexp.MustCompile(`HandleFunc\("([A-Z]+ /api/[^"]*)"`)
	var routes []string
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range pattern.FindAllStringSubmatch(string(src), -1) {
			routes = append(routes, m[1])
		}
	}
	if len(routes) == 0 {
		t.Fatal("found no /api/ routes; did the registrations move?")
	}
	return routes
}

// operations reads openapi.json into "METHOD /path" keys.
func operations(t *testing.T) map[string]map[string]any {
	t.Helper()
	var doc struct {
		Servers []struct {
			URL string `json:"url"`
		} `json:"servers"`
		Paths map[string]map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(openapiJSON, &doc); err != nil {
		t.Fatalf("openapi.json is not valid JSON: %v", err)
	}
	if len(doc.Servers) != 1 || doc.Servers[0].URL != Prefix {
		t.Fatalf("servers: %+v, want one with url %s", doc.Servers, Prefix)
	}
	ops := map[string]map[string]any{}
	for path, methods := range doc.Paths {
		for method, op := range methods {
			ops[strings.ToUpper(method)+" "+path] = op
		}
	}
	return ops
}

func TestOpenAPIListsEveryEndpoint(t *testing.T) {
	ops := operations(t)
	registered := map[string]bool{}
	for _, route := range apiRoutes(t) {
		registered[route] = true
		if route == "GET /api/openapi.json" {
			continue
		}
		if ops[route] == nil {
			t.Errorf("%s is registered but missing from openapi.json", route)
		}
	}
	seen := map[string]string{}
	for key, op := range ops {
		if !registered[key] {
			t.Errorf("openapi.json lists %s, which the module doesn't serve", key)
		}
		id, _ := op["operationId"].(string)
		summary, _ := op["summary"].(string)
		if id == "" || summary == "" {
			t.Errorf("%s needs an operationId and a summary", key)
		}
		if other, dup := seen[id]; dup {
			t.Errorf("%s and %s share operationId %q", key, other, id)
		}
		seen[id] = key
	}
}

// openapi.json is served without a context token, as JSON, and calls nothing on the core.
func TestOpenAPIServed(t *testing.T) {
	f := newFake(t)
	rec := get(serve(t, f), "/api/openapi.json", nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" || rec.Body.String() != string(openapiJSON) {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if len(f.calls) != 0 {
		t.Fatalf("serving openapi.json called the core: %v", f.calls)
	}
}

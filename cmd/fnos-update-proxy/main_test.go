package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"vocat/internal/update"
)

func testGateway(t *testing.T) (*gateway, *string, *int) {
	t.Helper()
	version := "0.3.35"
	calls := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ordinary" {
			w.Write([]byte("ordinary backend response"))
			return
		}
		if r.Header.Get("Cookie") != "session=valid" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/api/auth/session":
			w.Write([]byte(`{"data":{"authenticated":true,"csrf_token":"csrf"}}`))
		case "/api/system/info":
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"version": version}})
		default:
			t.Errorf("update endpoint leaked to backend: %s", r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(backend.Close)
	u, _ := url.Parse(backend.URL)
	g := &gateway{backend: u, proxy: httputil.NewSingleHostReverseProxy(u), client: backend.Client(), database: filepath.Join(t.TempDir(), "test.db")}
	g.check = func(_ context.Context, current string) (update.CheckResult, error) {
		calls++
		available, err := update.IsNewerVersion(current, "0.3.36")
		return update.CheckResult{Available: available, Latest: "0.3.36", Current: current}, err
	}
	g.apply = func(context.Context) (update.CheckResult, error) {
		version = "0.3.36"
		return update.CheckResult{Applied: true, Latest: version}, nil
	}
	return g, &version, &calls
}
func request(g *gateway, method, path, cookie, csrf, origin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://nas:7575"+path, strings.NewReader(`{}`))
	r.Header.Set("Cookie", cookie)
	r.Header.Set("X-CSRF-Token", csrf)
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	return w
}
func TestUpdateAuthorization(t *testing.T) {
	g, _, calls := testGateway(t)
	for _, tc := range []struct {
		method, cookie, csrf, origin string
		want                         int
	}{
		{"GET", "session=valid", "csrf", "", 405},
		{"POST", "", "csrf", "", 403},
		{"POST", "session=valid", "", "", 403},
		{"POST", "session=valid", "wrong", "", 403},
		{"POST", "session=valid", "csrf", "https://evil.example", 403},
	} {
		w := request(g, tc.method, "/api/system/update/apply", tc.cookie, tc.csrf, tc.origin)
		if w.Code != tc.want {
			t.Fatalf("got %d: %s", w.Code, w.Body.String())
		}
	}
	if *calls != 0 {
		t.Fatal("unauthorized request reached release source")
	}
}
func TestOfficialBinaryReplacementKeepsUpdateGateway(t *testing.T) {
	g, version, calls := testGateway(t)
	w := request(g, "GET", "/api/system/update/check", "session=valid", "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"available":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
	w = request(g, "POST", "/api/system/update/apply", "session=valid", "csrf", "http://nas:7575")
	if w.Code != 200 || *version != "0.3.36" || !strings.Contains(w.Body.String(), `"reauthentication_required":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
	// The backend now reports the new official version. Its update endpoint must
	// still never receive a check; the separately running helper handles it.
	w = request(g, "GET", "/api/system/update/check", "session=valid", "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"available":false`) || *calls != 3 {
		t.Fatal(w.Code, w.Body.String(), *calls)
	}
	w = request(g, "GET", "/ordinary", "", "", "")
	if w.Code != 200 || w.Body.String() != "ordinary backend response" {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestAlternateUpdatePathsCannotBypassHelper(t *testing.T) {
	g, _, calls := testGateway(t)
	for _, path := range []string{"/api/system/update/apply/", "/api///system/update/apply//"} {
		w := request(g, "POST", path, "", "", "")
		if w.Code != 403 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	if *calls != 0 {
		t.Fatal("unauthorized update reached source")
	}
}

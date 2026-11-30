// fnos-update-proxy keeps the fnOS update path independent of the upstream binary.
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"vocat/internal/store"
	"vocat/internal/update"
)

const repository = "pyxwzs/VoCat"

type gateway struct {
	check            func(context.Context, string) (update.CheckResult, error)
	apply            func(context.Context) (update.CheckResult, error)
	restart          func() error
	backend          *url.URL
	proxy            *httputil.ReverseProxy
	client           *http.Client
	target, database string
	mu               sync.Mutex
}

func reply(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}
func fail(w http.ResponseWriter, status int, message string) {
	reply(w, status, map[string]any{"error": "fnos_update_error", "message": message})
}

// Credentials only go to the loopback backend, never to the mirror.
func (g *gateway) backendJSON(r *http.Request, path string, out any) error {
	endpoint := *g.backend
	endpoint.Path = path
	req, err := http.NewRequestWithContext(r.Context(), "GET", endpoint.String(), nil)
	if err != nil {
		return err
	}
	req.Host = r.Host
	req.Header.Set("Cookie", r.Header.Get("Cookie"))
	resp, err := g.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("backend authentication failed (%d)", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

func (g *gateway) authorize(r *http.Request, mutation bool) error {
	// Deliberately require a browser session: API tokens may be read-only.
	if r.Header.Get("Authorization") != "" {
		return fmt.Errorf("use an administrator browser session")
	}
	var session struct {
		Data struct {
			Authenticated bool   `json:"authenticated"`
			CSRF          string `json:"csrf_token"`
		} `json:"data"`
	}
	if err := g.backendJSON(r, "/api/auth/session", &session); err != nil {
		return err
	}
	if !session.Data.Authenticated {
		return fmt.Errorf("administrator login required")
	}
	if mutation {
		token := r.Header.Get("X-CSRF-Token")
		if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(session.Data.CSRF)) != 1 {
			return fmt.Errorf("invalid CSRF token")
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || !strings.EqualFold(u.Host, r.Host) {
				return fmt.Errorf("cross-origin update rejected")
			}
		}
	}
	return nil
}
func (g *gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimRight(r.URL.Path, "/")
	if strings.HasPrefix(path, "/api/") {
		path = "/api/" + strings.Trim(strings.TrimPrefix(path, "/api/"), "/")
	}
	check, apply := path == "/api/system/update/check", path == "/api/system/update/apply"
	if !check && !apply {
		g.proxy.ServeHTTP(w, r)
		return
	}
	method := "GET"
	if apply {
		method = "POST"
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		fail(w, 405, "method not allowed")
		return
	}
	if err := g.authorize(r, apply); err != nil {
		fail(w, 403, err.Error())
		return
	}
	if !g.mu.TryLock() {
		fail(w, 409, "another update is in progress")
		return
	}
	defer g.mu.Unlock()
	var info struct {
		Data struct {
			Version string `json:"version"`
		} `json:"data"`
	}
	if err := g.backendJSON(r, "/api/system/info", &info); err != nil {
		fail(w, 502, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	ctx, err := update.WithMirror(ctx, r.Header.Get(update.MirrorHeader))
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	result, err := g.check(ctx, info.Data.Version)
	if err != nil {
		fail(w, 502, err.Error())
		return
	}
	if check {
		reply(w, 200, map[string]any{"data": map[string]any{"available": result.Available, "current_version": info.Data.Version, "version": result.Latest, "message": result.ReleaseNotes, "repository": repository, "is_docker": false}})
		return
	}
	if !result.Available {
		reply(w, 200, map[string]any{"data": map[string]any{"applied": false, "version": result.Latest, "message": "The installed version is already current."}})
		return
	}
	// Force only bypasses the helper's compiled version. The running backend's
	// version was checked above; hash and executable validation remain mandatory.
	result, err = g.apply(ctx)
	if err != nil {
		fail(w, 502, err.Error())
		return
	}
	db, err := store.Open(ctx, g.database)
	if err == nil {
		err = db.DeleteAllSessions(ctx)
		_ = db.Close()
	}
	if err != nil {
		fail(w, 500, "binary installed but session revocation failed; restart manually: "+err.Error())
		return
	}
	reply(w, 200, map[string]any{"data": map[string]any{"applied": true, "version": result.Latest, "reauthentication_required": true, "message": "Update verified and installed; sign in again after restart."}})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go func() {
		time.Sleep(time.Second)
		if g.restart == nil {
			return
		}
		if err := g.restart(); err != nil {
			log.Printf("restart: %v", err)
		}
	}()
}
func main() {
	// This process survives replacement of the official VoCat binary.
	os.Unsetenv("GITHUB_TOKEN")
	backend, _ := url.Parse("http://127.0.0.1:17575")
	g := &gateway{backend: backend, proxy: httputil.NewSingleHostReverseProxy(backend), client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, target: os.Getenv("VOCAT_FPK_BINARY"), database: os.Getenv("VOCAT_DATABASE_PATH")}
	if g.target == "" || g.database == "" {
		log.Fatal("VOCAT_FPK_BINARY and VOCAT_DATABASE_PATH are required")
	}
	g.check = func(ctx context.Context, current string) (update.CheckResult, error) {
		return update.CheckLatest(ctx, repository, "", current)
	}
	g.apply = func(ctx context.Context) (update.CheckResult, error) {
		return update.ApplyLatest(ctx, slog.Default(), update.Options{Repo: repository, Target: g.target, Force: true}, false)
	}
	g.restart = func() error { return update.RestartService(slog.Default()) }
	server := &http.Server{Addr: "0.0.0.0:7575", Handler: g, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 90 * time.Second}
	log.Fatal(server.ListenAndServe())
}

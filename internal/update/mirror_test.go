package update

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestUpdateMirror(t *testing.T) {
	for _, tc := range []struct {
		name, mirror, raw, token, want string
		bad                            bool
	}{
		{"api", "https://gh-proxy.org/", "https://api.github.com/repos/a/b/releases/latest", "", "https://gh-proxy.org/https://api.github.com/repos/a/b/releases/latest", false},
		{"asset", "https://gh-proxy.org", "https://github.com/a/b/releases/download/v1/SHA256SUMS", "", "https://gh-proxy.org/https://github.com/a/b/releases/download/v1/SHA256SUMS", false},
		{"disabled", "", "https://github.com/a/b", "", "https://github.com/a/b", false},
		{"token", "https://gh-proxy.org", "https://github.com/a/b", "secret", "https://github.com/a/b", false},
		{"other host", "https://gh-proxy.org", "https://example.com/file", "", "https://example.com/file", false},
		{"http mirror", "http://mirror.example", "https://github.com/a/b", "", "", true},
		{"credentials", "https://user:pass@mirror.example", "https://github.com/a/b", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("VOCAT_UPDATE_MIRROR", tc.mirror)
			got, err := updateURL(context.Background(), tc.raw, tc.token)
			if (err != nil) != tc.bad || got != tc.want {
				t.Fatalf("got %q, %v; want %q, bad=%v", got, err, tc.want, tc.bad)
			}
		})
	}
}

func TestDirectMirrorOverridesEnvironment(t *testing.T) {
	t.Setenv("VOCAT_UPDATE_MIRROR", "https://unused.example")
	ctx, err := WithMirror(context.Background(), "direct")
	if err != nil {
		t.Fatal(err)
	}
	const original = "https://api.github.com/repos/a/b/releases/latest"
	if got, err := updateURL(ctx, original, ""); err != nil || got != original {
		t.Fatalf("updateURL = %q, %v; want %s", got, err, original)
	}
}

type mirrorTransport func(*http.Request) (*http.Response, error)

func (f mirrorTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEveryUpdateRequestUsesMirror(t *testing.T) {
	t.Setenv("VOCAT_UPDATE_MIRROR", "https://unused.example")
	ctx, err := WithMirror(context.Background(), "https://gh-proxy.org")
	if err != nil {
		t.Fatal(err)
	}
	old := githubHTTPClient
	t.Cleanup(func() { githubHTTPClient = old })
	var visited []string
	githubHTTPClient = &http.Client{Transport: mirrorTransport(func(r *http.Request) (*http.Response, error) {
		visited = append(visited, r.URL.String())
		if r.URL.Host != "gh-proxy.org" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Fatalf("unexpected mirror request: %s", r.URL)
		}
		body := "file"
		if strings.Contains(r.URL.Path, "releases/latest") {
			body = `{"tag_name":"v0.3.36","assets":[{"name":"vocat-linux-arm64","browser_download_url":"https://github.com/a/b/releases/download/v0.3.36/vocat-linux-arm64"},{"name":"SHA256SUMS","browser_download_url":"https://github.com/a/b/releases/download/v0.3.36/SHA256SUMS"}]}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	release, err := LatestRelease(ctx, "a/b", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, asset := range release.Assets {
		if err := downloadAsset(ctx, asset.BrowserDownloadURL, "", io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if len(visited) != 3 {
		t.Fatal(visited)
	}
	for _, raw := range visited {
		if !strings.HasPrefix(raw, "https://gh-proxy.org/https://") {
			t.Fatal(raw)
		}
	}
}

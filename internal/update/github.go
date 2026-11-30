package update

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Release mirrors the subset of the GitHub releases API response that the
// self-updater consumes.
type Release struct {
	TagName string  `json:"tag_name"`
	Name    string  `json:"name"`
	Body    string  `json:"body"`
	Assets  []Asset `json:"assets"`
}

// Asset is a single downloadable artifact attached to a release.
type Asset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

// CheckResult describes a trusted release check without downloading assets.
type CheckResult struct {
	Available    bool
	Applied      bool
	Current      string
	Latest       string
	ReleaseNotes string
	Release      *Release
}

const (
	githubAPI         = "https://api.github.com"
	DefaultRepository = "pyxwzs/VoCat"
)

// MirrorHeader carries an administrator's mirror choice for one update request.
const MirrorHeader = "X-VoCat-Update-Mirror"

type mirrorContextKey struct{}

// WithMirror overrides the server default for the lifetime of an update request.
func WithMirror(ctx context.Context, prefix string) (context.Context, error) {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return ctx, nil
	}
	if _, err := mirrorPrefix(prefix); err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, mirrorContextKey{}, prefix), nil
}

func mirrorPrefix(prefix string) (string, error) {
	prefix = strings.TrimRight(strings.TrimSpace(prefix), "/")
	if prefix == "" || prefix == "direct" {
		return "", nil
	}
	mirror, err := url.Parse(prefix)
	if err != nil || mirror.Scheme != "https" || mirror.Hostname() == "" || mirror.User != nil || mirror.ForceQuery || mirror.RawQuery != "" || strings.Contains(prefix, "#") {
		return "", fmt.Errorf("update: mirror must be an HTTPS base URL without credentials, query, or fragment")
	}
	return prefix, nil
}

// Mirror only public GitHub requests to keep private repository tokens on GitHub.
func updateURL(ctx context.Context, raw, token string) (string, error) {
	if token != "" {
		return raw, nil
	}
	value, overridden := ctx.Value(mirrorContextKey{}).(string)
	if !overridden {
		value = os.Getenv("VOCAT_UPDATE_MIRROR")
	}
	prefix, err := mirrorPrefix(value)
	if err != nil {
		return "", err
	}
	if prefix == "" {
		return raw, nil
	}
	target, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if target.Scheme != "https" || (target.Host != "github.com" && target.Host != "api.github.com") {
		return raw, nil
	}
	return prefix + "/" + raw, nil
}

var githubHTTPClient = &http.Client{
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		ExpectContinueTimeout: time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	},
}

// LatestRelease fetches the newest published release for repo (form
// "owner/name"). A non-empty token is sent as a Bearer header, which is
// required for private repositories and lifts the unauthenticated rate limit.
func LatestRelease(ctx context.Context, repo, token string) (*Release, error) {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return nil, fmt.Errorf("update: repository not configured (set --repo or VOCAT_REPO)")
	}
	if strings.Count(repo, "/") != 1 {
		return nil, fmt.Errorf("update: invalid repository %q (expected owner/name)", repo)
	}

	requestURL, err := updateURL(ctx, githubAPI+"/repos/"+repo+"/releases/latest", token)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := githubHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("update: fetch latest release: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden {
		// The releases API returns 403 (not 404) when rate-limited.
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("update: GitHub API rejected the request (likely rate-limited): %s", strings.TrimSpace(string(body)))
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("update: no published release found for %s", repo)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("update: GitHub API returned %s", resp.Status)
	}

	var release Release
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return nil, fmt.Errorf("update: decode release JSON: %w", err)
	}
	return &release, nil
}

// CheckLatest fetches the newest release and performs a semantic version
// comparison so development builds are never offered an older release.
func CheckLatest(ctx context.Context, repo, token, current string) (CheckResult, error) {
	release, err := LatestRelease(ctx, repo, token)
	if err != nil {
		return CheckResult{}, err
	}
	latest := strings.TrimPrefix(strings.TrimSpace(release.TagName), "v")
	available, err := IsNewerVersion(current, latest)
	if err != nil {
		return CheckResult{}, fmt.Errorf("update: compare release versions: %w", err)
	}
	return CheckResult{
		Available:    available,
		Current:      current,
		Latest:       latest,
		ReleaseNotes: strings.TrimSpace(release.Body),
		Release:      release,
	}, nil
}

// downloadAsset streams a release asset into dst, honoring the request context.
// The token is applied for consistency with the API call (GitHub release assets
// redirect to a pre-signed S3 URL; the token is dropped on redirect, which is
// the expected public-CDN flow).
func downloadAsset(ctx context.Context, url, token string, dst io.Writer) error {
	requestURL, err := updateURL(ctx, url, token)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/octet-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := githubHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("update: download asset: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("update: asset download returned %s", resp.Status)
	}
	if _, err := io.Copy(dst, resp.Body); err != nil {
		return fmt.Errorf("update: read asset body: %w", err)
	}
	return nil
}

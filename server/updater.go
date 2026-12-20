package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultRepoSlug  = "Egor09390/gh-mcp-android"
	defaultModuleDir = "/data/adb/modules/gh-mcp"
	ksuAssetName     = "gh-mcp-ksu-arm64.zip"
	ghWebHost        = "https://github.com"
	ghAPIHost        = "https://api.github.com"
)

type releaseInfo struct {
	TagName  string
	AssetURL string
	HTMLURL  string
}

type updateCheckResult struct {
	Current   string `json:"current"`
	Latest    string `json:"latest"`
	HasUpdate bool   `json:"has_update"`
	AssetURL  string `json:"asset_url,omitempty"`
	Release   string `json:"release_url,omitempty"`
	Error     string `json:"error,omitempty"`
}

func repoSlug() string {
	repo := strings.TrimSpace(os.Getenv("GH_MCP_REPO"))
	if repo == "" {
		return defaultRepoSlug
	}
	return repo
}

// fetchLatestRelease resolves the latest tag via the web release redirect,
// avoiding anonymous REST API IP rate limits (HTTP 403) on shared VPN exits.
func fetchLatestRelease(ctx context.Context) (*releaseInfo, error) {
	repo := repoSlug()
	latestURL := ghWebHost + "/" + repo + "/releases/latest"

	client := &http.Client{
		Timeout: 25 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodHead, latestURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "gh-mcp-ksu/"+appVersion)

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()

	if resp.StatusCode == http.StatusMethodNotAllowed {
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, latestURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "gh-mcp-ksu/"+appVersion)
		resp, err = client.Do(req)
		if err != nil {
			return nil, err
		}
		_ = resp.Body.Close()
	}

	loc := resp.Header.Get("Location")
	if loc != "" {
		const marker = "/releases/tag/"
		if idx := strings.Index(loc, marker); idx != -1 {
			tag := strings.TrimSpace(loc[idx+len(marker):])
			if q := strings.IndexAny(tag, "?#"); q != -1 {
				tag = tag[:q]
			}
			tag = strings.Trim(tag, "/")
			if tag != "" {
				return &releaseInfo{
					TagName:  tag,
					AssetURL: fmt.Sprintf("%s/%s/releases/download/%s/%s", ghWebHost, repo, tag, ksuAssetName),
					HTMLURL:  fmt.Sprintf("%s/%s/releases/tag/%s", ghWebHost, repo, tag),
				}, nil
			}
		}
	}

	return fetchLatestReleaseAPI(ctx, repo)
}

func fetchLatestReleaseAPI(ctx context.Context, repo string) (*releaseInfo, error) {
	url := fmt.Sprintf("%s/repos/%s/releases/latest", ghAPIHost, repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "gh-mcp-ksu/"+appVersion)
	if tok := strings.TrimSpace(os.Getenv("GH_TOKEN")); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("github api %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var raw struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}
	rel := &releaseInfo{TagName: raw.TagName, HTMLURL: raw.HTMLURL}
	for _, a := range raw.Assets {
		if a.Name == ksuAssetName {
			rel.AssetURL = a.BrowserDownloadURL
			break
		}
	}
	return rel, nil
}

func runCheckUpdate() int {
	log.SetOutput(io.Discard)
	setupAndroidNetworkEnv()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	res := updateCheckResult{Current: appVersion}
	rel, err := fetchLatestRelease(ctx)
	if err != nil {
		res.Error = err.Error()
		_ = json.NewEncoder(os.Stdout).Encode(res)
		return 1
	}
	res.Latest = rel.TagName
	res.Release = rel.HTMLURL
	res.AssetURL = rel.AssetURL
	res.HasUpdate = rel.AssetURL != "" && rel.TagName != "" && rel.TagName != appVersion
	_ = json.NewEncoder(os.Stdout).Encode(res)
	return 0
}

func runSelfUpdate() int {
	log.SetOutput(io.Discard)
	setupAndroidNetworkEnv()
	modDir := strings.TrimSpace(os.Getenv("MODDIR"))
	if modDir == "" {
		modDir = defaultModuleDir
	}
	dataDir := strings.TrimSpace(os.Getenv("DATA_DIR"))
	if dataDir == "" {
		dataDir = "/data/adb/gh-mcp"
	}
	_ = os.MkdirAll(dataDir, 0700)

	fail := func(err error) int {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	rel, err := fetchLatestRelease(ctx)
	if err != nil {
		return fail(fmt.Errorf("fetch release: %w", err))
	}
	if rel.AssetURL == "" {
		return fail(fmt.Errorf("asset %s not found in release %s", ksuAssetName, rel.TagName))
	}

	tmpZip := filepath.Join(dataDir, ".update.zip")
	defer os.Remove(tmpZip)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rel.AssetURL, nil)
	if err != nil {
		return fail(err)
	}
	req.Header.Set("User-Agent", "gh-mcp-ksu/"+appVersion)
	client := &http.Client{Timeout: 3 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return fail(fmt.Errorf("download: %w", err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fail(fmt.Errorf("download http %d", resp.StatusCode))
	}
	zf, err := os.OpenFile(tmpZip, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return fail(err)
	}
	if _, err := io.Copy(zf, resp.Body); err != nil {
		_ = zf.Close()
		return fail(fmt.Errorf("save zip: %w", err))
	}
	if err := zf.Close(); err != nil {
		return fail(err)
	}

	if err := hotExtractZip(tmpZip, modDir); err != nil {
		return fail(fmt.Errorf("extract: %w", err))
	}

	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
		"ok":         true,
		"previous":   appVersion,
		"updated_to": rel.TagName,
	})
	return 0
}

func hotExtractZip(zipPath, modDir string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()

	cleanMod := filepath.Clean(modDir)
	hasBin := false
	hasWeb := false
	for _, f := range zr.File {
		name := filepath.ToSlash(filepath.Clean(f.Name))
		if name == "bin/ghmcp" {
			hasBin = true
		}
		if name == "webroot/index.html" {
			hasWeb = true
		}
	}
	if !hasBin || !hasWeb {
		return errors.New("invalid module archive: missing bin/ghmcp or webroot/index.html")
	}

	for _, f := range zr.File {
		relPath := filepath.Clean(f.Name)
		if relPath == "." || strings.HasPrefix(relPath, "..") || strings.HasPrefix(filepath.ToSlash(relPath), "META-INF/") {
			continue
		}
		dest := filepath.Join(cleanMod, relPath)
		if !strings.HasPrefix(dest, cleanMod+string(os.PathSeparator)) {
			continue
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(dest, 0755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}

		mode := os.FileMode(0644)
		slash := filepath.ToSlash(relPath)
		if strings.HasPrefix(slash, "bin/") || strings.HasSuffix(slash, ".sh") {
			mode = 0755
		}

		rc, err := f.Open()
		if err != nil {
			return err
		}
		tmpDest := dest + ".new"
		out, err := os.OpenFile(tmpDest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			_ = rc.Close()
			return err
		}
		_, copyErr := io.Copy(out, rc)
		closeErr := out.Close()
		_ = rc.Close()
		if copyErr != nil {
			_ = os.Remove(tmpDest)
			return copyErr
		}
		if closeErr != nil {
			_ = os.Remove(tmpDest)
			return closeErr
		}
		if err := os.Chmod(tmpDest, mode); err != nil {
			_ = os.Remove(tmpDest)
			return err
		}
		if err := os.Rename(tmpDest, dest); err != nil {
			_ = os.Remove(tmpDest)
			return err
		}
	}
	return nil
}

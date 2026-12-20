package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
)

type releaseInfo struct {
	TagName string `json:"tag_name"`
	Name    string `json:"name"`
	Body    string `json:"body"`
	HTMLURL string `json:"html_url"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
		Size               int64  `json:"size"`
	} `json:"assets"`
}

type updateCheckResult struct {
	Current   string `json:"current"`
	Latest    string `json:"latest"`
	HasUpdate bool   `json:"has_update"`
	AssetURL  string `json:"asset_url,omitempty"`
	AssetSize int64  `json:"asset_size,omitempty"`
	Release   string `json:"release_url,omitempty"`
	Notes     string `json:"notes,omitempty"`
	Error     string `json:"error,omitempty"`
}

func fetchLatestRelease(ctx context.Context) (*releaseInfo, error) {
	repo := strings.TrimSpace(os.Getenv("GH_MCP_REPO"))
	if repo == "" {
		repo = defaultRepoSlug
	}
	url := fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", repo)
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
	var rel releaseInfo
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, err
	}
	return &rel, nil
}

func runCheckUpdate() int {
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
	res.Notes = rel.Body
	for _, a := range rel.Assets {
		if a.Name == ksuAssetName {
			res.AssetURL = a.BrowserDownloadURL
			res.AssetSize = a.Size
			break
		}
	}
	res.HasUpdate = res.AssetURL != "" && rel.TagName != "" && rel.TagName != appVersion
	_ = json.NewEncoder(os.Stdout).Encode(res)
	return 0
}

func runSelfUpdate() int {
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
	var dlURL string
	for _, a := range rel.Assets {
		if a.Name == ksuAssetName {
			dlURL = a.BrowserDownloadURL
			break
		}
	}
	if dlURL == "" {
		return fail(fmt.Errorf("asset %s not found in release %s", ksuAssetName, rel.TagName))
	}

	tmpZip := filepath.Join(dataDir, ".update.zip")
	defer os.Remove(tmpZip)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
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

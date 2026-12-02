package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type ReleaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

type GitHubRelease struct {
	TagName     string         `json:"tag_name"`
	Name        string         `json:"name"`
	Prerelease  bool           `json:"prerelease"`
	Draft       bool           `json:"draft"`
	HTMLURL     string         `json:"html_url"`
	PublishedAt string         `json:"published_at"`
	Assets      []ReleaseAsset `json:"assets"`
}

type CheckResult struct {
	Repo           string `json:"repo"`
	CurrentVersion string `json:"current_version"`
	LatestVersion  string `json:"latest_version"`
	UpdateNeeded   bool   `json:"update_needed"`
	AssetName      string `json:"asset_name,omitempty"`
	AssetURL       string `json:"asset_url,omitempty"`
	ChecksumsURL   string `json:"checksums_url,omitempty"`
	ReleaseURL     string `json:"release_url,omitempty"`
	UpdatedBinary  string `json:"updated_binary,omitempty"`
}

func ExpectedAssetName(goos, goarch string) string {
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return fmt.Sprintf("tokgon_%s_%s%s", goos, goarch, ext)
}

func CheckLatest(ctx context.Context, repo, currentVer string, includeRC bool) (CheckResult, error) {
	res := CheckResult{
		Repo:           repo,
		CurrentVersion: strings.TrimPrefix(currentVer, "v"),
	}
	if repo == "" || !strings.Contains(repo, "/") {
		return res, errors.New("invalid github repo (expected owner/repo)")
	}

	client := &http.Client{Timeout: 15 * time.Second}
	var rel GitHubRelease

	if !includeRC {
		url := fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", repo)
		if err := fetchGitHubJSON(ctx, client, url, &rel); err != nil {
			return res, err
		}
	} else {
		url := fmt.Sprintf("https://api.github.com/repos/%s/releases?per_page=10", repo)
		var list []GitHubRelease
		if err := fetchGitHubJSON(ctx, client, url, &list); err != nil {
			return res, err
		}
		found := false
		for _, item := range list {
			if !item.Draft {
				rel = item
				found = true
				break
			}
		}
		if !found {
			return res, errors.New("no published releases found on GitHub")
		}
	}

	latest := strings.TrimPrefix(rel.TagName, "v")
	res.LatestVersion = latest
	res.ReleaseURL = rel.HTMLURL
	res.UpdateNeeded = CompareSemVer(latest, res.CurrentVersion) > 0

	expected := ExpectedAssetName(runtime.GOOS, runtime.GOARCH)
	for _, a := range rel.Assets {
		if a.Name == expected {
			res.AssetName = a.Name
			res.AssetURL = a.BrowserDownloadURL
		} else if a.Name == "checksums.txt" {
			res.ChecksumsURL = a.BrowserDownloadURL
		}
	}
	return res, nil
}

// SelfUpdate downloads the release archive + checksums.txt from GitHub Releases, verifies SHA-256, and performs an atomic binary swap.
func SelfUpdate(ctx context.Context, repo, currentVer string, includeRC bool, targetExe string) (CheckResult, error) {
	chk, err := CheckLatest(ctx, repo, currentVer, includeRC)
	if err != nil {
		return chk, err
	}
	if !chk.UpdateNeeded {
		return chk, nil
	}
	if chk.AssetURL == "" {
		return chk, fmt.Errorf("release v%s has no binary asset for %s/%s (%s)", chk.LatestVersion, runtime.GOOS, runtime.GOARCH, ExpectedAssetName(runtime.GOOS, runtime.GOARCH))
	}
	if chk.ChecksumsURL == "" {
		return chk, errors.New("release is missing checksums.txt — refusing unverified update")
	}

	client := &http.Client{Timeout: 120 * time.Second}

	// 1. Download checksums.txt and locate expected SHA-256
	csRaw, err := downloadBytes(ctx, client, chk.ChecksumsURL, 1024*1024)
	if err != nil {
		return chk, fmt.Errorf("failed downloading checksums.txt: %w", err)
	}
	expectedHash := FindChecksum(string(csRaw), chk.AssetName)
	if expectedHash == "" {
		return chk, fmt.Errorf("asset %s not listed in checksums.txt", chk.AssetName)
	}

	// 2. Download archive and verify SHA-256 in memory before touching disk!
	archBytes, err := downloadBytes(ctx, client, chk.AssetURL, 80*1024*1024)
	if err != nil {
		return chk, fmt.Errorf("failed downloading %s: %w", chk.AssetName, err)
	}
	sum := sha256.Sum256(archBytes)
	actualHash := hex.EncodeToString(sum[:])
	if !strings.EqualFold(actualHash, expectedHash) {
		return chk, fmt.Errorf("SHA-256 mismatch for %s: expected %s, got %s", chk.AssetName, expectedHash, actualHash)
	}

	// 3. Extract binary bytes in pure Go (no external tar/unzip dependency on minimal CentOS!)
	binBytes, err := ExtractBinaryFromArchive(chk.AssetName, archBytes)
	if err != nil {
		return chk, err
	}

	// 4. Atomic live replacement
	if err := AtomicReplaceBinary(targetExe, binBytes); err != nil {
		return chk, err
	}
	chk.UpdatedBinary = targetExe
	return chk, nil
}

func FindChecksum(checksumsTxt, assetName string) string {
	for _, ln := range strings.Split(checksumsTxt, "\n") {
		fields := strings.Fields(strings.TrimSpace(ln))
		if len(fields) >= 2 {
			fname := strings.TrimPrefix(fields[1], "*")
			if fname == assetName {
				return strings.ToLower(fields[0])
			}
		}
	}
	return ""
}

func ExtractBinaryFromArchive(assetName string, archiveBytes []byte) ([]byte, error) {
	wantName := "tokgon"
	if strings.HasSuffix(strings.ToLower(assetName), ".zip") {
		if runtime.GOOS == "windows" {
			wantName = "tokgon.exe"
		}
		zr, err := zip.NewReader(bytes.NewReader(archiveBytes), int64(len(archiveBytes)))
		if err != nil {
			return nil, err
		}
		for _, f := range zr.File {
			if filepath.Base(f.Name) == wantName || filepath.Base(f.Name) == "tokgon.exe" {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				return io.ReadAll(io.LimitReader(rc, 100*1024*1024))
			}
		}
		return nil, fmt.Errorf("binary %s not found inside zip", wantName)
	}

	gzr, err := gzip.NewReader(bytes.NewReader(archiveBytes))
	if err != nil {
		return nil, err
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag == tar.TypeReg && filepath.Base(hdr.Name) == wantName {
			return io.ReadAll(io.LimitReader(tr, 100*1024*1024))
		}
	}
	return nil, fmt.Errorf("binary %s not found inside tar.gz", wantName)
}

func AtomicReplaceBinary(targetExe string, binBytes []byte) error {
	if err := os.MkdirAll(filepath.Dir(targetExe), 0o755); err != nil {
		return err
	}
	newPath := targetExe + ".new"
	if err := os.WriteFile(newPath, binBytes, 0o755); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		if matches, err := filepath.Glob(targetExe + ".old*"); err == nil {
			for _, m := range matches {
				_ = os.Remove(m)
			}
		}
		oldPath := targetExe + ".old"
		if _, err := os.Stat(oldPath); err == nil {
			oldPath = fmt.Sprintf("%s.old.%d", targetExe, time.Now().UnixNano())
		}
		if _, err := os.Stat(targetExe); err == nil {
			if err := os.Rename(targetExe, oldPath); err != nil {
				_ = os.Remove(newPath)
				return err
			}
		}
	}
	if err := os.Rename(newPath, targetExe); err != nil {
		return err
	}
	return nil
}

// CompareSemVer returns 1 if a > b, -1 if a < b, 0 if equal (handles X.Y.Z and -rc.N prerelease tags).
func CompareSemVer(a, b string) int {
	aBase, aPre := splitPre(strings.TrimPrefix(strings.TrimSpace(a), "v"))
	bBase, bPre := splitPre(strings.TrimPrefix(strings.TrimSpace(b), "v"))

	ap := parseVerNums(aBase)
	bp := parseVerNums(bBase)
	for i := 0; i < 3; i++ {
		if ap[i] > bp[i] {
			return 1
		}
		if ap[i] < bp[i] {
			return -1
		}
	}
	// Stable > prerelease for same X.Y.Z!
	if aPre == "" && bPre != "" {
		return 1
	}
	if aPre != "" && bPre == "" {
		return -1
	}
	return strings.Compare(aPre, bPre)
}

func splitPre(v string) (string, string) {
	if idx := strings.IndexByte(v, '-'); idx >= 0 {
		return v[:idx], v[idx+1:]
	}
	return v, ""
}

func parseVerNums(s string) [3]int {
	var out [3]int
	parts := strings.Split(s, ".")
	for i := 0; i < len(parts) && i < 3; i++ {
		out[i], _ = strconv.Atoi(parts[i])
	}
	return out
}

func fetchGitHubJSON(ctx context.Context, client *http.Client, url string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "tokgon-updater")
	if tok := os.Getenv("GITHUB_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("no release published yet at %s (HTTP 404)", url)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("github API HTTP %d", resp.StatusCode)
	}
	return json.Unmarshal(body, dst)
}

func downloadBytes(ctx context.Context, client *http.Client, url string, maxB int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "tokgon-updater")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("download HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxB))
}

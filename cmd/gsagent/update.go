package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const defaultUpdateRepo = "chezokid44/game-server-system"

type ghRelease struct {
	TagName string    `json:"tag_name"`
	HTMLURL string    `json:"html_url"`
	Assets  []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name string `json:"name"`
	URL  string `json:"url"` // API URL; with Accept: application/octet-stream it serves the file
}

func cmdUpdate(args []string) error {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	check := fs.Bool("check", false, "only check whether a newer release exists")
	to := fs.String("to", "", "install this release (e.g. v1.0.0) instead of the latest, also to go back")
	repo := fs.String("repo", envOr("GSAGENT_UPDATE_REPO", defaultUpdateRepo), "GitHub repository to download releases from")
	token := fs.String("token", envOr("GSAGENT_GITHUB_TOKEN", os.Getenv("GITHUB_TOKEN")), "GitHub token, needed while the repository is private (or set GSAGENT_GITHUB_TOKEN)")
	noRestart := fs.Bool("no-restart", false, "don't restart the installed services afterwards")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	u := &updater{repo: *repo, token: *token, client: &http.Client{Timeout: 5 * time.Minute}}
	rel, err := u.release(*to)
	if err != nil {
		return err
	}
	cmp := compareVersions(rel.TagName, version)
	fmt.Printf("Installed: %s\nAvailable: %s\n", version, rel.TagName)
	if *to == "" && cmp <= 0 {
		fmt.Println("You have the latest version.")
		return nil
	}
	if *check {
		fmt.Printf("A newer version is available: %s\nInstall it with: gsagent update\n", rel.HTMLURL)
		return nil
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return errors.New("inside Docker, update by pulling the new image and recreating the container")
	}
	ext := "tar.gz"
	if runtime.GOOS == "windows" {
		ext = "zip"
	}
	name := fmt.Sprintf("gsagent-%s-%s-%s.%s", rel.TagName, runtime.GOOS, runtime.GOARCH, ext)
	archive, err := u.asset(rel, name)
	if err != nil {
		return err
	}
	sums, err := u.asset(rel, "SHA256SUMS")
	if err != nil {
		return err
	}
	if err := verifyChecksum(sums, name, archive); err != nil {
		return err
	}
	bin, err := extractBinary(archive, ext)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	if err := replaceExecutable(exe, bin); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("can't replace %s: run the update as administrator/root (sudo gsagent update)", exe)
		}
		return err
	}
	fmt.Printf("Updated %s to %s.\n", exe, rel.TagName)
	if !*noRestart {
		restartRunningServices()
	}
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

type updater struct {
	repo, token string
	client      *http.Client
	apiBase     string // for tests
}

func (u *updater) get(url, accept string) ([]byte, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "gsagent-updater")
	if u.token != "" {
		req.Header.Set("Authorization", "Bearer "+u.token)
	}
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound && u.token == "" {
		return nil, fmt.Errorf("%s: not found. If the repository is private, pass --token or set GSAGENT_GITHUB_TOKEN to a GitHub token that can read it", url)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 500<<20))
}

func (u *updater) release(tag string) (*ghRelease, error) {
	base := u.apiBase
	if base == "" {
		base = "https://api.github.com"
	}
	url := fmt.Sprintf("%s/repos/%s/releases/latest", base, u.repo)
	if tag != "" {
		if !strings.HasPrefix(tag, "v") {
			tag = "v" + tag
		}
		url = fmt.Sprintf("%s/repos/%s/releases/tags/%s", base, u.repo, tag)
	}
	data, err := u.get(url, "application/vnd.github+json")
	if err != nil {
		return nil, err
	}
	var rel ghRelease
	if err := json.Unmarshal(data, &rel); err != nil {
		return nil, err
	}
	if rel.TagName == "" {
		return nil, errors.New("unexpected answer from GitHub")
	}
	return &rel, nil
}

func (u *updater) asset(rel *ghRelease, name string) ([]byte, error) {
	for _, a := range rel.Assets {
		if a.Name == name {
			return u.get(a.URL, "application/octet-stream")
		}
	}
	return nil, fmt.Errorf("release %s has no file %s", rel.TagName, name)
}

func verifyChecksum(sums []byte, name string, data []byte) error {
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			sum := sha256.Sum256(data)
			if hex.EncodeToString(sum[:]) != strings.ToLower(f[0]) {
				return fmt.Errorf("%s: checksum mismatch, download corrupted", name)
			}
			return nil
		}
	}
	return fmt.Errorf("SHA256SUMS has no entry for %s", name)
}

// extractBinary returns the gsagent program from a release archive.
func extractBinary(archive []byte, ext string) ([]byte, error) {
	want := "gsagent"
	if ext == "zip" {
		want = "gsagent.exe"
		zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return nil, err
		}
		for _, f := range zr.File {
			if path.Base(f.Name) == want && strings.Count(strings.Trim(f.Name, "/"), "/") <= 1 {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				return io.ReadAll(io.LimitReader(rc, 500<<20))
			}
		}
		return nil, fmt.Errorf("%s not found in the archive", want)
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg && path.Base(h.Name) == want && strings.Count(strings.Trim(h.Name, "/"), "/") <= 1 {
			return io.ReadAll(io.LimitReader(tr, 500<<20))
		}
	}
	return nil, fmt.Errorf("%s not found in the archive", want)
}

// replaceExecutable swaps the running program file for a new one. Windows
// can't overwrite a running program but can rename it, so the old file is
// moved to <exe>.old and removed on the next start.
func replaceExecutable(exe string, bin []byte) error {
	tmp := exe + ".new"
	if err := os.WriteFile(tmp, bin, 0o755); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		_ = os.Remove(exe + ".old")
		if err := os.Rename(exe, exe+".old"); err != nil {
			os.Remove(tmp)
			return err
		}
		if err := os.Rename(tmp, exe); err != nil {
			_ = os.Rename(exe+".old", exe)
			return err
		}
		return nil
	}
	if err := os.Rename(tmp, exe); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// compareVersions compares "v1.2.3" style versions. Anything that does not
// parse (such as "dev") counts as older than any release.
func compareVersions(a, b string) int {
	pa, okA := parseVersion(a)
	pb, okB := parseVersion(b)
	switch {
	case !okA && !okB:
		return 0
	case !okA:
		return -1
	case !okB:
		return 1
	}
	for i := range pa {
		if pa[i] != pb[i] {
			if pa[i] < pb[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

func parseVersion(v string) ([3]int, bool) {
	var out [3]int
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

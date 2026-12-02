package servers

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/chezokid44/game-server-system/internal/archive"
	"github.com/chezokid44/game-server-system/internal/templates"
)

const defaultMojangManifest = "https://piston-meta.mojang.com/mc/game/version_manifest_v2.json"

// installer runs a template's install steps for one server.
type installer struct {
	s      *Server
	m      *Manager
	ctx    context.Context
	logf   func(format string, args ...any)
	client *http.Client
}

func (in *installer) run(t *templates.Template) error {
	if err := os.MkdirAll(in.s.filesDir(), 0o755); err != nil {
		return err
	}
	for i, step := range t.Install {
		if err := in.ctx.Err(); err != nil {
			return err
		}
		if step.OS != "" && step.OS != runtime.GOOS {
			continue
		}
		rc := in.s.renderCtx()
		ok, err := renderWhen(step.When, rc)
		if err != nil {
			return fmt.Errorf("step %d: %w", i+1, err)
		}
		if !ok {
			continue
		}
		in.logf("install step %d/%d: %s", i+1, len(t.Install), step.Type)
		if err := in.runStep(step, rc); err != nil {
			return fmt.Errorf("step %d (%s): %w", i+1, step.Type, err)
		}
	}
	return nil
}

func (in *installer) path(rel string) (string, error) {
	return archive.SafeJoin(in.s.filesDir(), rel)
}

func (in *installer) runStep(step templates.Step, rc renderContext) error {
	switch step.Type {
	case "download":
		url, err := render(step.URL, rc)
		if err != nil {
			return err
		}
		destRel, err := render(step.Dest, rc)
		if err != nil {
			return err
		}
		dest, err := in.path(destRel)
		if err != nil {
			return err
		}
		file, err := in.download(url, step.SHA256, "")
		if err != nil {
			return err
		}
		if step.Extract {
			if step.Clean {
				if err := os.RemoveAll(dest); err != nil {
					return err
				}
			}
			in.logf("extracting into %s", destRel)
			return archive.Extract(file, dest, archive.Options{StripTopLevel: step.StripTopLevel})
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		return copyFile(file, dest)

	case "mojang-server":
		version, err := render(step.Version, rc)
		if err != nil {
			return err
		}
		destRel := step.Dest
		if destRel == "" {
			destRel = "server.jar"
		}
		dest, err := in.path(destRel)
		if err != nil {
			return err
		}
		manifest := step.ManifestURL
		if manifest == "" {
			manifest = defaultMojangManifest
		}
		return in.mojangServer(manifest, version, dest)

	case "steamcmd":
		return in.steamcmd(step, rc)

	case "run":
		cmdName, err := render(step.Command, rc)
		if err != nil {
			return err
		}
		var args []string
		for _, a := range step.Args {
			v, err := render(a, rc)
			if err != nil {
				return err
			}
			if v != "" {
				args = append(args, v)
			}
		}
		bin, err := resolveCommand(cmdName, in.s.filesDir())
		if err != nil {
			return err
		}
		return in.exec(bin, args, in.s.filesDir())

	case "write":
		p, err := render(step.Path, rc)
		if err != nil {
			return err
		}
		content, err := render(step.Content, rc)
		if err != nil {
			return err
		}
		target, err := in.path(p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, []byte(content), 0o644)

	case "mkdir":
		p, err := render(step.Path, rc)
		if err != nil {
			return err
		}
		target, err := in.path(p)
		if err != nil {
			return err
		}
		return os.MkdirAll(target, 0o755)
	}
	return fmt.Errorf("unknown step type %q", step.Type)
}

// download fetches url into the shared download cache and returns the cached
// path. Files with a known checksum are kept forever; others for a day.
func (in *installer) download(url, wantSHA256, wantSHA1 string) (string, error) {
	cacheDir := filepath.Join(in.m.dataDir, "cache", "downloads")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte(url))
	cached := filepath.Join(cacheDir, hex.EncodeToString(key[:16]))
	if st, err := os.Stat(cached); err == nil {
		fresh := time.Since(st.ModTime()) < 24*time.Hour
		if wantSHA256 != "" || wantSHA1 != "" {
			if verifyHash(cached, wantSHA256, wantSHA1) == nil {
				in.logf("using cached download of %s", url)
				return cached, nil
			}
		} else if fresh {
			in.logf("using cached download of %s", url)
			return cached, nil
		}
	}
	in.logf("downloading %s", url)
	req, err := http.NewRequestWithContext(in.ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "game-server-agent/"+Version)
	resp, err := in.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: HTTP %s", url, resp.Status)
	}
	tmp := cached + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	pr := &progressReader{r: resp.Body, total: resp.ContentLength, logf: in.logf, last: time.Now()}
	if _, err := io.Copy(f, pr); err != nil {
		f.Close()
		os.Remove(tmp)
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := verifyHash(tmp, wantSHA256, wantSHA1); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, cached); err != nil {
		return "", err
	}
	in.logf("downloaded %s", humanBytes(pr.n))
	return cached, nil
}

type progressReader struct {
	r     io.Reader
	n     int64
	total int64
	last  time.Time
	logf  func(string, ...any)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.n += int64(n)
	if time.Since(p.last) > 5*time.Second {
		p.last = time.Now()
		if p.total > 0 {
			p.logf("downloaded %s of %s", humanBytes(p.n), humanBytes(p.total))
		} else {
			p.logf("downloaded %s", humanBytes(p.n))
		}
	}
	return n, err
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func verifyHash(file, wantSHA256, wantSHA1 string) error {
	check := func(h hash.Hash, want string) error {
		if want == "" {
			return nil
		}
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := io.Copy(h, f); err != nil {
			return err
		}
		got := hex.EncodeToString(h.Sum(nil))
		if !strings.EqualFold(got, want) {
			return fmt.Errorf("checksum mismatch: got %s, want %s", got, want)
		}
		return nil
	}
	if err := check(sha256.New(), wantSHA256); err != nil {
		return err
	}
	return check(sha1.New(), wantSHA1)
}

func (in *installer) getJSON(url string, v any) error {
	req, err := http.NewRequestWithContext(in.ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "game-server-agent/"+Version)
	resp, err := in.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: HTTP %s", url, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(v)
}

// mojangServer resolves a Minecraft version through Mojang's version
// manifest, downloads the server jar and records the Java version it needs
// (exported as .Vars.mc_version and .Vars.java_major).
func (in *installer) mojangServer(manifestURL, version, dest string) error {
	var manifest struct {
		Latest struct {
			Release  string `json:"release"`
			Snapshot string `json:"snapshot"`
		} `json:"latest"`
		Versions []struct {
			ID  string `json:"id"`
			URL string `json:"url"`
		} `json:"versions"`
	}
	if err := in.getJSON(manifestURL, &manifest); err != nil {
		return err
	}
	switch version {
	case "", "latest":
		version = manifest.Latest.Release
	case "snapshot":
		version = manifest.Latest.Snapshot
	}
	var versionURL string
	for _, v := range manifest.Versions {
		if v.ID == version {
			versionURL = v.URL
			break
		}
	}
	if versionURL == "" {
		return fmt.Errorf("minecraft version %q not found", version)
	}
	var meta struct {
		Downloads struct {
			Server struct {
				SHA1 string `json:"sha1"`
				URL  string `json:"url"`
			} `json:"server"`
		} `json:"downloads"`
		JavaVersion struct {
			MajorVersion int `json:"majorVersion"`
		} `json:"javaVersion"`
	}
	if err := in.getJSON(versionURL, &meta); err != nil {
		return err
	}
	if meta.Downloads.Server.URL == "" {
		return fmt.Errorf("minecraft %s has no server download", version)
	}
	in.logf("minecraft version %s (needs Java %d)", version, meta.JavaVersion.MajorVersion)
	file, err := in.download(meta.Downloads.Server.URL, "", meta.Downloads.Server.SHA1)
	if err != nil {
		return err
	}
	if err := copyFile(file, dest); err != nil {
		return err
	}
	java := meta.JavaVersion.MajorVersion
	if java == 0 {
		java = 8
	}
	in.s.setVar("mc_version", version)
	in.s.setVar("java_major", fmt.Sprint(java))
	return nil
}

// steamcmd installs or updates a Steam dedicated server. SteamCMD itself is
// downloaded once into the agent's tools directory and shared by all servers.
func (in *installer) steamcmd(step templates.Step, rc renderContext) error {
	toolDir := filepath.Join(in.m.dataDir, "tools", "steamcmd")
	exe := filepath.Join(toolDir, "steamcmd.sh")
	url := "https://steamcdn-a.akamaihd.net/client/installer/steamcmd_linux.tar.gz"
	if runtime.GOOS == "windows" {
		exe = filepath.Join(toolDir, "steamcmd.exe")
		url = "https://steamcdn-a.akamaihd.net/client/installer/steamcmd.zip"
	}
	if _, err := os.Stat(exe); err != nil {
		file, err := in.download(url, "", "")
		if err != nil {
			return err
		}
		if err := archive.Extract(file, toolDir, archive.Options{}); err != nil {
			return err
		}
		// First run updates SteamCMD itself and commonly exits non-zero.
		in.logf("updating SteamCMD")
		_ = in.exec(exe, []string{"+quit"}, toolDir)
	}
	appID, err := render(step.AppID, rc)
	if err != nil {
		return err
	}
	destRel := step.Dest
	if destRel == "" {
		destRel = "."
	}
	destRel, err = render(destRel, rc)
	if err != nil {
		return err
	}
	dest, err := in.path(destRel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	args := []string{}
	if step.Platform != "" {
		p, err := render(step.Platform, rc)
		if err != nil {
			return err
		}
		if p != "" {
			args = append(args, "+@sSteamCmdForcePlatformType", p)
		}
	}
	args = append(args, "+force_install_dir", dest, "+login", "anonymous", "+app_update", appID)
	if step.Beta != "" {
		beta, err := render(step.Beta, rc)
		if err != nil {
			return err
		}
		if beta != "" {
			args = append(args, "-beta", beta)
		}
	}
	args = append(args, "validate", "+quit")
	return in.exec(exe, args, toolDir)
}

// exec runs a command during install, streaming its output to the server log.
func (in *installer) exec(bin string, args []string, dir string) error {
	cmd := exec.CommandContext(in.ctx, bin, args...)
	cmd.Dir = dir
	setProcAttrs(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return err
	}
	scanLines(stdout, func(line string) { in.s.logs.add("stdout", line) })
	if err := cmd.Wait(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return fmt.Errorf("%s exited with code %d", filepath.Base(bin), ee.ExitCode())
		}
		return err
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

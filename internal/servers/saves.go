package servers

import (
	"archive/zip"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/chezokid44/game-server-system/internal/archive"
	"github.com/chezokid44/game-server-system/internal/templates"
)

// SaveInfo describes one stored save.
type SaveInfo struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`   // upload, backup or auto (taken before a restore)
	Format    string    `json:"format"` // zip or file
	Filename  string    `json:"filename"`
	SizeBytes int64     `json:"size_bytes"`
	CreatedAt time.Time `json:"created_at"`
}

const keepAutoSaves = 5

func newSaveID() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

func (s *Server) saveDir(id string) (string, error) {
	if id == "" || strings.ContainsAny(id, `/\.`) {
		return "", ErrNotFound
	}
	return filepath.Join(s.savesDir(), id), nil
}

// ListSaves returns stored saves, newest first.
func (s *Server) ListSaves() ([]SaveInfo, error) {
	entries, err := os.ReadDir(s.savesDir())
	if os.IsNotExist(err) {
		return []SaveInfo{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []SaveInfo{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := s.GetSave(e.Name())
		if err == nil {
			out = append(out, info)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// GetSave returns one save's metadata.
func (s *Server) GetSave(id string) (SaveInfo, error) {
	dir, err := s.saveDir(id)
	if err != nil {
		return SaveInfo{}, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "save.json"))
	if err != nil {
		return SaveInfo{}, ErrNotFound
	}
	var info SaveInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return SaveInfo{}, err
	}
	return info, nil
}

// SaveFile returns the path of a save's payload for downloading.
func (s *Server) SaveFile(id string) (string, SaveInfo, error) {
	info, err := s.GetSave(id)
	if err != nil {
		return "", info, err
	}
	dir, _ := s.saveDir(id)
	return filepath.Join(dir, payloadName(info)), info, nil
}

func payloadName(info SaveInfo) string {
	if info.Format == "zip" {
		return "save.zip"
	}
	return "payload"
}

// DeleteSave removes a stored save.
func (s *Server) DeleteSave(id string) error {
	if _, err := s.GetSave(id); err != nil {
		return err
	}
	dir, _ := s.saveDir(id)
	return os.RemoveAll(dir)
}

func cleanFilename(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, `\`, "/"))
	name = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, name)
	if name == "." || name == ".." || name == "" {
		name = "save"
	}
	return name
}

// UploadSave stores an uploaded save. A zip archive is stored as a full save
// (restoring replaces the save folder). Other files are accepted when the
// template lists their extension (e.g. OpenTTD .sav files).
func (s *Server) UploadSave(name, filename string, r io.Reader) (SaveInfo, error) {
	t, err := s.template()
	if err != nil {
		return SaveInfo{}, err
	}
	filename = cleanFilename(filename)
	if name == "" {
		name = filename
	}
	id := newSaveID()
	dir := filepath.Join(s.savesDir(), id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return SaveInfo{}, err
	}
	tmp := filepath.Join(dir, "upload.tmp")
	f, err := os.Create(tmp)
	if err != nil {
		return SaveInfo{}, err
	}
	n, err := io.Copy(f, r)
	f.Close()
	if err != nil {
		os.RemoveAll(dir)
		return SaveInfo{}, err
	}
	format := ""
	if fmtDetected, _ := archive.Detect(tmp); fmtDetected == archive.FormatZip {
		zr, err := zip.OpenReader(tmp)
		if err != nil {
			os.RemoveAll(dir)
			return SaveInfo{}, fmt.Errorf("invalid zip file: %w", err)
		}
		zr.Close()
		format = "zip"
	} else {
		ext := strings.ToLower(filepath.Ext(filename))
		exts := s.saveExtensions(t)
		for _, allowed := range exts {
			if strings.ToLower(allowed) == ext {
				format = "file"
			}
		}
		if format == "" {
			os.RemoveAll(dir)
			allowed := append([]string{".zip"}, exts...)
			return SaveInfo{}, fmt.Errorf("unsupported save file for %s; upload one of: %s", t.Name, strings.Join(allowed, ", "))
		}
	}
	info := SaveInfo{ID: id, Name: name, Kind: "upload", Format: format, Filename: filename, SizeBytes: n, CreatedAt: time.Now().UTC()}
	if err := os.Rename(tmp, filepath.Join(dir, payloadName(info))); err != nil {
		os.RemoveAll(dir)
		return SaveInfo{}, err
	}
	if err := writeSaveInfo(dir, info); err != nil {
		os.RemoveAll(dir)
		return SaveInfo{}, err
	}
	s.agentLog("save uploaded: %s (%s)", name, humanBytes(n))
	return info, nil
}

func writeSaveInfo(dir string, info SaveInfo) error {
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, "save.json"), data)
}

// saveExtensions lists the file types that can be uploaded as single save
// files: the template's own plus any in its file_extensions_setting.
func (s *Server) saveExtensions(t *templates.Template) []string {
	exts := append([]string(nil), t.Saves.FileExtensions...)
	if k := t.Saves.FileExtensionsSetting; k != "" {
		s.mu.Lock()
		v := s.settings[k]
		s.mu.Unlock()
		for _, e := range strings.FieldsFunc(v, func(r rune) bool { return r == ' ' || r == ',' || r == ';' }) {
			e = strings.ToLower(strings.TrimSpace(e))
			if e == "" || e == "." || e == ".zip" {
				continue
			}
			if !strings.HasPrefix(e, ".") {
				e = "." + e
			}
			exts = append(exts, e)
		}
	}
	return exts
}

func (s *Server) saveRoot(t *templates.Template) (string, string, error) {
	if t.Saves.Dir == "" {
		return "", "", fmt.Errorf("%s does not define a save folder", t.Name)
	}
	rel, err := render(t.Saves.Dir, s.renderCtx())
	if err != nil {
		return "", "", err
	}
	if strings.TrimSpace(rel) == "" {
		return "", "", fmt.Errorf("no save folder is set; set it in the server's settings")
	}
	abs, err := archive.SafeJoin(s.filesDir(), rel)
	if err != nil {
		return "", "", err
	}
	if abs == s.filesDir() {
		return "", "", fmt.Errorf("save folder cannot be the whole server folder")
	}
	return rel, abs, nil
}

// Backup zips the current save folder into a new stored save. If the server
// is running the template's pre-backup console command (e.g. Minecraft's
// "save-all flush") is sent first.
func (s *Server) Backup(name string) (SaveInfo, error) {
	return s.backup(name, "backup")
}

func (s *Server) backup(name, kind string) (SaveInfo, error) {
	t, err := s.template()
	if err != nil {
		return SaveInfo{}, err
	}
	_, root, err := s.saveRoot(t)
	if err != nil {
		return SaveInfo{}, err
	}
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return SaveInfo{}, fmt.Errorf("there is no save data yet (%s is missing)", t.Saves.Dir)
	}
	s.mu.Lock()
	running := s.state == StateRunning
	s.mu.Unlock()
	if running && t.Saves.PreBackupCommand != "" && kind == "backup" {
		if err := s.SendCommand(t.Saves.PreBackupCommand); err == nil {
			wait := t.Saves.PreBackupWaitSeconds
			if wait <= 0 {
				wait = 5
			}
			time.Sleep(time.Duration(wait) * time.Second)
		}
	}
	if name == "" {
		name = kind + " " + time.Now().Format("2006-01-02 15:04")
	}
	id := newSaveID()
	dir := filepath.Join(s.savesDir(), id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return SaveInfo{}, err
	}
	zipPath := filepath.Join(dir, "save.zip")
	if err := archive.ZipDir(root, zipPath, t.Saves.Exclude...); err != nil {
		os.RemoveAll(dir)
		return SaveInfo{}, err
	}
	st, _ := os.Stat(zipPath)
	info := SaveInfo{ID: id, Name: name, Kind: kind, Format: "zip", Filename: s.ID() + "-" + id + ".zip", SizeBytes: st.Size(), CreatedAt: time.Now().UTC()}
	if err := writeSaveInfo(dir, info); err != nil {
		os.RemoveAll(dir)
		return SaveInfo{}, err
	}
	s.agentLog("%s created: %s (%s)", kind, name, humanBytes(info.SizeBytes))
	if kind == "auto" {
		s.pruneAutoSaves()
	}
	return info, nil
}

func (s *Server) pruneAutoSaves() {
	saves, err := s.ListSaves()
	if err != nil {
		return
	}
	n := 0
	for _, sv := range saves {
		if sv.Kind != "auto" {
			continue
		}
		n++
		if n > keepAutoSaves {
			_ = s.DeleteSave(sv.ID)
		}
	}
}

// Restore puts a stored save in place. The server must be stopped. The
// current save folder is backed up first (kind "auto"), so a restore can
// always be undone.
func (s *Server) Restore(id string) error {
	t, err := s.template()
	if err != nil {
		return err
	}
	info, err := s.GetSave(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.isActiveLocked() {
		s.mu.Unlock()
		return ErrRunning
	}
	if s.state == StateInstalling || s.state == StateRestoring {
		s.mu.Unlock()
		return ErrBusy
	}
	prev := s.state
	s.state = StateRestoring
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.state == StateRestoring {
			s.state = prev
			if prev == StateCrashed {
				s.state = s.idleStateLocked()
			}
		}
		s.mu.Unlock()
	}()

	rel, root, err := s.saveRoot(t)
	if err != nil {
		return err
	}
	payload := filepath.Join(s.savesDir(), id, payloadName(info))

	if info.Format == "file" {
		if err := os.MkdirAll(root, 0o755); err != nil {
			return err
		}
		target := filepath.Join(root, info.Filename)
		if _, err := os.Stat(target); err == nil {
			if _, err := s.backup("before restoring "+info.Name, "auto"); err != nil {
				return fmt.Errorf("backing up current save: %w", err)
			}
		}
		if err := copyFile(payload, target); err != nil {
			return err
		}
		if t.Saves.LoadSetting != "" {
			s.mu.Lock()
			err := s.setSettingLocked(t.Saves.LoadSetting, path.Join(filepath.ToSlash(rel), info.Filename))
			s.mu.Unlock()
			if err != nil {
				return err
			}
		}
		s.agentLog("restored save file %s", info.Filename)
		return nil
	}

	// Zip: extract to a staging folder, find the save root, then swap it in.
	staging := filepath.Join(s.dir, "restore-staging")
	os.RemoveAll(staging)
	defer os.RemoveAll(staging)
	if err := archive.Extract(payload, staging, archive.Options{}); err != nil {
		return fmt.Errorf("extracting save: %w", err)
	}
	src := staging
	if t.Saves.Marker != "" {
		found, err := findMarker(staging, t.Saves.Marker)
		if err != nil {
			return err
		}
		src = found
	} else if top := singleSubdir(staging); top != "" && filepath.Base(top) == filepath.Base(root) {
		// A zip of the save folder itself (e.g. "save/..."): use its contents.
		src = top
	}
	if entries, err := os.ReadDir(root); err == nil && len(entries) > 0 {
		if _, err := s.backup("before restoring "+info.Name, "auto"); err != nil {
			return fmt.Errorf("backing up current save: %w", err)
		}
	}
	if err := os.RemoveAll(root); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(root), 0o755); err != nil {
		return err
	}
	// moveDir copies when the game folder is on another drive than the
	// agent's data folder (an existing install).
	if err := moveDir(src, root); err != nil {
		return err
	}
	s.agentLog("restored save %s", info.Name)
	return nil
}

// findMarker returns the shallowest directory under dir that contains marker.
func findMarker(dir, marker string) (string, error) {
	best := ""
	bestDepth := 1 << 30
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && strings.EqualFold(info.Name(), marker) {
			d := strings.Count(p, string(filepath.Separator))
			if d < bestDepth {
				best, bestDepth = filepath.Dir(p), d
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if best == "" {
		return "", fmt.Errorf("the uploaded zip does not look like a save: %s not found", marker)
	}
	return best, nil
}

func singleSubdir(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		return ""
	}
	return filepath.Join(dir, entries[0].Name())
}

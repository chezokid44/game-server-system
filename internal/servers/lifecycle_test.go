package servers

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/chezokid44/game-server-system/internal/templates"
)

// buildFakeGame compiles testdata/fakegame once per test binary.
func buildFakeGame(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "fakegame")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", out, "./testdata/fakegame")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building fake game: %v\n%s", err, b)
	}
	return out
}

func tarGz(files map[string]string) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg})
		tw.Write([]byte(content))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func zipBytes(files map[string]string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, _ := zw.Create(name)
		w.Write([]byte(content))
	}
	zw.Close()
	return buf.Bytes()
}

// fakeUpstream serves a Mojang-style manifest and a runtime archive.
func fakeUpstream(t *testing.T) *httptest.Server {
	jar := []byte("not really a jar")
	sum := sha1.Sum(jar)
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"latest":   map[string]string{"release": "1.99", "snapshot": "2.0-pre"},
			"versions": []map[string]string{{"id": "1.99", "url": srv.URL + "/1.99.json"}},
		})
	})
	mux.HandleFunc("/1.99.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"downloads":{"server":{"sha1":"%s","url":"%s/server.jar"}},"javaVersion":{"majorVersion":21}}`, hex.EncodeToString(sum[:]), srv.URL)
	})
	mux.HandleFunc("/server.jar", func(w http.ResponseWriter, r *http.Request) { w.Write(jar) })
	mux.HandleFunc("/runtime-21.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		w.Write(tarGz(map[string]string{"jdk-21-jre/release": "JAVA_VERSION=21", "jdk-21-jre/bin/readme": "hi"}))
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func testManager(t *testing.T, upstream string, game string) (*Manager, string) {
	t.Helper()
	data := t.TempDir()
	tmplDir := filepath.Join(data, "templates")
	os.MkdirAll(tmplDir, 0o755)
	tmpl := map[string]any{
		"id":   "fake",
		"name": "Fake Game",
		"settings": []map[string]any{
			{"key": "accept_eula", "type": "bool", "default": "false"},
			{"key": "motd", "default": "hello"},
			{"key": "version", "default": "latest"},
		},
		"ports":    []map[string]any{{"name": "game", "default": 41000, "protocol": "tcp"}},
		"requires": []map[string]any{{"setting": "accept_eula", "equals": "true", "message": "accept the EULA"}},
		"install": []map[string]any{
			{"type": "mojang-server", "version": "{{.Settings.version}}", "dest": "server.jar", "manifest_url": upstream + "/manifest.json"},
			{"type": "download", "url": upstream + "/runtime-{{.Vars.java_major}}.tar.gz", "dest": "runtime/java", "extract": true, "strip_top_level": true, "clean": true},
			{"type": "write", "path": "installed.txt", "content": "v={{.Vars.mc_version}}"},
			{"type": "download", "os": "plan9", "url": "http://invalid.invalid/x", "dest": "never"},
		},
		"files": []map[string]any{
			{"path": "server.properties", "format": "properties", "values": map[string]string{"server-port": "{{.Ports.game}}", "motd": "{{.Settings.motd}}"}},
		},
		"start":         map[string]any{"command": filepath.ToSlash(game), "args": []string{"--port", "{{.Ports.game}}", "{{if eq .Settings.motd \"skip\"}}--never{{end}}"}},
		"stop":          map[string]any{"command": "stop", "timeout_seconds": 3},
		"ready_pattern": `Done \([0-9.,]+s\)!`,
		"query":         map[string]any{"type": "minecraft", "port": "game"},
		"saves":         map[string]any{"dir": "world", "marker": "level.dat", "file_extensions": []string{".dat"}},
	}
	b, _ := json.Marshal(tmpl)
	os.WriteFile(filepath.Join(tmplDir, "fake.json"), b, 0o644)
	reg, err := templates.NewRegistry(tmplDir)
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(data, reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Shutdown(t.Context()) })
	return m, data
}

func waitState(t *testing.T, s *Server, want State) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if st := s.Status(); st.State == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	st := s.Status()
	var lines []string
	for _, l := range s.Logs(50, 0) {
		lines = append(lines, l.Stream+": "+l.Text)
	}
	t.Fatalf("state = %s (last error %q), want %s\nlogs:\n%s", st.State, st.LastError, want, strings.Join(lines, "\n"))
}

func waitPlayers(t *testing.T, s *Server, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var p *Players
	for time.Now().Before(deadline) {
		if p = s.Status().Players; p != nil && p.Online != nil && *p.Online == want {
			if p.Max == nil || *p.Max != 10 || len(p.Names) != 2 {
				t.Fatalf("players %+v", p)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("players = %+v, want %d online", p, want)
}

func waitLog(t *testing.T, s *Server, substr string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, l := range s.Logs(0, 0) {
			if strings.Contains(l.Text, substr) {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("log line %q not seen", substr)
}

func TestLifecycle(t *testing.T) {
	game := buildFakeGame(t)
	up := fakeUpstream(t)
	m, _ := testManager(t, up.URL, game)

	s, err := m.Create(CreateRequest{Name: "My Fake Server", Template: "fake", Settings: map[string]string{"motd": "hi there"}})
	if err != nil {
		t.Fatal(err)
	}
	if st := s.Status(); st.State != StateNotInstalled || st.Ports[0].Port < 41000 {
		t.Fatalf("unexpected status %+v", st)
	}
	if err := s.Start(); err != ErrNotInstalled {
		t.Fatalf("start before install: %v", err)
	}

	// Install.
	if err := s.Install(); err != nil {
		t.Fatal(err)
	}
	waitState(t, s, StateStopped)
	st := s.Status()
	if !st.Installed || st.Vars["java_major"] != "21" || st.Vars["mc_version"] != "1.99" {
		t.Fatalf("install vars: %+v", st)
	}
	if b, _ := os.ReadFile(filepath.Join(s.filesDir(), "runtime", "java", "release")); string(b) != "JAVA_VERSION=21" {
		t.Fatalf("runtime not extracted: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(s.filesDir(), "installed.txt")); string(b) != "v=1.99" {
		t.Fatalf("write step: %q", b)
	}

	// Requirement blocks start.
	if err := s.Start(); err == nil || !strings.Contains(err.Error(), "EULA") {
		t.Fatalf("expected EULA error, got %v", err)
	}
	yes := "true"
	if _, err := m.Update(s.ID(), UpdateRequest{Settings: map[string]*string{"accept_eula": &yes}}); err != nil {
		t.Fatal(err)
	}

	// Start and wait for the ready line.
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	waitState(t, s, StateRunning)
	port := s.Status().Ports[0].Port
	waitLog(t, s, fmt.Sprintf("--port %d", port))
	waitLog(t, s, "motd=hi there")
	if s.Status().PID == 0 {
		t.Fatal("no pid while running")
	}
	if st := s.Status(); st.Players == nil || !st.Players.Supported {
		t.Fatalf("players while running: %+v", st.Players)
	}
	waitPlayers(t, s, 2)

	// Console.
	if err := s.SendCommand("say hello"); err != nil {
		t.Fatal(err)
	}
	waitLog(t, s, "echo: say hello")

	// Backup while running.
	backup, err := s.Backup("first")
	if err != nil {
		t.Fatal(err)
	}
	if backup.Format != "zip" || backup.SizeBytes == 0 {
		t.Fatalf("backup: %+v", backup)
	}

	// Restore refuses while running.
	if err := s.Restore(backup.ID); err != ErrRunning {
		t.Fatalf("restore while running: %v", err)
	}

	// Graceful stop.
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(); st.State != StateStopped || *st.LastExitCode != 0 || st.Players != nil {
		t.Fatalf("after stop: %+v", st)
	}

	// Upload a zip whose world is nested in a folder, then restore it.
	up1, err := s.UploadSave("uploaded world", "myworld.zip", bytes.NewReader(zipBytes(map[string]string{
		"MyWorld/level.dat":        "uploaded world",
		"MyWorld/region/r.0.0.mca": "R",
	})))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Restore(up1.ID); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(s.filesDir(), "world", "level.dat")); string(b) != "uploaded world" {
		t.Fatalf("restore did not replace world: %q", b)
	}
	saves, _ := s.ListSaves()
	kinds := map[string]int{}
	for _, sv := range saves {
		kinds[sv.Kind]++
	}
	if kinds["auto"] != 1 || kinds["upload"] != 1 || kinds["backup"] != 1 {
		t.Fatalf("save kinds: %v", kinds)
	}

	// Bad uploads are rejected.
	if _, err := s.UploadSave("", "notes.txt", strings.NewReader("x")); err == nil {
		t.Fatal("txt upload accepted")
	}
	if _, err := s.UploadSave("", "bad.zip", bytes.NewReader(zipBytes(map[string]string{"readme": "x"}))); err != nil {
		t.Fatal(err)
	}

	// The restored world is what the game sees.
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	waitState(t, s, StateRunning)
	s.SendCommand("world")
	waitLog(t, s, "world is: uploaded world")

	// Stop timeout falls back to kill.
	s.SendCommand("hang")
	waitLog(t, s, "ignoring everything")
	start := time.Now()
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 3*time.Second {
		t.Fatal("did not wait for graceful stop")
	}
	waitLog(t, s, "killing it")
	if s.Status().State != StateStopped {
		t.Fatal("not stopped after kill")
	}

	// Crash with auto restart.
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	waitState(t, s, StateRunning)
	s.SendCommand("crash")
	waitLog(t, s, "exited unexpectedly (exit code 3)")
	waitLog(t, s, "restarting in 5s")
	waitState(t, s, StateRunning)
	if s.Status().RecentRestarts != 1 {
		t.Fatalf("restarts = %d", s.Status().RecentRestarts)
	}

	// Delete refuses while running, then works.
	if err := m.Delete(s.ID()); err != ErrRunning {
		t.Fatalf("delete running: %v", err)
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := m.Delete(s.ID()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.dir); !os.IsNotExist(err) {
		t.Fatal("server folder still there")
	}
}

func TestSingleFileSaveRestore(t *testing.T) {
	game := buildFakeGame(t)
	up := fakeUpstream(t)
	m, data := testManager(t, up.URL, game)
	// Add a template with a load setting, like OpenTTD.
	tmpl := `{"id":"filesave","name":"File Save Game","settings":[{"key":"load_save"}],
	  "start":{"command":"` + filepath.ToSlash(game) + `"},
	  "saves":{"dir":"save","file_extensions":[".sav"],"load_setting":"load_save"}}`
	os.WriteFile(filepath.Join(data, "templates", "filesave.json"), []byte(tmpl), 0o644)
	if err := m.Templates().Reload(); err != nil {
		t.Fatal(err)
	}
	s, err := m.Create(CreateRequest{Name: "ttd", Template: "filesave", Install: true})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, s, StateStopped)
	info, err := s.UploadSave("", "My Game.sav", strings.NewReader("SAVEDATA"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Format != "file" {
		t.Fatalf("format %s", info.Format)
	}
	if err := s.Restore(info.ID); err != nil {
		t.Fatal(err)
	}
	if got := s.Status().Settings["load_save"]; got != "save/My Game.sav" {
		t.Fatalf("load_save = %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(s.filesDir(), "save", "My Game.sav")); string(b) != "SAVEDATA" {
		t.Fatal("file not restored")
	}
	// Server state survives a reload from disk.
	m2, err := NewManager(data, m.Templates())
	if err != nil {
		t.Fatal(err)
	}
	s2, err := m2.Get(s.ID())
	if err != nil {
		t.Fatal(err)
	}
	if st := s2.Status(); !st.Installed || st.Settings["load_save"] != "save/My Game.sav" {
		t.Fatalf("reloaded: %+v", st)
	}
}

func TestPortAllocationAvoidsConflicts(t *testing.T) {
	m, _ := testManager(t, "http://unused", "fake")
	a, err := m.Create(CreateRequest{Name: "a", Template: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.Create(CreateRequest{Name: "b", Template: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	pa, pb := a.Status().Ports[0].Port, b.Status().Ports[0].Port
	if pa == pb {
		t.Fatalf("both servers got port %d", pa)
	}
	if _, err := m.Create(CreateRequest{Name: "c", Template: "fake", Ports: map[string]int{"game": pa}}); err == nil {
		t.Fatal("duplicate port accepted")
	}
	if _, err := m.Create(CreateRequest{Name: "d", Template: "fake", Settings: map[string]string{"nope": "1"}}); err == nil {
		t.Fatal("unknown setting accepted")
	}
}

func TestBuiltinTemplatesLoad(t *testing.T) {
	reg, err := templates.NewRegistry("")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"minecraft-java", "openttd", "custom"} {
		tm, ok := reg.Get(id)
		if !ok {
			t.Fatalf("missing builtin %s", id)
		}
		// Every template string must parse and render with defaults.
		s := &Server{cfg: ServerConfig{ID: "x", Ports: map[string]int{}, Vars: map[string]string{"java_major": "21"}}, dir: t.TempDir()}
		s.settings, _ = tm.ResolveSettings(nil)
		for _, p := range tm.Ports {
			s.cfg.Ports[p.Name] = p.Default
		}
		rc := newRenderContext(s)
		check := func(v string) {
			if _, err := render(v, rc); err != nil {
				t.Errorf("%s: %v", id, err)
			}
		}
		check(tm.Start.Command)
		check(tm.Start.ArgsLine)
		check(tm.Stop.Command)
		check(tm.Saves.Dir)
		for _, a := range tm.Start.Args {
			check(a)
		}
		for _, st := range tm.Install {
			check(st.URL)
			check(st.When)
			check(st.Version)
		}
		for _, f := range tm.Files {
			check(f.Content)
			for _, v := range f.Values {
				check(v)
			}
		}
	}
}

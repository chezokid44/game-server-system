package servers

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestSplitArgs(t *testing.T) {
	cases := map[string][]string{
		``:                                  nil,
		`  -a  b `:                          {"-a", "b"},
		`-jar "my server.jar" nogui`:        {"-jar", "my server.jar", "nogui"},
		`--name='it''s' x`:                  {"--name=its", "x"},
		`C:\Games\x.exe "say \"hi\""`:       {`C:\Games\x.exe`, `say "hi"`},
		`-batchmode -nographics -port 2456`: {"-batchmode", "-nographics", "-port", "2456"},
		`""`:                                {""},
	}
	for in, want := range cases {
		got, err := splitArgs(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("splitArgs(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := splitArgs(`"open`); err == nil {
		t.Error("unclosed quote accepted")
	}
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func TestDetect(t *testing.T) {
	m, data := testManager(t, "http://invalid.invalid", "fake")

	// Paper Minecraft server.
	mc := t.TempDir()
	writeFile(t, filepath.Join(mc, "paper-1.21.4-100.jar"), "jar", 0o644)
	writeFile(t, filepath.Join(mc, "eula.txt"), "#x\neula=true\n", 0o644)
	writeFile(t, filepath.Join(mc, "server.properties"), "server-port=25570\nmotd=Hello \\u00A7aWorld\nmax-players=20\ngamemode=creative\nlevel-name=survival\nwhite-list=true\n", 0o644)
	d, err := m.Detect(mc)
	if err != nil {
		t.Fatal(err)
	}
	if d.Template != "minecraft-java" || d.Settings["jar"] != "paper-1.21.4-100.jar" || d.Settings["accept_eula"] != "true" ||
		d.Settings["motd"] != "Hello §aWorld" || d.Settings["max_players"] != "20" || d.Settings["gamemode"] != "creative" ||
		d.Settings["level_name"] != "survival" || d.Settings["whitelist"] != "true" || d.Settings["java_path"] != "java" || d.Ports["game"] != 25570 {
		t.Fatalf("minecraft detection: %+v", d)
	}

	// OpenTTD in the folder itself.
	ttd := t.TempDir()
	writeFile(t, filepath.Join(ttd, exeName("openttd")), "bin", 0o755)
	writeFile(t, filepath.Join(ttd, "openttd.cfg"), "[network]\nserver_name = Trains R Us\nserver_port = 4000\nserver_game_type = public\n", 0o644)
	writeFile(t, filepath.Join(ttd, "secrets.cfg"), "[network]\nserver_password = choo choo\nadmin_password = x\n", 0o600)
	if d, err = m.Detect(ttd); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" && runtime.GOARCH != "amd64" {
		if d.Template != "custom" {
			t.Fatalf("openttd on unsupported platform: %+v", d)
		}
	} else if d.Template != "openttd" || d.Settings["program_dir"] != "." || d.Name != "Trains R Us" || d.Ports["game"] != 4000 || d.Settings["game_type"] != "public" ||
		d.Settings["server_password"] != "choo choo" {
		t.Fatalf("openttd detection: %+v", d)
	}

	// Some other game.
	other := t.TempDir()
	prog := "ValheimServer"
	if runtime.GOOS == "windows" {
		prog += ".exe"
	}
	writeFile(t, filepath.Join(other, "unins000"+filepath.Ext(prog)), "x", 0o755)
	writeFile(t, filepath.Join(other, "tools", "helper"+filepath.Ext(prog)), "x", 0o755)
	writeFile(t, filepath.Join(other, prog), "x", 0o755)
	writeFile(t, filepath.Join(other, "readme.txt"), "x", 0o644)
	os.MkdirAll(filepath.Join(other, "Saves"), 0o755)
	if d, err = m.Detect(other); err != nil {
		t.Fatal(err)
	}
	if d.Template != "custom" || d.Settings["command"] != prog || d.Settings["save_dir"] != "Saves" ||
		len(d.Programs) != 2 || d.Programs[1] != "tools/helper"+filepath.Ext(prog) {
		t.Fatalf("custom detection: %+v", d)
	}

	// Bad folders.
	for _, p := range []string{"", "relative/path", filepath.Join(other, "readme.txt"), filepath.Join(other, "missing"), data, filepath.Join(data, "servers")} {
		if _, err := m.Detect(p); err == nil {
			t.Errorf("Detect(%q) accepted", p)
		}
	}
}

func TestExistingInstall(t *testing.T) {
	game := buildFakeGame(t)
	m, data := testManager(t, "http://invalid.invalid", game)

	// A game installed by hand, with a world already in it.
	dir := filepath.Join(t.TempDir(), "My Game")
	bin := filepath.Join(dir, "bin", "fakeserver")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	raw, err := os.ReadFile(game)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, bin, string(raw), 0o755)
	writeFile(t, filepath.Join(dir, "world", "level.dat"), "my old world", 0o644)
	writeFile(t, filepath.Join(dir, "keep.txt"), "do not touch", 0o644)

	d, err := m.Detect(dir)
	if err != nil {
		t.Fatal(err)
	}
	if d.Template != "custom" || d.Settings["command"] != "bin/"+filepath.Base(bin) || d.Settings["save_dir"] != "world" {
		t.Fatalf("detection: %+v", d)
	}
	settings := d.Settings
	settings["args"] = `--port {{.Ports.game}} "two words"`
	settings["stop_command"] = "stop"
	settings["save_extensions"] = "dat"
	s, err := m.Create(CreateRequest{Name: d.Name, Template: d.Template, Settings: settings, InstallDir: dir + string(filepath.Separator), Install: true})
	if err != nil {
		t.Fatal(err)
	}
	st := s.Status()
	if st.State != StateStopped || !st.Installed || st.InstallDir != dir {
		t.Fatalf("status after adding: %+v", st)
	}
	if err := s.Install(); !errors.Is(err, ErrExistingInstall) {
		t.Fatalf("install over existing: %v", err)
	}
	if _, err := m.Create(CreateRequest{Name: "again", Template: "custom", InstallDir: dir}); err == nil {
		t.Fatal("same folder added twice")
	}

	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	waitLog(t, s, "args: --port "+strconv.Itoa(st.Ports[0].Port)+" two words")
	if err := s.SendCommand("world"); err != nil {
		t.Fatal(err)
	}
	waitLog(t, s, "world is: my old world") // runs in the existing folder

	// Saves: back up the existing world, upload and restore another one.
	backup, err := s.Backup("")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	waitLog(t, s, "server stopped")
	up, err := s.UploadSave("", "new.zip", bytes.NewReader(zipBytes(map[string]string{"world/level.dat": "uploaded world"})))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Restore(up.ID); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "world", "level.dat")); string(b) != "uploaded world" {
		t.Fatalf("after restore: %q", b)
	}
	if err := s.Restore(backup.ID); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "world", "level.dat")); string(b) != "my old world" {
		t.Fatalf("after restoring the backup: %q", b)
	}
	if _, err := s.UploadSave("", "level.dat", strings.NewReader("single file")); err != nil {
		t.Fatalf("single-file upload with a custom extension: %v", err)
	}

	// The agent reloads it from server.json.
	m2, err := NewManager(data, m.Templates())
	if err != nil {
		t.Fatal(err)
	}
	s2, err := m2.Get(s.ID())
	if err != nil || s2.Status().InstallDir != dir || s2.Status().State != StateStopped {
		t.Fatalf("reloaded: %v %+v", err, s2.Status())
	}

	// Deleting the server leaves the game folder alone.
	if err := m.Delete(s.ID()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "keep.txt")); string(b) != "do not touch" {
		t.Fatal("delete touched the game folder")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatal("delete removed the game")
	}
}

func TestCustomNeedsProgram(t *testing.T) {
	m, _ := testManager(t, "http://invalid.invalid", "fake")
	s, err := m.Create(CreateRequest{Name: "empty", Template: "custom", InstallDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err == nil || !strings.Contains(err.Error(), "no program to run") {
		t.Fatalf("start without a program: %v", err)
	}
	if _, err := s.Backup(""); err == nil || !strings.Contains(err.Error(), "no save folder") {
		t.Fatalf("backup without a save folder: %v", err)
	}
}

func TestBrowse(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "b"), 0o755)
	os.MkdirAll(filepath.Join(dir, "A"), 0o755)
	os.MkdirAll(filepath.Join(dir, ".hidden"), 0o755)
	writeFile(t, filepath.Join(dir, "file.txt"), "x", 0o644)
	r := Browse(dir)
	if r.Error != "" || len(r.Dirs) != 2 || r.Dirs[0].Name != "A" || r.Dirs[1].Path != filepath.Join(dir, "b") || r.Parent != filepath.Dir(dir) {
		t.Fatalf("browse: %+v", r)
	}
	if r := Browse(""); len(r.Dirs) == 0 {
		t.Fatal("no roots")
	}
}

func TestResolveCommandPrefersGameFolder(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "my_server.x86_64"), "x", 0o755)
	got, err := resolveCommand("my_server.x86_64", dir)
	if err != nil || got != filepath.Join(dir, "my_server.x86_64") {
		t.Fatalf("resolveCommand = %q, %v", got, err)
	}
	if _, err := resolveCommand("surely-not-on-path-gsagent", dir); err == nil {
		t.Fatal("missing program resolved")
	}
}

package servers

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/chezokid44/game-server-system/internal/templates"
)

// Adding a game that is already installed on the machine: the admin points
// the agent at the game's folder, the agent guesses which template fits and
// how to start it, and the server then runs from that folder. The agent never
// installs into, moves or deletes an existing install.

// Detection is the agent's best guess at how to run an existing install. Its
// fields can be passed straight to Create.
type Detection struct {
	Path     string            `json:"path"`
	Template string            `json:"template"`
	Game     string            `json:"game"`
	Name     string            `json:"name"`
	Settings map[string]string `json:"settings"`
	Ports    map[string]int    `json:"ports,omitempty"`
	// Programs lists programs found in the folder that could be the server,
	// best first, relative to the folder. Only for the custom template.
	Programs []string `json:"programs,omitempty"`
	// Notes are things the admin should check before starting.
	Notes []string `json:"notes,omitempty"`
}

// CleanInstallDir checks that path is an existing folder the agent may run a
// game from, and returns it cleaned.
func (m *Manager) CleanInstallDir(path string) (string, error) {
	path = strings.TrimSpace(path)
	path = strings.Trim(path, `"`)
	if path == "" {
		return "", fmt.Errorf("enter the game's folder")
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("enter the full path of the game's folder, e.g. %s", examplePath())
	}
	path = filepath.Clean(path)
	st, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("folder %s does not exist on this machine", path)
		}
		if errors.Is(err, fs.ErrPermission) {
			return "", fmt.Errorf("the agent is not allowed to open %s; give the account it runs as access to the folder", path)
		}
		return "", err
	}
	if !st.IsDir() {
		return "", fmt.Errorf("%s is a file; choose the folder it is in", path)
	}
	if filepath.Dir(path) == path {
		return "", fmt.Errorf("choose the game's own folder, not the whole drive")
	}
	if within(path, m.dataDir) || within(m.dataDir, path) {
		return "", fmt.Errorf("choose a folder outside the agent's data folder (%s)", m.dataDir)
	}
	return path, nil
}

func examplePath() string {
	if runtime.GOOS == "windows" {
		return `D:\Games\MyServer`
	}
	return "/opt/myserver"
}

// within reports whether path is dir or inside it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		if r2, err := filepath.Rel(strings.ToLower(dir), strings.ToLower(path)); err == nil {
			rel = r2
		}
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// checkWritable makes sure the agent can write config files and restore
// saves in dir.
func checkWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".gsagent-write-test-*")
	if err != nil {
		return fmt.Errorf("the agent cannot write to %s; give the account it runs as write access to the folder (%v)", dir, errors.Unwrap(err))
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

// Detect looks at an existing install and suggests how to add it.
func (m *Manager) Detect(path string) (Detection, error) {
	dir, err := m.CleanInstallDir(path)
	if err != nil {
		return Detection{}, err
	}
	if _, err := os.ReadDir(dir); err != nil {
		return Detection{}, fmt.Errorf("cannot read %s: %v", dir, err)
	}
	usable := func(id string) bool {
		t, ok := m.reg.Get(id)
		return ok && t.SupportsPlatform()
	}
	var d Detection
	switch {
	case usable("minecraft-java") && detectMinecraft(dir, &d):
	case usable("openttd") && detectOpenTTD(dir, &d):
	default:
		detectCustom(dir, &d)
	}
	d.Path = dir
	if d.Name == "" {
		d.Name = filepath.Base(dir)
	}
	if t, ok := m.reg.Get(d.Template); ok && d.Game == "" {
		d.Game = t.Name
	}
	if err := checkWritable(dir); err != nil {
		d.Notes = append(d.Notes, err.Error())
	}
	m.mu.RLock()
	for _, s := range m.servers {
		if s.cfg.InstallDir != "" && samePath(s.cfg.InstallDir, dir) {
			d.Notes = append(d.Notes, fmt.Sprintf("This folder is already used by the server %q.", s.cfg.Name))
		}
	}
	m.mu.RUnlock()
	return d, nil
}

func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func exeName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// ---- Minecraft ----

var mcJarWords = []string{"server", "minecraft", "paper", "spigot", "purpur", "fabric", "forge", "quilt", "folia", "bukkit", "craftbukkit", "pufferfish", "mohist"}

func detectMinecraft(dir string, d *Detection) bool {
	propsPath := filepath.Join(dir, "server.properties")
	hasProps := exists(propsPath)
	jars, _ := filepath.Glob(filepath.Join(dir, "*.jar"))
	jar := ""
	best := -1
	for _, j := range jars {
		name := strings.ToLower(filepath.Base(j))
		score := 0
		if name == "server.jar" {
			score = 100
		}
		for _, w := range mcJarWords {
			if strings.Contains(name, w) {
				score += 10
			}
		}
		if strings.Contains(name, "installer") {
			score -= 50
		}
		if score > best {
			best, jar = score, filepath.Base(j)
		}
	}
	if jar != "" && best < 10 && !hasProps && !exists(filepath.Join(dir, "eula.txt")) {
		jar = "" // a jar, but nothing says it is Minecraft
	}
	if !hasProps && jar == "" {
		return false
	}
	props, _ := readProperties(propsPath)
	settings := map[string]string{}
	set := func(key, v string, allowed ...string) {
		if v == "" {
			return
		}
		if len(allowed) > 0 {
			ok := false
			for _, a := range allowed {
				ok = ok || a == v
			}
			if !ok {
				return
			}
		}
		settings[key] = v
	}
	set("motd", props["motd"])
	if _, err := strconv.Atoi(props["max-players"]); err == nil {
		set("max_players", props["max-players"])
	}
	set("gamemode", props["gamemode"], "survival", "creative", "adventure", "spectator")
	set("difficulty", props["difficulty"], "peaceful", "easy", "normal", "hard")
	set("online_mode", props["online-mode"], "true", "false")
	set("whitelist", props["white-list"], "true", "false")
	set("level_name", props["level-name"])
	if eula, _ := readProperties(filepath.Join(dir, "eula.txt")); strings.EqualFold(eula["eula"], "true") {
		settings["accept_eula"] = "true"
	}
	ports := map[string]int{}
	if p, err := strconv.Atoi(props["server-port"]); err == nil && p > 0 && p < 65536 {
		ports["game"] = p
	}

	if jar == "" {
		// Forge and NeoForge start from a script instead of a jar.
		script := ""
		for _, s := range []string{"run.bat", "run.sh", "start.bat", "start.sh"} {
			if (strings.HasSuffix(s, ".bat") == (runtime.GOOS == "windows")) && exists(filepath.Join(dir, s)) {
				script = s
				break
			}
		}
		if script == "" {
			return false
		}
		level := props["level-name"]
		if level == "" {
			level = "world"
		}
		d.Template = templates.CustomID
		d.Game = "Minecraft (started by " + script + ")"
		d.Settings = map[string]string{"command": script, "args": "nogui", "stop_command": "stop", "save_dir": level}
		d.Ports = ports
		d.Programs = []string{script}
		d.Notes = append(d.Notes, "This looks like a Minecraft server started by a script (Forge or NeoForge), so it is added as a custom game. Settings such as the message of the day stay in server.properties.")
		return true
	}

	settings["jar"] = jar
	java := filepath.Join(dir, "runtime", "java", "bin", exeName("java"))
	if !exists(java) {
		settings["java_path"] = "java"
		if _, err := exec.LookPath("java"); err != nil {
			d.Notes = append(d.Notes, "Java was not found on this machine's PATH. Set \"Java executable\" to the full path of java"+map[bool]string{true: ".exe", false: ""}[runtime.GOOS == "windows"]+" before starting.")
		}
	}
	d.Template = "minecraft-java"
	d.Settings = settings
	d.Ports = ports
	d.Notes = append(d.Notes, "The agent keeps server.properties and updates only the values shown in Settings when the server starts.")
	return true
}

// readProperties reads a Java .properties style file (key=value).
func readProperties(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return map[string]string{}, err
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == '!' {
			continue
		}
		i := strings.IndexAny(line, "=:")
		if i < 0 {
			continue
		}
		out[strings.TrimSpace(line[:i])] = unescapeProperty(strings.TrimSpace(line[i+1:]))
	}
	return out, sc.Err()
}

func unescapeProperty(v string) string {
	if !strings.Contains(v, `\`) {
		return v
	}
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c != '\\' || i+1 >= len(v) {
			b.WriteByte(c)
			continue
		}
		i++
		switch v[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'u':
			if i+4 < len(v) {
				if r, err := strconv.ParseUint(v[i+1:i+5], 16, 32); err == nil {
					b.WriteRune(rune(r))
					i += 4
					continue
				}
			}
			b.WriteByte('u')
		default:
			b.WriteByte(v[i])
		}
	}
	return b.String()
}

// ---- OpenTTD ----

func detectOpenTTD(dir string, d *Detection) bool {
	progDir := ""
	for _, p := range []string{".", "game"} {
		if exists(filepath.Join(dir, p, exeName("openttd"))) {
			progDir = p
			break
		}
	}
	if progDir == "" {
		return false
	}
	settings := map[string]string{"program_dir": progDir}
	ports := map[string]int{}
	cfg := readINI(filepath.Join(dir, "openttd.cfg"))
	if v := cfg["network.server_name"]; v != "" {
		settings["server_name"] = v
		d.Name = v
	}
	switch v := cfg["network.server_game_type"]; v {
	case "local", "invite-only", "public":
		settings["game_type"] = v
	}
	// Keep the join password the server already has. OpenTTD 12 and later
	// keep it in secrets.cfg; older versions in openttd.cfg.
	if v := readINI(filepath.Join(dir, "secrets.cfg"))["network.server_password"]; v != "" {
		settings["server_password"] = v
	} else if v := cfg["network.server_password"]; v != "" {
		settings["server_password"] = v
	}
	if p, err := strconv.Atoi(cfg["network.server_port"]); err == nil && p > 0 && p < 65536 {
		ports["game"] = p
	}
	if p, err := strconv.Atoi(cfg["network.server_admin_port"]); err == nil && p > 0 && p < 65536 {
		ports["admin"] = p
	}
	d.Template = "openttd"
	d.Settings = settings
	d.Ports = ports
	if len(cfg) == 0 {
		d.Notes = append(d.Notes, "The agent starts OpenTTD with openttd.cfg from this folder. If your server's settings are in your user folder (Documents\\OpenTTD or ~/.config/openttd), copy openttd.cfg here first.")
	}
	d.Notes = append(d.Notes, "Saves you upload go into the save folder here. To load an existing game, set \"Savegame to load\".")
	return true
}

// readINI reads "section.key" values from an INI file.
func readINI(path string) map[string]string {
	out := map[string]string{}
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	section := ""
	for _, line := range splitLines(string(data)) {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == ';' || line[0] == '#' {
			continue
		}
		if line[0] == '[' && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if i := strings.Index(line, "="); i > 0 {
			out[section+"."+strings.TrimSpace(line[:i])] = strings.TrimSpace(line[i+1:])
		}
	}
	return out
}

// ---- any other game ----

var skipProgramWords = []string{"unins", "uninstall", "setup", "install", "redist", "vcredist", "dxsetup", "prereq", "crash", "errorreporter", "reporter", "update", "launcher", "steamcmd", "steamservice"}

// detectCustom lists programs that could be the server, best first.
func detectCustom(dir string, d *Detection) {
	type cand struct {
		rel   string
		score int
	}
	var cands []cand
	seen := 0
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		seen++
		if seen > 20000 {
			return filepath.SkipAll
		}
		rel, _ := filepath.Rel(dir, p)
		depth := strings.Count(rel, string(filepath.Separator))
		if e.IsDir() {
			if p != dir && (depth >= 3 || strings.HasPrefix(e.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		name := strings.ToLower(e.Name())
		ext := filepath.Ext(name)
		ok := false
		switch {
		case ext == ".jar":
			ok = true
		case runtime.GOOS == "windows":
			ok = ext == ".exe" || ext == ".bat" || ext == ".cmd"
		default:
			if ext == ".sh" || ext == ".x86_64" || ext == ".x86" {
				ok = true
			} else if ext == "" || strings.HasPrefix(ext, ".x") {
				if info, err := e.Info(); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
					ok = true
				}
			}
		}
		if !ok {
			return nil
		}
		for _, w := range skipProgramWords {
			if strings.Contains(name, w) {
				return nil
			}
		}
		score := -3 * depth
		if strings.Contains(name, "server") {
			score += 10
		}
		if strings.Contains(name, "dedicated") || strings.Contains(name, "headless") {
			score += 10
		}
		if strings.HasPrefix(name, "start") || strings.HasPrefix(name, "run") {
			score += 4
		}
		cands = append(cands, cand{filepath.ToSlash(rel), score})
		return nil
	})
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].rel < cands[j].rel
	})
	for i, c := range cands {
		if i == 15 {
			break
		}
		d.Programs = append(d.Programs, c.rel)
	}
	d.Template = templates.CustomID
	d.Game = "Other game"
	d.Settings = map[string]string{}
	if len(d.Programs) > 0 {
		for k, v := range ProgramSettings(d.Programs[0]) {
			d.Settings[k] = v
		}
	} else {
		d.Notes = append(d.Notes, "No server program was found in this folder. Enter the program to run yourself.")
	}
	entries, _ := os.ReadDir(dir)
	for _, want := range []string{"save", "saves", "savegames", "savegame", "saved", "world", "worlds"} {
		for _, e := range entries {
			if e.IsDir() && strings.EqualFold(e.Name(), want) {
				d.Settings["save_dir"] = e.Name()
				break
			}
		}
		if d.Settings["save_dir"] != "" {
			break
		}
	}
	d.Notes = append(d.Notes, "Check the program and its arguments, and set the game port to the port the game is configured to use.")
}

// ProgramSettings returns custom template settings that run program (a path
// relative to the game folder).
func ProgramSettings(program string) map[string]string {
	if strings.EqualFold(filepath.Ext(program), ".jar") {
		return map[string]string{"command": "java", "args": "-jar " + quoteArg(program)}
	}
	return map[string]string{"command": program}
}

func quoteArg(a string) string {
	if a == "" || strings.ContainsAny(a, " \t\"'") {
		return `"` + strings.ReplaceAll(a, `"`, `\"`) + `"`
	}
	return a
}

// splitArgs splits a command line into words like a shell: spaces separate
// words, and double or single quotes group them. A backslash escapes a quote
// inside double quotes; elsewhere it is kept, so Windows paths work.
func splitArgs(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	inWord := false
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else if c == '\\' && quote == '"' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\') {
				i++
				cur.WriteByte(s[i])
			} else {
				cur.WriteByte(c)
			}
		case c == '"' || c == '\'':
			quote = c
			inWord = true
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("a quote is not closed")
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out, nil
}

// moveDir renames src to dst, copying when they are on different drives.
func moveDir(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	err := filepath.WalkDir(src, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if e.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return copyFile(p, target)
	})
	if err != nil {
		return err
	}
	return os.RemoveAll(src)
}

// BrowseResult is a folder listing that helps an admin find a game's install.
type BrowseResult struct {
	Path   string        `json:"path"`
	Parent string        `json:"parent,omitempty"`
	Dirs   []BrowseEntry `json:"dirs"`
	Error  string        `json:"error,omitempty"`
}

// BrowseEntry is one folder.
type BrowseEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// Browse lists the sub-folders of path. An empty path lists the home folder
// and the drives (Windows) or "/".
func Browse(path string) BrowseResult {
	path = strings.TrimSpace(strings.Trim(strings.TrimSpace(path), `"`))
	if path == "" {
		res := BrowseResult{Dirs: []BrowseEntry{}}
		if home, err := os.UserHomeDir(); err == nil {
			res.Dirs = append(res.Dirs, BrowseEntry{Name: "Home (" + home + ")", Path: home})
		}
		for _, r := range fsRoots() {
			res.Dirs = append(res.Dirs, BrowseEntry{Name: r, Path: r})
		}
		return res
	}
	if !filepath.IsAbs(path) {
		return BrowseResult{Path: path, Dirs: []BrowseEntry{}, Error: "enter a full path"}
	}
	path = filepath.Clean(path)
	res := BrowseResult{Path: path, Dirs: []BrowseEntry{}}
	if parent := filepath.Dir(path); parent != path {
		res.Parent = parent
	} else {
		res.Parent = "" // a drive root: going up lists the drives
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	for _, e := range entries {
		isDir := e.IsDir()
		if !isDir && e.Type()&fs.ModeSymlink != 0 {
			if st, err := os.Stat(filepath.Join(path, e.Name())); err == nil && st.IsDir() {
				isDir = true
			}
		}
		if !isDir || strings.HasPrefix(e.Name(), ".") || strings.HasPrefix(e.Name(), "$") {
			continue
		}
		res.Dirs = append(res.Dirs, BrowseEntry{Name: e.Name(), Path: filepath.Join(path, e.Name())})
	}
	sort.Slice(res.Dirs, func(i, j int) bool { return strings.ToLower(res.Dirs[i].Name) < strings.ToLower(res.Dirs[j].Name) })
	return res
}

func fsRoots() []string {
	if runtime.GOOS != "windows" {
		return []string{"/"}
	}
	var out []string
	for c := 'A'; c <= 'Z'; c++ {
		r := string(c) + `:\`
		if _, err := os.Stat(r); err == nil {
			out = append(out, r)
		}
	}
	return out
}

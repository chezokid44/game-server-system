// Package templates defines game templates: JSON files that describe how to
// install, configure, start and stop a dedicated game server. Built-in
// templates are embedded in the binary; admins can add or override templates
// by dropping JSON files into the agent's templates directory.
package templates

import (
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

//go:embed builtin/*.json
var builtinFS embed.FS

// Template describes one game.
type Template struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Website     string `json:"website,omitempty"`
	// Platforms limits the template to operating systems ("linux",
	// "windows") or OS/architecture pairs ("linux/amd64"). Empty means every
	// platform.
	Platforms []string      `json:"platforms,omitempty"`
	Settings  []Setting     `json:"settings,omitempty"`
	Ports     []Port        `json:"ports,omitempty"`
	Requires  []Requirement `json:"requires,omitempty"`
	Install   []Step        `json:"install,omitempty"`
	Files     []FileSpec    `json:"files,omitempty"`
	Start     StartSpec     `json:"start"`
	Stop      StopSpec      `json:"stop,omitempty"`
	Console   ConsoleSpec   `json:"console,omitempty"`
	// ReadyPattern is a regular expression matched against console output.
	// The server is reported as "running" once a line matches. Empty means
	// running as soon as the process starts.
	ReadyPattern string   `json:"ready_pattern,omitempty"`
	Saves        SaveSpec `json:"saves,omitempty"`
	// Query says how the agent asks a running server how many players are
	// online. Empty means the game has no supported query method.
	Query QuerySpec `json:"query,omitempty"`

	// Source is where the template was loaded from ("builtin" or a file path).
	Source string `json:"source"`
}

// Setting is an admin-editable value available to templates as .Settings.<key>.
type Setting struct {
	Key         string   `json:"key"`
	Label       string   `json:"label,omitempty"`
	Description string   `json:"description,omitempty"`
	Type        string   `json:"type,omitempty"` // string (default), int, bool, select, password
	Default     string   `json:"default,omitempty"`
	Options     []string `json:"options,omitempty"` // for select
}

// Port is a network port the game listens on, available as .Ports.<name>.
type Port struct {
	Name        string `json:"name"`
	Default     int    `json:"default"`
	Protocol    string `json:"protocol,omitempty"` // tcp, udp or both (default tcp)
	Description string `json:"description,omitempty"`
	// Private ports (such as a remote admin console) are only for the agent
	// and are never forwarded through the relay.
	Private bool `json:"private,omitempty"`
}

// Requirement must hold before a server can start.
type Requirement struct {
	Setting string `json:"setting"`
	Equals  string `json:"equals"`
	Message string `json:"message"`
}

// Step is one install step. See docs/TEMPLATES.md for the step types.
type Step struct {
	Type string `json:"type"`
	// When is a Go template; the step is skipped unless it renders to a
	// non-empty value other than "false".
	When string `json:"when,omitempty"`
	// OS limits the step to one GOOS value.
	OS string `json:"os,omitempty"`

	// download
	URL           string `json:"url,omitempty"`
	Dest          string `json:"dest,omitempty"`
	Extract       bool   `json:"extract,omitempty"`
	StripTopLevel bool   `json:"strip_top_level,omitempty"`
	Clean         bool   `json:"clean,omitempty"`
	SHA256        string `json:"sha256,omitempty"`

	// mojang-server
	Version     string `json:"version,omitempty"`
	ManifestURL string `json:"manifest_url,omitempty"`

	// steamcmd
	AppID    string `json:"app_id,omitempty"`
	Beta     string `json:"beta,omitempty"`
	Platform string `json:"platform,omitempty"`

	// run
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`

	// write / mkdir
	Path    string `json:"path,omitempty"`
	Content string `json:"content,omitempty"`
}

// FileSpec is a config file written before every start.
type FileSpec struct {
	Path string `json:"path"`
	// Format: "text" writes Content; "properties" merges key=value pairs;
	// "ini" merges "section.key" values.
	Format    string            `json:"format,omitempty"`
	Content   string            `json:"content,omitempty"`
	Values    map[string]string `json:"values,omitempty"`
	Overwrite bool              `json:"overwrite,omitempty"` // text only: replace if it exists
	// Private files (e.g. ones holding passwords) are readable only by the
	// agent's user on Linux and macOS (mode 0600).
	Private bool   `json:"private,omitempty"`
	When    string `json:"when,omitempty"`
}

// StartSpec is the command that runs the server.
type StartSpec struct {
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	// ArgsLine is rendered and split into more arguments (after Args) the
	// way a shell would split words, honouring double and single quotes. It
	// lets an admin type a whole command line into one setting.
	ArgsLine string            `json:"args_line,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	WorkDir  string            `json:"workdir,omitempty"`
}

// StopSpec describes a graceful stop.
type StopSpec struct {
	// Command is written to the server console (stdin). Go template. Empty
	// (after rendering) means the agent sends an interrupt signal (or kills
	// the process on Windows).
	Command        string `json:"command,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

// ConsoleSpec says how console commands reach the server. The default is
// the process's stdin.
type ConsoleSpec struct {
	// Type "openttd-admin" sends commands over OpenTTD's admin port (rcon)
	// using the server's {{.Secret}} as admin password.
	Type string `json:"type,omitempty"`
	// Port names the template port used by the remote console.
	Port string `json:"port,omitempty"`
	// OS limits the remote console to one OS; stdin is used elsewhere.
	OS string `json:"os,omitempty"`
}

// Query types.
const (
	QueryMinecraft    = "minecraft"     // Minecraft Java server list ping
	QueryOpenTTDAdmin = "openttd-admin" // OpenTTD admin port ("clients" over rcon)
	QueryA2S          = "a2s"           // Steam/Source A2S_INFO and A2S_PLAYER over UDP
)

// QuerySpec describes how to count a running server's players.
type QuerySpec struct {
	// Type is "minecraft", "openttd-admin" or "a2s". Empty or "none" turns
	// player counts off.
	Type string `json:"type,omitempty"`
	// Port names the template port the query uses. The agent connects to it
	// on 127.0.0.1.
	Port string `json:"port,omitempty"`
}

// SaveSpec describes where a game keeps its save data.
type SaveSpec struct {
	// Dir is the directory (relative to the server files) that backups capture
	// and zip restores replace. Go template.
	Dir string `json:"dir,omitempty"`
	// Marker is a file that identifies the save root inside uploaded zips,
	// e.g. "level.dat" for Minecraft worlds.
	Marker string `json:"marker,omitempty"`
	// FileExtensions allows single-file uploads (e.g. ".sav").
	FileExtensions []string `json:"file_extensions,omitempty"`
	// FileExtensionsSetting names a setting holding more allowed extensions,
	// separated by spaces or commas.
	FileExtensionsSetting string `json:"file_extensions_setting,omitempty"`
	// LoadSetting is set to the restored file's path (relative to the server
	// files) after a single-file restore.
	LoadSetting string `json:"load_setting,omitempty"`
	// PreBackupCommand is sent to the console before backing up a running
	// server (e.g. "save-all flush"), then the agent waits
	// PreBackupWaitSeconds (default 5) for the game to finish writing.
	PreBackupCommand     string `json:"pre_backup_command,omitempty"`
	PreBackupWaitSeconds int    `json:"pre_backup_wait_seconds,omitempty"`
	// Exclude lists file names (glob patterns) left out of backups, e.g.
	// lock files the running game holds open.
	Exclude []string `json:"exclude,omitempty"`
}

// CustomID is the built-in template for any game that is already installed
// on the machine: the admin supplies the program and its arguments.
const CustomID = "custom"

var validID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Validate checks a template for obvious mistakes.
func (t *Template) Validate() error {
	if !validID.MatchString(t.ID) {
		return fmt.Errorf("template id %q must be lowercase letters, digits, '-' or '_'", t.ID)
	}
	if t.Name == "" {
		return fmt.Errorf("template %s: name is required", t.ID)
	}
	if t.Start.Command == "" {
		return fmt.Errorf("template %s: start.command is required", t.ID)
	}
	seen := map[string]bool{}
	for _, s := range t.Settings {
		if s.Key == "" || seen[s.Key] {
			return fmt.Errorf("template %s: setting keys must be unique and non-empty", t.ID)
		}
		seen[s.Key] = true
	}
	ports := map[string]bool{}
	for _, p := range t.Ports {
		if p.Name == "" || ports[p.Name] {
			return fmt.Errorf("template %s: port names must be unique and non-empty", t.ID)
		}
		if p.Default < 1 || p.Default > 65535 {
			return fmt.Errorf("template %s: port %s has invalid default %d", t.ID, p.Name, p.Default)
		}
		ports[p.Name] = true
	}
	if t.ReadyPattern != "" {
		if _, err := regexp.Compile(t.ReadyPattern); err != nil {
			return fmt.Errorf("template %s: ready_pattern: %v", t.ID, err)
		}
	}
	for i, st := range t.Install {
		switch st.Type {
		case "download":
			if st.URL == "" || st.Dest == "" {
				return fmt.Errorf("template %s: install step %d: download needs url and dest", t.ID, i+1)
			}
		case "mojang-server":
		case "steamcmd":
			if st.AppID == "" {
				return fmt.Errorf("template %s: install step %d: steamcmd needs app_id", t.ID, i+1)
			}
		case "run":
			if st.Command == "" {
				return fmt.Errorf("template %s: install step %d: run needs command", t.ID, i+1)
			}
		case "write", "mkdir":
			if st.Path == "" {
				return fmt.Errorf("template %s: install step %d: %s needs path", t.ID, i+1, st.Type)
			}
		default:
			return fmt.Errorf("template %s: install step %d: unknown type %q", t.ID, i+1, st.Type)
		}
	}
	switch t.Console.Type {
	case "", "stdin":
	case "openttd-admin":
		if !ports[t.Console.Port] {
			return fmt.Errorf("template %s: console.port must name one of the template's ports", t.ID)
		}
	default:
		return fmt.Errorf("template %s: unknown console type %q", t.ID, t.Console.Type)
	}
	switch t.Query.Type {
	case "", "none":
	case QueryMinecraft, QueryOpenTTDAdmin, QueryA2S:
		if !ports[t.Query.Port] {
			return fmt.Errorf("template %s: query.port must name one of the template's ports", t.ID)
		}
	default:
		return fmt.Errorf("template %s: unknown query type %q (use minecraft, openttd-admin or a2s)", t.ID, t.Query.Type)
	}
	if k := t.Saves.FileExtensionsSetting; k != "" && !seen[k] {
		return fmt.Errorf("template %s: saves.file_extensions_setting must name one of the template's settings", t.ID)
	}
	for _, f := range t.Files {
		switch f.Format {
		case "", "text", "properties", "ini":
		default:
			return fmt.Errorf("template %s: file %s: unknown format %q", t.ID, f.Path, f.Format)
		}
	}
	return nil
}

// SupportsPlatform reports whether the template runs on this machine.
func (t *Template) SupportsPlatform() bool {
	if len(t.Platforms) == 0 {
		return true
	}
	for _, p := range t.Platforms {
		if p == runtime.GOOS || p == runtime.GOOS+"/"+runtime.GOARCH {
			return true
		}
	}
	return false
}

// SettingTypePassword marks a secret setting, such as a join password. The
// agent keeps its value out of server status, logs and console output; the
// API hands it out only through the server's secrets endpoint.
const SettingTypePassword = "password"

// IsSecret reports whether the setting holds a secret value.
func (s Setting) IsSecret() bool { return s.Type == SettingTypePassword }

// Setting returns the setting definition for key.
func (t *Template) Setting(key string) (Setting, bool) {
	for _, s := range t.Settings {
		if s.Key == key {
			return s, true
		}
	}
	return Setting{}, false
}

// ResolveSettings merges admin values over template defaults and validates
// their types. Unknown keys are rejected.
func (t *Template) ResolveSettings(values map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for _, s := range t.Settings {
		out[s.Key] = s.Default
	}
	for k, v := range values {
		def, ok := t.Setting(k)
		if !ok {
			return nil, fmt.Errorf("unknown setting %q for %s", k, t.ID)
		}
		if err := checkType(def, v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

func checkType(s Setting, v string) error {
	switch s.Type {
	case "int":
		if v == "" {
			return nil
		}
		if _, err := strconv.Atoi(v); err != nil {
			return fmt.Errorf("setting %s must be a whole number", s.Key)
		}
	case "bool":
		if v != "true" && v != "false" {
			return fmt.Errorf("setting %s must be true or false", s.Key)
		}
	case SettingTypePassword:
		if strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("setting %s cannot contain line breaks", s.Key)
		}
	case "select":
		for _, o := range s.Options {
			if o == v {
				return nil
			}
		}
		return fmt.Errorf("setting %s must be one of %s", s.Key, strings.Join(s.Options, ", "))
	}
	return nil
}

// Registry holds the loaded templates.
type Registry struct {
	mu        sync.RWMutex
	templates map[string]*Template
	userDir   string
}

// NewRegistry loads built-in templates and then any *.json files in userDir,
// which override built-ins with the same id.
func NewRegistry(userDir string) (*Registry, error) {
	r := &Registry{userDir: userDir}
	return r, r.Reload()
}

// Reload re-reads all templates.
func (r *Registry) Reload() error {
	all := map[string]*Template{}
	entries, err := builtinFS.ReadDir("builtin")
	if err != nil {
		return err
	}
	for _, e := range entries {
		data, err := builtinFS.ReadFile("builtin/" + e.Name())
		if err != nil {
			return err
		}
		t, err := Parse(data)
		if err != nil {
			return fmt.Errorf("builtin %s: %w", e.Name(), err)
		}
		t.Source = "builtin"
		all[t.ID] = t
	}
	var loadErrs []string
	if r.userDir != "" {
		files, _ := filepath.Glob(filepath.Join(r.userDir, "*.json"))
		for _, f := range files {
			data, err := os.ReadFile(f)
			if err != nil {
				loadErrs = append(loadErrs, err.Error())
				continue
			}
			t, err := Parse(data)
			if err != nil {
				loadErrs = append(loadErrs, fmt.Sprintf("%s: %v", filepath.Base(f), err))
				continue
			}
			t.Source = f
			all[t.ID] = t
		}
	}
	r.mu.Lock()
	r.templates = all
	r.mu.Unlock()
	if len(loadErrs) > 0 {
		return fmt.Errorf("some templates failed to load: %s", strings.Join(loadErrs, "; "))
	}
	return nil
}

// Parse decodes and validates one template.
func Parse(data []byte) (*Template, error) {
	var t Template
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		return nil, err
	}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	return &t, nil
}

// Get returns a template by id.
func (r *Registry) Get(id string) (*Template, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.templates[id]
	return t, ok
}

// List returns templates usable on this platform, sorted by id.
func (r *Registry) List() []*Template {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []*Template
	for _, t := range r.templates {
		if t.SupportsPlatform() {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

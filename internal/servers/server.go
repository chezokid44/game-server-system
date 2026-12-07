package servers

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/chezokid44/game-server-system/internal/archive"
	"github.com/chezokid44/game-server-system/internal/templates"
)

// Version is the agent version, set by main.
var Version = "dev"

// State of a game server.
type State string

const (
	StateNotInstalled State = "not_installed"
	StateInstalling   State = "installing"
	StateStopped      State = "stopped"
	StateStarting     State = "starting"
	StateRunning      State = "running"
	StateStopping     State = "stopping"
	StateCrashed      State = "crashed"
	StateRestoring    State = "restoring"
)

// Errors returned for invalid operations; the API maps these to HTTP 409.
var (
	ErrBusy         = errors.New("server is busy")
	ErrNotRunning   = errors.New("server is not running")
	ErrRunning      = errors.New("server is running; stop it first")
	ErrNotInstalled = errors.New("server is not installed; install it first")
	// ErrExistingInstall is returned when asked to install over a game
	// folder that was already on the machine.
	ErrExistingInstall = errors.New("this server uses a game that was already installed on the machine; update the game in its own folder instead")
)

// ServerConfig is what the agent persists for each server (server.json).
type ServerConfig struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Template string            `json:"template"`
	Settings map[string]string `json:"settings"`
	Ports    map[string]int    `json:"ports"`
	Vars     map[string]string `json:"vars,omitempty"`
	// InstallDir, when set, is a game folder that was already on the
	// machine. The agent uses it in place of its own files folder and never
	// installs into it, moves it or deletes it.
	InstallDir string `json:"install_dir,omitempty"`
	// Secret is a random per-server password templates can use as
	// {{.Secret}}, e.g. for a game's remote admin console.
	Secret         string     `json:"secret,omitempty"`
	AutoStart      bool       `json:"auto_start"`
	RestartOnCrash bool       `json:"restart_on_crash"`
	Installed      bool       `json:"installed"`
	InstalledAt    *time.Time `json:"installed_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
}

// Server is one managed game server instance.
type Server struct {
	m    *Manager
	dir  string
	logs *logBuffer

	mu        sync.Mutex
	cfg       ServerConfig
	settings  map[string]string // template defaults merged with cfg.Settings
	state     State
	lastError string
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	startedAt time.Time
	exitCode  *int
	stopping  bool
	restarts  []time.Time
	done      chan struct{}
	cancelOp  context.CancelFunc
	pcache    *playerCache
}

// PortInfo describes an allocated port.
type PortInfo struct {
	Name        string `json:"name"`
	Port        int    `json:"port"`
	Protocol    string `json:"protocol"`
	Description string `json:"description,omitempty"`
	Private     bool   `json:"private,omitempty"`
}

// Status is a snapshot of a server for the API.
type Status struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Template     string     `json:"template"`
	TemplateName string     `json:"template_name"`
	State        State      `json:"state"`
	Installed    bool       `json:"installed"`
	InstalledAt  *time.Time `json:"installed_at,omitempty"`
	// InstallDir is set for servers that use an existing game folder.
	InstallDir string            `json:"install_dir,omitempty"`
	Settings   map[string]string `json:"settings"`
	Ports      []PortInfo        `json:"ports"`
	Vars       map[string]string `json:"vars,omitempty"`
	// Secret is a random per-server password templates can use as
	// {{.Secret}}, e.g. for a game's remote admin console.
	Secret         string     `json:"secret,omitempty"`
	AutoStart      bool       `json:"auto_start"`
	RestartOnCrash bool       `json:"restart_on_crash"`
	PID            int        `json:"pid,omitempty"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	UptimeSeconds  int64      `json:"uptime_seconds,omitempty"`
	MemoryBytes    int64      `json:"memory_bytes,omitempty"`
	LastExitCode   *int       `json:"last_exit_code,omitempty"`
	LastError      string     `json:"last_error,omitempty"`
	RecentRestarts int        `json:"recent_restarts"`
	// SecretsSet lists the password settings that have a value. Their
	// values are left out of Settings (shown as ""); read one with
	// Server.SecretSetting (GET /api/v1/servers/{id}/secrets/{key}).
	SecretsSet []string `json:"secrets_set,omitempty"`
	// Players is set while the server is running.
	Players   *Players  `json:"players,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// filesDir is the game's folder: the agent's own files folder, or the
// existing install the server was added from. InstallDir never changes after
// creation, so reading it without the lock is safe.
func (s *Server) filesDir() string {
	if s.cfg.InstallDir != "" {
		return s.cfg.InstallDir
	}
	return filepath.Join(s.dir, "files")
}
func (s *Server) savesDir() string { return filepath.Join(s.dir, "saves") }
func (s *Server) logsDir() string  { return filepath.Join(s.dir, "logs") }

// ID returns the server id.
func (s *Server) ID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.ID
}

func (s *Server) template() (*templates.Template, error) {
	s.mu.Lock()
	id := s.cfg.Template
	s.mu.Unlock()
	t, ok := s.m.reg.Get(id)
	if !ok {
		return nil, fmt.Errorf("template %q is not available", id)
	}
	return t, nil
}

// save writes server.json. Caller holds s.mu.
func (s *Server) saveLocked() error {
	data, err := json.MarshalIndent(s.cfg, "", "  ")
	if err != nil {
		return err
	}
	// server.json holds the admin secret and password settings.
	return writePrivateFile(filepath.Join(s.dir, "server.json"), data)
}

func (s *Server) setVar(k, v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.Vars == nil {
		s.cfg.Vars = map[string]string{}
	}
	s.cfg.Vars[k] = v
	_ = s.saveLocked()
}

func (s *Server) agentLog(format string, args ...any) {
	s.logs.add("agent", fmt.Sprintf(format, args...))
}

// Status returns a snapshot.
func (s *Server) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{
		ID:             s.cfg.ID,
		Name:           s.cfg.Name,
		Template:       s.cfg.Template,
		State:          s.state,
		Installed:      s.cfg.Installed,
		InstalledAt:    s.cfg.InstalledAt,
		InstallDir:     s.cfg.InstallDir,
		Settings:       copyMap(s.settings),
		Vars:           copyMap(s.cfg.Vars),
		AutoStart:      s.cfg.AutoStart,
		RestartOnCrash: s.cfg.RestartOnCrash,
		LastExitCode:   s.exitCode,
		LastError:      s.lastError,
		RecentRestarts: len(s.recentRestartsLocked()),
		CreatedAt:      s.cfg.CreatedAt,
	}
	if t, ok := s.m.reg.Get(s.cfg.Template); ok {
		st.TemplateName = t.Name
		for _, def := range t.Settings {
			if !def.IsSecret() {
				continue
			}
			if st.Settings[def.Key] != "" {
				st.SecretsSet = append(st.SecretsSet, def.Key)
			}
			st.Settings[def.Key] = ""
		}
		for _, p := range t.Ports {
			proto := p.Protocol
			if proto == "" {
				proto = "tcp"
			}
			st.Ports = append(st.Ports, PortInfo{Name: p.Name, Port: s.cfg.Ports[p.Name], Protocol: proto, Description: p.Description, Private: p.Private})
		}
		st.Players = s.playersLocked(t)
	}
	if s.cmd != nil && s.cmd.Process != nil && (s.state == StateStarting || s.state == StateRunning || s.state == StateStopping) {
		st.PID = s.cmd.Process.Pid
		started := s.startedAt
		st.StartedAt = &started
		st.UptimeSeconds = int64(time.Since(s.startedAt).Seconds())
		st.MemoryBytes = processMemory(st.PID)
	}
	return st
}

// ErrNotSecret is returned when SecretSetting is asked for a setting that is
// not a password setting.
var ErrNotSecret = errors.New("not a password setting")

// SecretSetting returns the value of a password setting. Status leaves these
// values out so they only travel when an admin asks to see one.
func (s *Server) SecretSetting(key string) (string, error) {
	t, err := s.template()
	if err != nil {
		return "", err
	}
	def, ok := t.Setting(key)
	if !ok {
		return "", ErrNotFound
	}
	if !def.IsSecret() {
		return "", ErrNotSecret
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings[key], nil
}

func copyMap[V any](m map[string]V) map[string]V {
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (s *Server) recentRestartsLocked() []time.Time {
	var out []time.Time
	for _, t := range s.restarts {
		if time.Since(t) < 10*time.Minute {
			out = append(out, t)
		}
	}
	return out
}

func (s *Server) isActiveLocked() bool {
	switch s.state {
	case StateStarting, StateRunning, StateStopping:
		return true
	}
	return false
}

func (s *Server) idleStateLocked() State {
	if s.cfg.Installed {
		return StateStopped
	}
	return StateNotInstalled
}

// Install runs the template's install steps in the background. It also
// updates an existing install (e.g. after changing the version setting).
func (s *Server) Install() error {
	t, err := s.template()
	if err != nil {
		return err
	}
	if s.cfg.InstallDir != "" {
		return ErrExistingInstall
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
	ctx, cancel := context.WithCancel(s.m.ctx)
	s.cancelOp = cancel
	s.state = StateInstalling
	s.lastError = ""
	s.mu.Unlock()

	go func() {
		defer cancel()
		if err := s.openLogFile("install.log"); err != nil {
			s.agentLog("cannot open install log: %v", err)
		}
		s.agentLog("installing %s", t.Name)
		in := &installer{s: s, m: s.m, ctx: ctx, logf: s.agentLog, client: s.m.httpClient}
		err := in.run(t)
		s.mu.Lock()
		s.cancelOp = nil
		if err != nil {
			s.lastError = "install failed: " + err.Error()
			s.state = s.idleStateLocked()
			s.mu.Unlock()
			s.agentLog("install failed: %v", err)
			return
		}
		now := time.Now().UTC()
		s.cfg.Installed = true
		s.cfg.InstalledAt = &now
		s.state = StateStopped
		_ = s.saveLocked()
		s.mu.Unlock()
		s.agentLog("install finished")
	}()
	return nil
}

// Cancel aborts a running install.
func (s *Server) Cancel() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != StateInstalling || s.cancelOp == nil {
		return fmt.Errorf("nothing to cancel")
	}
	s.cancelOp()
	return nil
}

func (s *Server) openLogFile(name string) error {
	if err := os.MkdirAll(s.logsDir(), 0o755); err != nil {
		return err
	}
	p := filepath.Join(s.logsDir(), name)
	if _, err := os.Stat(p); err == nil {
		_ = os.Rename(p, p+".1")
	}
	f, err := os.Create(p)
	if err != nil {
		return err
	}
	s.logs.setFile(f)
	return nil
}

// applyFiles writes the template's config files.
func (s *Server) applyFiles(t *templates.Template, rc renderContext) error {
	for _, f := range t.Files {
		ok, err := renderWhen(f.When, rc)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		rel, err := render(f.Path, rc)
		if err != nil {
			return err
		}
		target, err := archive.SafeJoin(s.filesDir(), rel)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		switch f.Format {
		case "", "text":
			if !f.Overwrite {
				if _, err := os.Stat(target); err == nil {
					continue
				}
			}
			content, err := render(f.Content, rc)
			if err != nil {
				return err
			}
			if err := writeConfig(target, []byte(content), f.Private); err != nil {
				return err
			}
		case "properties", "ini":
			values := map[string]string{}
			for k, v := range f.Values {
				rv, err := render(v, rc)
				if err != nil {
					return err
				}
				values[k] = rv
			}
			merge := mergeProperties
			if f.Format == "ini" {
				merge = mergeINI
			}
			if err := merge(target, values, f.Private); err != nil {
				return err
			}
		}
	}
	return nil
}

func resolveCommand(name, dir string) (string, error) {
	if filepath.IsAbs(name) {
		return name, nil
	}
	if strings.ContainsAny(name, `/\`) {
		return filepath.Join(dir, filepath.FromSlash(name)), nil
	}
	// A program in the game folder itself (e.g. "valheim_server.x86_64" in
	// an existing install) wins over one of the same name on PATH.
	if st, err := os.Stat(filepath.Join(dir, name)); err == nil && st.Mode().IsRegular() {
		return filepath.Join(dir, name), nil
	}
	return exec.LookPath(name)
}

// Start launches the server process.
func (s *Server) Start() error {
	t, err := s.template()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.startLocked(t)
}

func (s *Server) startLocked(t *templates.Template) error {
	switch s.state {
	case StateStarting, StateRunning, StateStopping:
		return fmt.Errorf("server is already %s", s.state)
	case StateInstalling, StateRestoring:
		return ErrBusy
	}
	if !s.cfg.Installed {
		return ErrNotInstalled
	}
	for _, r := range t.Requires {
		if s.settings[r.Setting] != r.Equals {
			return errors.New(r.Message)
		}
	}
	rc := newRenderContext(s)
	if err := s.applyFiles(t, rc); err != nil {
		return fmt.Errorf("writing config files: %w", err)
	}
	cmdName, err := render(t.Start.Command, rc)
	if err != nil {
		return err
	}
	if strings.TrimSpace(cmdName) == "" {
		return fmt.Errorf("no program to run: set it in the server's settings")
	}
	bin, err := resolveCommand(strings.TrimSpace(cmdName), s.filesDir())
	if err != nil {
		return fmt.Errorf("start command: %w", err)
	}
	var args []string
	for _, a := range t.Start.Args {
		v, err := render(a, rc)
		if err != nil {
			return err
		}
		if v != "" {
			args = append(args, v)
		}
	}
	if t.Start.ArgsLine != "" {
		line, err := render(t.Start.ArgsLine, rc)
		if err != nil {
			return err
		}
		// The line usually comes from a setting; let it use {{.Ports.game}}
		// and the other variables too.
		if line, err = render(line, rc); err != nil {
			return fmt.Errorf("arguments: %w", err)
		}
		extra, err := splitArgs(line)
		if err != nil {
			return fmt.Errorf("arguments: %w", err)
		}
		args = append(args, extra...)
	}
	workDir := s.filesDir()
	if t.Start.WorkDir != "" {
		wd, err := render(t.Start.WorkDir, rc)
		if err != nil {
			return err
		}
		if workDir, err = archive.SafeJoin(s.filesDir(), wd); err != nil {
			return err
		}
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = workDir
	cmd.Env = os.Environ()
	for k, v := range t.Start.Env {
		rv, err := render(v, rc)
		if err != nil {
			return err
		}
		cmd.Env = append(cmd.Env, k+"="+rv)
	}
	setProcAttrs(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := s.openLogFile("console.log"); err != nil {
		s.agentLog("cannot open console log: %v", err)
	}
	s.agentLog("starting: %s %s", bin, strings.Join(args, " "))
	if err := cmd.Start(); err != nil {
		s.lastError = err.Error()
		s.agentLog("start failed: %v", err)
		return fmt.Errorf("start failed: %w", err)
	}
	var ready *regexp.Regexp
	if t.ReadyPattern != "" {
		ready = regexp.MustCompile(t.ReadyPattern)
		s.state = StateStarting
	} else {
		s.state = StateRunning
	}
	s.cmd = cmd
	s.stdin = stdin
	s.startedAt = time.Now()
	s.exitCode = nil
	s.stopping = false
	s.lastError = ""
	done := make(chan struct{})
	s.done = done

	var wg sync.WaitGroup
	wg.Add(2)
	onLine := func(stream string) func(string) {
		return func(line string) {
			s.logs.add(stream, line)
			if ready != nil && ready.MatchString(line) {
				s.mu.Lock()
				if s.state == StateStarting && s.cmd == cmd {
					s.state = StateRunning
					s.mu.Unlock()
					s.agentLog("server is ready")
					return
				}
				s.mu.Unlock()
			}
		}
	}
	go func() { defer wg.Done(); scanLines(stdout, onLine("stdout")) }()
	go func() { defer wg.Done(); scanLines(stderr, onLine("stderr")) }()
	go func() {
		wg.Wait()
		err := cmd.Wait()
		s.onExit(cmd, err, t)
		close(done)
	}()
	return nil
}

func (s *Server) onExit(cmd *exec.Cmd, err error, t *templates.Template) {
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	s.mu.Lock()
	if s.cmd != cmd {
		s.mu.Unlock()
		return
	}
	s.exitCode = &code
	s.cmd = nil
	s.stdin = nil
	wasStopping := s.stopping
	if wasStopping {
		s.state = StateStopped
		s.mu.Unlock()
		s.agentLog("server stopped (exit code %d)", code)
		return
	}
	s.state = StateCrashed
	s.lastError = fmt.Sprintf("server exited unexpectedly with code %d", code)
	restart := s.cfg.RestartOnCrash && len(s.recentRestartsLocked()) < 3 && s.m.ctx.Err() == nil
	if restart {
		s.restarts = append(s.recentRestartsLocked(), time.Now())
	}
	attempt := len(s.recentRestartsLocked())
	s.mu.Unlock()
	s.agentLog("server exited unexpectedly (exit code %d)", code)
	if !restart {
		if s.cfgRestartOnCrash() {
			s.agentLog("not restarting: crashed 3 times in 10 minutes")
		}
		return
	}
	delay := time.Duration(attempt*5) * time.Second
	s.agentLog("restarting in %s (attempt %d of 3)", delay, attempt)
	go func() {
		select {
		case <-time.After(delay):
		case <-s.m.ctx.Done():
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.state != StateCrashed {
			return // admin did something in the meantime
		}
		if err := s.startLocked(t); err != nil {
			s.lastError = "restart failed: " + err.Error()
			s.logs.add("agent", s.lastError)
		}
	}()
}

func (s *Server) cfgRestartOnCrash() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.RestartOnCrash
}

// Stop asks the server to shut down gracefully, killing it if it does not
// exit within the template's timeout. It blocks until the process is gone.
func (s *Server) Stop() error {
	t, err := s.template()
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.state == StateCrashed {
		s.state = s.idleStateLocked() // acknowledge the crash
		s.mu.Unlock()
		return nil
	}
	if s.state != StateStarting && s.state != StateRunning && s.state != StateStopping {
		s.mu.Unlock()
		return ErrNotRunning
	}
	cmd, stdin, done := s.cmd, s.stdin, s.done
	alreadyStopping := s.state == StateStopping
	s.stopping = true
	s.state = StateStopping
	s.mu.Unlock()

	if !alreadyStopping {
		stopCmd, err := render(t.Stop.Command, s.renderCtx())
		if err != nil {
			s.agentLog("stop command: %v", err)
			stopCmd = ""
		}
		stopCmd = strings.TrimSpace(stopCmd)
		if stopCmd != "" && stdin != nil {
			s.agentLog("sending stop command: %s", stopCmd)
			s.logs.add("stdin", stopCmd)
			if err := s.writeConsole(t, stdin, stopCmd); err != nil {
				s.agentLog("could not send stop command: %v", err)
				_ = interruptProcess(cmd.Process)
			}
		} else {
			s.agentLog("sending interrupt")
			_ = interruptProcess(cmd.Process)
		}
	}
	timeout := time.Duration(t.Stop.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	select {
	case <-done:
		return nil
	case <-time.After(timeout):
	}
	s.agentLog("server did not stop within %s; killing it", timeout)
	_ = killProcess(cmd.Process)
	select {
	case <-done:
		return nil
	case <-time.After(15 * time.Second):
		return fmt.Errorf("server process did not exit after kill")
	}
}

// Kill terminates the server immediately.
func (s *Server) Kill() error {
	s.mu.Lock()
	if !s.isActiveLocked() {
		s.mu.Unlock()
		return ErrNotRunning
	}
	cmd, done := s.cmd, s.done
	s.stopping = true
	s.state = StateStopping
	s.mu.Unlock()
	s.agentLog("killing server")
	if err := killProcess(cmd.Process); err != nil {
		return err
	}
	select {
	case <-done:
		return nil
	case <-time.After(15 * time.Second):
		return fmt.Errorf("server process did not exit after kill")
	}
}

// SendCommand writes a line to the server console.
func (s *Server) SendCommand(line string) error {
	line = strings.TrimRight(line, "\r\n")
	if strings.ContainsAny(line, "\r\n") {
		return fmt.Errorf("command must be a single line")
	}
	t, err := s.template()
	if err != nil {
		return err
	}
	s.mu.Lock()
	stdin := s.stdin
	active := s.state == StateStarting || s.state == StateRunning
	s.mu.Unlock()
	if !active || stdin == nil {
		return ErrNotRunning
	}
	s.logs.add("stdin", line)
	return s.writeConsole(t, stdin, line)
}

// writeConsole delivers a console line: to stdin, or over the game's own
// remote console when the template says stdin does not work (OpenTTD on
// Windows detaches from stdin).
func (s *Server) writeConsole(t *templates.Template, stdin io.Writer, line string) error {
	if c := t.Console; c.Type == "openttd-admin" && (c.OS == "" || c.OS == runtime.GOOS) {
		s.mu.Lock()
		port := s.cfg.Ports[c.Port]
		secret := s.cfg.Secret
		s.mu.Unlock()
		return openttdAdminCommand(port, secret, line, func(text string) { s.logs.add("stdout", text) })
	}
	_, err := io.WriteString(stdin, line+"\n")
	return err
}

// Logs returns recent console lines.
func (s *Server) Logs(n int, after int64) []LogLine { return s.logs.tail(n, after) }

// Subscribe streams new console lines.
func (s *Server) Subscribe() (chan LogLine, func()) { return s.logs.subscribe() }

func scanLines(r io.Reader, fn func(string)) {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			fn(strings.TrimRight(line, "\r\n"))
		}
		if err != nil {
			return
		}
	}
}

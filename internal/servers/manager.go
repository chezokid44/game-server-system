package servers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chezokid44/game-server-system/internal/templates"
)

// ErrNotFound is returned for unknown server or save ids.
var ErrNotFound = errors.New("not found")

// Manager owns every server instance on this host.
type Manager struct {
	dataDir    string
	reg        *templates.Registry
	httpClient *http.Client
	ctx        context.Context
	cancel     context.CancelFunc

	mu      sync.RWMutex
	servers map[string]*Server
}

// NewManager loads existing servers from dataDir/servers.
func NewManager(dataDir string, reg *templates.Registry) (*Manager, error) {
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		dataDir:    dataDir,
		reg:        reg,
		httpClient: &http.Client{Timeout: 0},
		ctx:        ctx,
		cancel:     cancel,
		servers:    map[string]*Server{},
	}
	root := filepath.Join(dataDir, "servers")
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		data, err := os.ReadFile(filepath.Join(dir, "server.json"))
		if err != nil {
			continue
		}
		var cfg ServerConfig
		if err := json.Unmarshal(data, &cfg); err != nil {
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
		s := m.newServer(dir, cfg)
		if t, ok := reg.Get(cfg.Template); ok {
			if resolved, err := t.ResolveSettings(cfg.Settings); err == nil {
				s.settings = resolved
			} else {
				s.lastError = err.Error()
			}
		} else {
			s.lastError = fmt.Sprintf("template %q is not available", cfg.Template)
		}
		m.servers[cfg.ID] = s
	}
	return m, nil
}

// newSecret returns 32 hex characters: OpenTTD truncates passwords longer
// than 32 characters, which breaks admin logins.
func newSecret() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (m *Manager) newServer(dir string, cfg ServerConfig) *Server {
	if cfg.Secret == "" {
		cfg.Secret = newSecret()
	}
	if cfg.Settings == nil {
		cfg.Settings = map[string]string{}
	}
	if cfg.Ports == nil {
		cfg.Ports = map[string]int{}
	}
	s := &Server{m: m, dir: dir, cfg: cfg, logs: newLogBuffer(2000), settings: copyMap(cfg.Settings)}
	s.state = s.idleStateLocked()
	return s
}

// Templates exposes the template registry.
func (m *Manager) Templates() *templates.Registry { return m.reg }

// DataDir returns the agent data directory.
func (m *Manager) DataDir() string { return m.dataDir }

// List returns every server, sorted by name.
func (m *Manager) List() []*Server {
	m.mu.RLock()
	out := make([]*Server, 0, len(m.servers))
	for _, s := range m.servers {
		out = append(out, s)
	}
	m.mu.RUnlock()
	type key struct{ name, id string }
	keys := map[*Server]key{}
	for _, s := range out {
		s.mu.Lock()
		keys[s] = key{s.cfg.Name, s.cfg.ID}
		s.mu.Unlock()
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := keys[out[i]], keys[out[j]]
		if a.name != b.name {
			return a.name < b.name
		}
		return a.id < b.id
	})
	return out
}

// Get returns a server by id.
func (m *Manager) Get(id string) (*Server, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.servers[id]
	if !ok {
		return nil, ErrNotFound
	}
	return s, nil
}

// CreateRequest describes a new server.
type CreateRequest struct {
	Name           string            `json:"name"`
	Template       string            `json:"template"`
	Settings       map[string]string `json:"settings"`
	Ports          map[string]int    `json:"ports"`
	AutoStart      bool              `json:"auto_start"`
	RestartOnCrash *bool             `json:"restart_on_crash"`
	// Install starts the install right away. Ignored with InstallDir.
	Install bool `json:"install"`
	// InstallDir adds a game that is already installed in this folder
	// instead of installing a new copy. See Detect.
	InstallDir string `json:"install_dir,omitempty"`
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func newID(name string) string {
	slug := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(slug) > 24 {
		slug = strings.Trim(slug[:24], "-")
	}
	if slug == "" {
		slug = "server"
	}
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return slug + "-" + hex.EncodeToString(b)
}

// Create adds a server. Ports not given are allocated from the template
// defaults, skipping ports used by other servers or other programs.
func (m *Manager) Create(req CreateRequest) (*Server, error) {
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		return nil, fmt.Errorf("name is required")
	}
	t, ok := m.reg.Get(req.Template)
	if !ok {
		return nil, fmt.Errorf("unknown template %q", req.Template)
	}
	if !t.SupportsPlatform() {
		return nil, fmt.Errorf("template %s does not support %s/%s", t.ID, runtime.GOOS, runtime.GOARCH)
	}
	resolved, err := t.ResolveSettings(req.Settings)
	if err != nil {
		return nil, err
	}
	installDir := ""
	if strings.TrimSpace(req.InstallDir) != "" {
		if installDir, err = m.CleanInstallDir(req.InstallDir); err != nil {
			return nil, err
		}
		if err := checkWritable(installDir); err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if installDir != "" {
		for _, other := range m.servers {
			other.mu.Lock()
			used := other.cfg.InstallDir != "" && samePath(other.cfg.InstallDir, installDir)
			name := other.cfg.Name
			other.mu.Unlock()
			if used {
				return nil, fmt.Errorf("%s is already used by the server %q", installDir, name)
			}
		}
	}
	ports, err := m.allocatePortsLocked(t, req.Ports, "")
	if err != nil {
		return nil, err
	}
	id := newID(req.Name)
	for m.servers[id] != nil {
		id = newID(req.Name)
	}
	restart := true
	if req.RestartOnCrash != nil {
		restart = *req.RestartOnCrash
	}
	settings := req.Settings
	if settings == nil {
		settings = map[string]string{}
	}
	cfg := ServerConfig{
		ID:             id,
		Name:           req.Name,
		Template:       t.ID,
		Settings:       settings,
		Ports:          ports,
		AutoStart:      req.AutoStart,
		RestartOnCrash: restart,
		CreatedAt:      time.Now().UTC(),
	}
	dir := filepath.Join(m.dataDir, "servers", id)
	filesDir := filepath.Join(dir, "files")
	if installDir != "" {
		// The game is already installed: run it where it is.
		now := cfg.CreatedAt
		cfg.InstallDir = installDir
		cfg.Installed = true
		cfg.InstalledAt = &now
		filesDir = dir
		req.Install = false
	}
	if err := os.MkdirAll(filesDir, 0o755); err != nil {
		return nil, err
	}
	s := m.newServer(dir, cfg)
	s.settings = resolved
	s.mu.Lock()
	err = s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	m.servers[id] = s
	if req.Install {
		if err := s.Install(); err != nil {
			return s, err
		}
	}
	return s, nil
}

// UpdateRequest changes a server. Nil fields are left as they are. Settings
// are merged: a key set to null resets it to the template default.
type UpdateRequest struct {
	Name           *string            `json:"name"`
	Settings       map[string]*string `json:"settings"`
	Ports          map[string]int     `json:"ports"`
	AutoStart      *bool              `json:"auto_start"`
	RestartOnCrash *bool              `json:"restart_on_crash"`
}

// Update changes a server's configuration. Changes apply on the next start.
func (m *Manager) Update(id string, req UpdateRequest) (*Server, error) {
	s, err := m.Get(id)
	if err != nil {
		return nil, err
	}
	t, err := s.template()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	newSettings := copyMap(s.cfg.Settings)
	for k, v := range req.Settings {
		if _, ok := t.Setting(k); !ok {
			return nil, fmt.Errorf("unknown setting %q for %s", k, t.ID)
		}
		if v == nil {
			delete(newSettings, k)
			continue
		}
		newSettings[k] = *v
	}
	resolved, err := t.ResolveSettings(newSettings)
	if err != nil {
		return nil, err
	}
	if req.Ports != nil {
		merged := copyMap(s.cfg.Ports)
		for k, v := range req.Ports {
			merged[k] = v
		}
		ports, err := m.allocatePortsLocked(t, merged, id)
		if err != nil {
			return nil, err
		}
		s.cfg.Ports = ports
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			return nil, fmt.Errorf("name cannot be empty")
		}
		s.cfg.Name = name
	}
	if req.AutoStart != nil {
		s.cfg.AutoStart = *req.AutoStart
	}
	if req.RestartOnCrash != nil {
		s.cfg.RestartOnCrash = *req.RestartOnCrash
	}
	s.cfg.Settings = newSettings
	s.settings = resolved
	return s, s.saveLocked()
}

// setSettingLocked sets one setting (used after restoring a save file).
func (s *Server) setSettingLocked(key, value string) error {
	t, ok := s.m.reg.Get(s.cfg.Template)
	if !ok {
		return fmt.Errorf("template %q is not available", s.cfg.Template)
	}
	settings := copyMap(s.cfg.Settings)
	settings[key] = value
	resolved, err := t.ResolveSettings(settings)
	if err != nil {
		return err
	}
	s.cfg.Settings = settings
	s.settings = resolved
	return s.saveLocked()
}

// Delete removes a stopped server with its files, saves and backups. A game
// folder the server was added from (InstallDir) is left alone.
func (m *Manager) Delete(id string) error {
	s, err := m.Get(id)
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
	s.state = StateRestoring // block other operations while deleting
	s.mu.Unlock()
	s.logs.close()
	m.mu.Lock()
	delete(m.servers, id)
	m.mu.Unlock()
	return os.RemoveAll(s.dir)
}

// allocatePortsLocked fills in ports for a template. Requested ports are
// checked against other servers; missing ones start at the template default
// and move up until free. exclude is the id of the server being updated.
func (m *Manager) allocatePortsLocked(t *templates.Template, requested map[string]int, exclude string) (map[string]int, error) {
	used := map[int]string{}
	for id, s := range m.servers {
		if id == exclude {
			continue
		}
		s.mu.Lock()
		for _, p := range s.cfg.Ports {
			used[p] = s.cfg.Name
		}
		s.mu.Unlock()
	}
	out := map[string]int{}
	for k := range requested {
		found := false
		for _, p := range t.Ports {
			if p.Name == k {
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("unknown port %q for %s", k, t.ID)
		}
	}
	for _, p := range t.Ports {
		if want, ok := requested[p.Name]; ok && want != 0 {
			if want < 1 || want > 65535 {
				return nil, fmt.Errorf("port %s: %d is out of range", p.Name, want)
			}
			if other, taken := used[want]; taken {
				return nil, fmt.Errorf("port %d is already used by %s", want, other)
			}
			out[p.Name] = want
			used[want] = "this server"
			continue
		}
		port := p.Default
		for ; port <= 65535; port++ {
			if _, taken := used[port]; taken {
				continue
			}
			if portFree(port, p.Protocol) {
				break
			}
		}
		if port > 65535 {
			return nil, fmt.Errorf("no free port for %s", p.Name)
		}
		out[p.Name] = port
		used[port] = "this server"
	}
	return out, nil
}

func portFree(port int, proto string) bool {
	addr := ":" + strconv.Itoa(port)
	if proto != "udp" {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return false
		}
		l.Close()
	}
	if proto == "udp" || proto == "both" {
		c, err := net.ListenPacket("udp", addr)
		if err != nil {
			return false
		}
		c.Close()
	}
	return true
}

// AutoStart starts every installed server marked auto_start.
func (m *Manager) AutoStart() {
	for _, s := range m.List() {
		s.mu.Lock()
		want := s.cfg.AutoStart && s.cfg.Installed
		s.mu.Unlock()
		if want {
			if err := s.Start(); err != nil {
				s.agentLog("auto start failed: %v", err)
			}
		}
	}
}

// Shutdown stops all running servers in parallel and cancels installs.
func (m *Manager) Shutdown(ctx context.Context) {
	m.cancel()
	var wg sync.WaitGroup
	for _, s := range m.List() {
		s.mu.Lock()
		active := s.isActiveLocked()
		s.mu.Unlock()
		if !active {
			continue
		}
		wg.Add(1)
		go func(s *Server) {
			defer wg.Done()
			if err := s.Stop(); err != nil && !errors.Is(err, ErrNotRunning) {
				s.agentLog("stop on shutdown: %v", err)
			}
		}(s)
	}
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-ctx.Done():
	}
	for _, s := range m.List() {
		s.logs.close()
	}
}

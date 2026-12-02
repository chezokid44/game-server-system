// Package config loads and saves the agent configuration (agent.json in the
// data directory) and manages API tokens.
package config

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// DefaultListen keeps the API on this machine until the admin opens it up.
const DefaultListen = "127.0.0.1:8650"

// Token is an API token. Only its SHA-256 hash is stored.
type Token struct {
	Name      string    `json:"name"`
	Hash      string    `json:"hash"`
	CreatedAt time.Time `json:"created_at"`
}

// Config is the agent configuration file.
type Config struct {
	// Listen is the API address, e.g. "127.0.0.1:8650" or "0.0.0.0:8650".
	Listen string `json:"listen"`
	// TLSCert and TLSKey enable HTTPS when both are set.
	TLSCert string `json:"tls_cert,omitempty"`
	TLSKey  string `json:"tls_key,omitempty"`
	// AllowedOrigins lists browser origins allowed to call the API (CORS),
	// e.g. the web panel's URL. "*" allows any origin.
	AllowedOrigins []string `json:"allowed_origins,omitempty"`
	// MaxUploadMB limits save uploads.
	MaxUploadMB int `json:"max_upload_mb"`
	// DisablePanel turns off the web panel that "gsagent serve" otherwise
	// serves on the same address as the API.
	DisablePanel bool `json:"disable_panel,omitempty"`
	// Network is how players and admins reach this machine from outside.
	Network Network `json:"network"`
	Tokens  []Token `json:"tokens"`
}

// Network modes.
const (
	NetworkLocal     = ""          // local network only, or ports opened by hand
	NetworkTailscale = "tailscale" // players and admins join the tailnet
	NetworkNetBird   = "netbird"   // players and admins join the NetBird network
	NetworkRelay     = "relay"     // a VPS relay forwards the game ports
)

// Network holds the private networking settings chosen in the panel.
type Network struct {
	Mode  string        `json:"mode"`
	Relay RelaySettings `json:"relay"`
}

// RelaySettings says how to reach the VPS relay.
type RelaySettings struct {
	// Address is the relay's tunnel address, e.g. "relay.example.com:7835"
	// or its Tailscale/NetBird IP.
	Address string `json:"address,omitempty"`
	// Token is the agent token created on the relay (gsagent relay token create).
	Token string `json:"token,omitempty"`
	// Fingerprint pins the relay's certificate (printed by gsagent relay).
	Fingerprint string `json:"fingerprint,omitempty"`
	// PanelPort, when set, also publishes this agent's web panel and API on
	// the relay over HTTPS on that port.
	PanelPort int `json:"panel_port,omitempty"`
}

// Store guards a Config and its file.
type Store struct {
	mu      sync.RWMutex
	path    string
	cfg     Config
	modTime time.Time
	// ephemeral holds hashes of in-memory tokens (e.g. the built-in web
	// panel's) that are never written to agent.json.
	ephemeral map[string]string
}

// DefaultDataDir returns the platform's default data directory.
func DefaultDataDir() string {
	if runtime.GOOS == "windows" {
		if pd := os.Getenv("ProgramData"); pd != "" {
			return filepath.Join(pd, "GameServerAgent")
		}
		return `C:\ProgramData\GameServerAgent`
	}
	if os.Geteuid() == 0 {
		return "/var/lib/gsagent"
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".local", "share", "gsagent")
	}
	return "gsagent-data"
}

// Load reads dataDir/agent.json, creating it with defaults if missing.
func Load(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dataDir, "agent.json")}
	data, err := os.ReadFile(s.path)
	switch {
	case os.IsNotExist(err):
		s.cfg = Config{Listen: DefaultListen, MaxUploadMB: 4096, Tokens: []Token{}}
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(data, &s.cfg); err != nil {
			return nil, fmt.Errorf("%s: %w", s.path, err)
		}
	}
	if st, err := os.Stat(s.path); err == nil {
		s.modTime = st.ModTime()
	}
	if s.cfg.Listen == "" {
		s.cfg.Listen = DefaultListen
	}
	if s.cfg.MaxUploadMB <= 0 {
		s.cfg.MaxUploadMB = 4096
	}
	return s, nil
}

// Path returns the config file path.
func (s *Store) Path() string { return s.path }

// Get returns a copy of the config.
func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c := s.cfg
	c.Tokens = append([]Token(nil), s.cfg.Tokens...)
	c.AllowedOrigins = append([]string(nil), s.cfg.AllowedOrigins...)
	return c
}

func (s *Store) saveLocked() error {
	data, err := json.MarshalIndent(s.cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	if st, err := os.Stat(s.path); err == nil {
		s.modTime = st.ModTime()
	}
	return nil
}

// refreshTokens re-reads the token list when agent.json changed on disk, so
// tokens created or revoked with the CLI apply without a restart.
func (s *Store) refreshTokens() {
	st, err := os.Stat(s.path)
	if err != nil {
		return
	}
	s.mu.RLock()
	same := st.ModTime().Equal(s.modTime)
	s.mu.RUnlock()
	if same {
		return
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var fresh Config
	if json.Unmarshal(data, &fresh) != nil {
		return
	}
	s.mu.Lock()
	s.cfg.Tokens = fresh.Tokens
	s.modTime = st.ModTime()
	s.mu.Unlock()
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CreateToken makes a new token and returns its secret value. The value is
// shown once; only its hash is saved.
func (s *Store) CreateToken(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("token name is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.cfg.Tokens {
		if t.Name == name {
			return "", fmt.Errorf("a token named %q already exists", name)
		}
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	secret := "gsa_" + base64.RawURLEncoding.EncodeToString(b)
	s.cfg.Tokens = append(s.cfg.Tokens, Token{Name: name, Hash: hashToken(secret), CreatedAt: time.Now().UTC()})
	return secret, s.saveLocked()
}

// EphemeralToken creates a token that lives only in memory until the agent
// stops. The built-in web panel uses one to call this agent.
func (s *Store) EphemeralToken(name string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	secret := "gsa_" + base64.RawURLEncoding.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ephemeral == nil {
		s.ephemeral = map[string]string{}
	}
	s.ephemeral[hashToken(secret)] = name
	return secret, nil
}

// SetNetwork saves new network settings.
func (s *Store) SetNetwork(n Network) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Network = n
	return s.saveLocked()
}

// RevokeToken deletes a token by name.
func (s *Store) RevokeToken(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, t := range s.cfg.Tokens {
		if t.Name == name {
			s.cfg.Tokens = append(s.cfg.Tokens[:i], s.cfg.Tokens[i+1:]...)
			return s.saveLocked()
		}
	}
	return fmt.Errorf("no token named %q", name)
}

// Authenticate returns the token name for a presented secret.
func (s *Store) Authenticate(secret string) (string, bool) {
	if secret == "" {
		return "", false
	}
	s.refreshTokens()
	h := []byte(hashToken(secret))
	s.mu.RLock()
	defer s.mu.RUnlock()
	name, ok := "", false
	for _, t := range s.cfg.Tokens {
		if subtle.ConstantTimeCompare(h, []byte(t.Hash)) == 1 {
			name, ok = t.Name, true
		}
	}
	for hash, n := range s.ephemeral {
		if subtle.ConstantTimeCompare(h, []byte(hash)) == 1 {
			name, ok = n, true
		}
	}
	return name, ok
}

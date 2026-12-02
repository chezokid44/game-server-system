package panel

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultListen is where "gsagent panel" listens when panel.json does not say.
const DefaultListen = "127.0.0.1:8660"

// MinPasswordLength is the shortest password the panel accepts.
const MinPasswordLength = 8

// User is a panel administrator. Only a PBKDF2 hash of the password is kept.
type User struct {
	Username  string    `json:"username"`
	Hash      string    `json:"hash"`
	CreatedAt time.Time `json:"created_at"`
}

// Agent is a gsagent the panel manages. The token is kept so the panel can
// call the agent; panel.json is therefore written readable by its owner only.
type Agent struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	URL         string    `json:"url"`
	Token       string    `json:"token"`
	InsecureTLS bool      `json:"insecure_tls,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// Config is panel.json.
type Config struct {
	// Listen, TLSCert and TLSKey apply to "gsagent panel" only. With
	// "gsagent serve" the panel shares the agent's address.
	Listen  string `json:"listen,omitempty"`
	TLSCert string `json:"tls_cert,omitempty"`
	TLSKey  string `json:"tls_key,omitempty"`
	// SessionHours is how long a sign-in lasts without activity.
	SessionHours int     `json:"session_hours,omitempty"`
	Users        []User  `json:"users"`
	Agents       []Agent `json:"agents"`
}

// Store guards panel.json. Changes made by another process (the
// "gsagent user" commands) are picked up on the next read.
type Store struct {
	mu      sync.RWMutex
	path    string
	cfg     Config
	modTime time.Time
}

// pbkdf2Iterations follows current OWASP advice for PBKDF2-HMAC-SHA256.
// Tests lower it.
var pbkdf2Iterations = 600_000

// LoadStore reads dataDir/panel.json, creating it if missing.
func LoadStore(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dataDir, "panel.json")}
	if _, err := os.Stat(s.path); os.IsNotExist(err) {
		s.cfg = Config{Users: []User{}, Agents: []Agent{}}
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
		return s, nil
	}
	if err := s.reload(); err != nil {
		return nil, err
	}
	return s, nil
}

// Path returns the file path.
func (s *Store) Path() string { return s.path }

func (s *Store) reload() error {
	st, err := os.Stat(s.path)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return err
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return fmt.Errorf("%s: %w", s.path, err)
	}
	if c.Users == nil {
		c.Users = []User{}
	}
	if c.Agents == nil {
		c.Agents = []Agent{}
	}
	s.mu.Lock()
	s.cfg = c
	s.modTime = st.ModTime()
	s.mu.Unlock()
	return nil
}

// refresh re-reads the file when another process changed it.
func (s *Store) refresh() {
	st, err := os.Stat(s.path)
	if err != nil {
		return
	}
	s.mu.RLock()
	same := st.ModTime().Equal(s.modTime)
	s.mu.RUnlock()
	if !same {
		_ = s.reload()
	}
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

// Get returns a copy of the configuration.
func (s *Store) Get() Config {
	s.refresh()
	s.mu.RLock()
	defer s.mu.RUnlock()
	c := s.cfg
	c.Users = append([]User(nil), s.cfg.Users...)
	c.Agents = append([]Agent(nil), s.cfg.Agents...)
	return c
}

// update applies fn to the config under the lock and saves it.
func (s *Store) update(fn func(c *Config) error) error {
	s.refresh()
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.cfg
	old.Users = append([]User(nil), s.cfg.Users...)
	old.Agents = append([]Agent(nil), s.cfg.Agents...)
	if err := fn(&s.cfg); err != nil {
		s.cfg = old
		return err
	}
	if err := s.saveLocked(); err != nil {
		s.cfg = old
		return err
	}
	return nil
}

// ---- users ----

var usernameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]{0,63}$`)

// ErrUserExists is returned when adding a username that is taken.
var ErrUserExists = errors.New("a user with that name already exists")

// ErrNoUser is returned for an unknown username.
var ErrNoUser = errors.New("no such user")

func validPassword(p string) error {
	if len(p) < MinPasswordLength {
		return fmt.Errorf("password must be at least %d characters", MinPasswordLength)
	}
	if len(p) > 256 {
		return errors.New("password is too long")
	}
	return nil
}

// AddUser creates a panel user.
func (s *Store) AddUser(username, password string) error {
	username = strings.TrimSpace(username)
	if !usernameRe.MatchString(username) {
		return errors.New("username may use letters, digits and . _ @ - (up to 64 characters)")
	}
	if err := validPassword(password); err != nil {
		return err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	return s.update(func(c *Config) error {
		for _, u := range c.Users {
			if strings.EqualFold(u.Username, username) {
				return ErrUserExists
			}
		}
		c.Users = append(c.Users, User{Username: username, Hash: hash, CreatedAt: time.Now().UTC()})
		return nil
	})
}

// SetPassword changes a user's password.
func (s *Store) SetPassword(username, password string) error {
	if err := validPassword(password); err != nil {
		return err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	return s.update(func(c *Config) error {
		for i, u := range c.Users {
			if strings.EqualFold(u.Username, username) {
				c.Users[i].Hash = hash
				return nil
			}
		}
		return ErrNoUser
	})
}

// RemoveUser deletes a user. The last user cannot be removed.
func (s *Store) RemoveUser(username string) error {
	return s.update(func(c *Config) error {
		for i, u := range c.Users {
			if strings.EqualFold(u.Username, username) {
				if len(c.Users) == 1 {
					return errors.New("cannot remove the last user")
				}
				c.Users = append(c.Users[:i], c.Users[i+1:]...)
				return nil
			}
		}
		return ErrNoUser
	})
}

// CheckPassword returns the canonical username when the password matches.
func (s *Store) CheckPassword(username, password string) (string, bool) {
	var found *User
	for _, u := range s.Get().Users {
		if strings.EqualFold(u.Username, strings.TrimSpace(username)) {
			u := u
			found = &u
		}
	}
	if found == nil {
		// Spend the same time as a real check so usernames can't be probed.
		_ = verifyPassword(dummyHash(), password)
		return "", false
	}
	if !verifyPassword(found.Hash, password) {
		return "", false
	}
	return found.Username, true
}

// HasUser reports whether username exists.
func (s *Store) HasUser(username string) bool {
	for _, u := range s.Get().Users {
		if strings.EqualFold(u.Username, username) {
			return true
		}
	}
	return false
}

var (
	dummyOnce sync.Once
	dummy     string
)

func dummyHash() string {
	dummyOnce.Do(func() { dummy, _ = hashPassword("not a real password") })
	return dummy
}

func hashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iterations, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdf2Iterations,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

func verifyPassword(stored, password string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1 {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[2])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[3])
	if err1 != nil || err2 != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// ---- agents ----

// LocalAgentID is the built-in agent when the panel runs inside "gsagent serve".
const LocalAgentID = "local"

var agentIDRe = regexp.MustCompile(`[^a-z0-9]+`)

// NormalizeAgentURL checks an agent address and trims trailing slashes and
// a trailing /api/v1. A missing scheme means http.
func NormalizeAgentURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("address is required")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errors.New("address must look like http://192.168.1.20:8650")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("address must start with http:// or https://")
	}
	u.RawQuery, u.Fragment, u.User = "", "", nil
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/api/v1")
	return strings.TrimRight(u.String(), "/"), nil
}

// AddAgent saves a new agent and returns it with its ID.
func (s *Store) AddAgent(a Agent) (Agent, error) {
	a.Name = strings.TrimSpace(a.Name)
	if a.Name == "" {
		return a, errors.New("name is required")
	}
	if strings.TrimSpace(a.Token) == "" {
		return a, errors.New("API token is required")
	}
	a.Token = strings.TrimSpace(a.Token)
	base := strings.Trim(agentIDRe.ReplaceAllString(strings.ToLower(a.Name), "-"), "-")
	if base == "" {
		base = "host"
	}
	if len(base) > 32 {
		base = strings.Trim(base[:32], "-")
	}
	a.CreatedAt = time.Now().UTC()
	err := s.update(func(c *Config) error {
		taken := map[string]bool{LocalAgentID: true}
		for _, x := range c.Agents {
			taken[x.ID] = true
		}
		a.ID = base
		for n := 2; taken[a.ID]; n++ {
			a.ID = fmt.Sprintf("%s-%d", base, n)
		}
		c.Agents = append(c.Agents, a)
		return nil
	})
	return a, err
}

// UpdateAgent replaces the editable fields of an agent. An empty token keeps
// the old one.
func (s *Store) UpdateAgent(id string, name, address, token *string, insecure *bool) (Agent, error) {
	var out Agent
	err := s.update(func(c *Config) error {
		for i := range c.Agents {
			a := &c.Agents[i]
			if a.ID != id {
				continue
			}
			if name != nil {
				if strings.TrimSpace(*name) == "" {
					return errors.New("name is required")
				}
				a.Name = strings.TrimSpace(*name)
			}
			if address != nil {
				u, err := NormalizeAgentURL(*address)
				if err != nil {
					return err
				}
				a.URL = u
			}
			if token != nil && strings.TrimSpace(*token) != "" {
				a.Token = strings.TrimSpace(*token)
			}
			if insecure != nil {
				a.InsecureTLS = *insecure
			}
			out = *a
			return nil
		}
		return ErrNoAgent
	})
	return out, err
}

// ErrNoAgent is returned for an unknown agent ID.
var ErrNoAgent = errors.New("no such host")

// RemoveAgent forgets an agent. Its game servers keep running.
func (s *Store) RemoveAgent(id string) error {
	return s.update(func(c *Config) error {
		for i, a := range c.Agents {
			if a.ID == id {
				c.Agents = append(c.Agents[:i], c.Agents[i+1:]...)
				return nil
			}
		}
		return ErrNoAgent
	})
}

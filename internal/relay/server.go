package relay

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Config is the relay's settings file (relay.json in its data directory).
type Config struct {
	// Listen is the tunnel address agents dial, default ":7835".
	Listen string `json:"listen"`
	// PublicBind is the address forwarded ports listen on; empty means all.
	PublicBind string `json:"public_bind,omitempty"`
	// PublicHost is the name or IP players use to reach this relay. It is
	// shown in the panel. Empty: the address the agent dialled.
	PublicHost string `json:"public_host,omitempty"`
	// AllowPorts limits which ports agents may open, e.g. "1024-65535".
	AllowPorts string `json:"allow_ports"`
	// PanelTLS controls the web panel forward: "" uses tls_cert/tls_key when
	// set and otherwise the relay's self-signed certificate; "off" serves
	// plain HTTP on 127.0.0.1 only, for an HTTPS reverse proxy such as
	// Caddy on the same machine.
	PanelTLS string  `json:"panel_tls,omitempty"`
	TLSCert  string  `json:"tls_cert,omitempty"`
	TLSKey   string  `json:"tls_key,omitempty"`
	Tokens   []Token `json:"tokens"`
}

// Token lets one agent connect. Only its SHA-256 hash is stored.
type Token struct {
	Name      string    `json:"name"`
	Hash      string    `json:"hash"`
	CreatedAt time.Time `json:"created_at"`
}

// ConfigPath is where the relay keeps its settings.
func ConfigPath(dataDir string) string { return filepath.Join(dataDir, "relay.json") }

// LoadConfig reads relay.json, creating it with defaults if missing.
func LoadConfig(dataDir string) (*Config, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	path := ConfigPath(dataDir)
	c := &Config{}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		c.Listen = fmt.Sprintf(":%d", DefaultPort)
		c.AllowPorts = "1024-65535"
		c.Tokens = []Token{}
		if err := SaveConfig(dataDir, c); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(data, c); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	if c.Listen == "" {
		c.Listen = fmt.Sprintf(":%d", DefaultPort)
	}
	if c.AllowPorts == "" {
		c.AllowPorts = "1024-65535"
	}
	if _, err := ParsePorts(c.AllowPorts); err != nil {
		return nil, fmt.Errorf("%s: allow_ports: %w", path, err)
	}
	return c, nil
}

// SaveConfig writes relay.json readable by its owner only.
func SaveConfig(dataDir string, c *Config) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	path := ConfigPath(dataDir)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

func randomID(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// CreateToken adds an agent token to the config and returns its secret.
func (c *Config) CreateToken(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("token name is required")
	}
	for _, t := range c.Tokens {
		if t.Name == name {
			return "", fmt.Errorf("a token named %q already exists", name)
		}
	}
	secret := "gsr_" + randomID(32)
	c.Tokens = append(c.Tokens, Token{Name: name, Hash: hashToken(secret), CreatedAt: time.Now().UTC()})
	return secret, nil
}

// RevokeToken removes a token by name.
func (c *Config) RevokeToken(name string) error {
	for i, t := range c.Tokens {
		if t.Name == name {
			c.Tokens = append(c.Tokens[:i], c.Tokens[i+1:]...)
			return nil
		}
	}
	return fmt.Errorf("no token named %q", name)
}

// CertFingerprint returns the fingerprint of the relay's tunnel
// certificate, creating the certificate if needed.
func CertFingerprint(dataDir string) (string, error) {
	c, err := loadOrCreateCert(filepath.Join(dataDir, "relay-cert.pem"), filepath.Join(dataDir, "relay-key.pem"))
	if err != nil {
		return "", err
	}
	return Fingerprint(c), nil
}

// Server is a running relay.
type Server struct {
	dataDir   string
	cert      tls.Certificate
	panelCert *tls.Certificate
	Logf      func(format string, args ...any)

	mu       sync.Mutex
	cfg      *Config
	listenPt int
	sessions map[string]*session // by session ID
	byToken  map[string]*session
	owners   map[string]*session // forward key -> session
	pending  map[string]*pendingConn
}

type pendingConn struct {
	conn net.Conn
	s    *session
}

// NewServer loads the relay's settings and certificate from dataDir.
func NewServer(dataDir string) (*Server, error) {
	cfg, err := LoadConfig(dataDir)
	if err != nil {
		return nil, err
	}
	cert, err := loadOrCreateCert(filepath.Join(dataDir, "relay-cert.pem"), filepath.Join(dataDir, "relay-key.pem"))
	if err != nil {
		return nil, err
	}
	s := &Server{
		dataDir: dataDir, cert: cert, cfg: cfg, Logf: log.Printf,
		sessions: map[string]*session{}, byToken: map[string]*session{},
		owners: map[string]*session{}, pending: map[string]*pendingConn{},
	}
	if cfg.TLSCert != "" && cfg.TLSKey != "" && cfg.PanelTLS != "off" {
		pc, err := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey)
		if err != nil {
			return nil, fmt.Errorf("panel certificate: %w", err)
		}
		s.panelCert = &pc
	}
	return s, nil
}

// Fingerprint is the tunnel certificate fingerprint agents must pin.
func (s *Server) Fingerprint() string { return Fingerprint(s.cert) }

// Config returns the loaded settings.
func (s *Server) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return *s.cfg
}

// reloadTokens picks up tokens created or revoked with the CLI.
func (s *Server) reloadTokens() {
	data, err := os.ReadFile(ConfigPath(s.dataDir))
	if err != nil {
		return
	}
	var fresh Config
	if json.Unmarshal(data, &fresh) != nil {
		return
	}
	s.mu.Lock()
	s.cfg.Tokens = fresh.Tokens
	s.mu.Unlock()
}

func (s *Server) authenticate(secret string) (string, bool) {
	if secret == "" {
		return "", false
	}
	s.reloadTokens()
	h := []byte(hashToken(secret))
	s.mu.Lock()
	defer s.mu.Unlock()
	name, ok := "", false
	for _, t := range s.cfg.Tokens {
		if subtle.ConstantTimeCompare(h, []byte(t.Hash)) == 1 {
			name, ok = t.Name, true
		}
	}
	return name, ok
}

// ListenAndServe runs the relay until ctx ends.
func (s *Server) ListenAndServe(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return err
	}
	return s.Serve(ctx, ln)
}

// Serve accepts agent connections on ln until ctx ends.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	if _, p, err := net.SplitHostPort(ln.Addr().String()); err == nil {
		s.listenPt, _ = strconv.Atoi(p)
	}
	tl := tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{s.cert}, MinVersion: tls.VersionTLS12})
	go func() {
		<-ctx.Done()
		_ = tl.Close()
		s.mu.Lock()
		all := make([]*session, 0, len(s.sessions))
		for _, ss := range s.sessions {
			all = append(all, ss)
		}
		s.mu.Unlock()
		for _, ss := range all {
			ss.close()
		}
	}()
	var delay time.Duration
	for {
		c, err := tl.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				delay = min(max(delay*2, 5*time.Millisecond), time.Second)
				time.Sleep(delay)
				continue
			}
			return err
		}
		delay = 0
		go s.handle(c)
	}
}

func (s *Server) handle(c net.Conn) {
	lc := newLineConn(c)
	var h hello
	if err := lc.read(&h, helloTimeout); err != nil {
		_ = c.Close()
		return
	}
	switch h.Type {
	case "control":
		s.handleControl(lc, h, c.RemoteAddr().String())
	case "data":
		s.mu.Lock()
		p := s.pending[h.ID]
		if p != nil && p.s.id == h.Session {
			delete(s.pending, h.ID)
		} else {
			p = nil
		}
		s.mu.Unlock()
		if p == nil {
			_ = c.Close()
			return
		}
		pipe(lc.bufferedConn(), p.conn)
	case "udp":
		s.mu.Lock()
		ss := s.sessions[h.Session]
		s.mu.Unlock()
		if ss == nil {
			_ = c.Close()
			return
		}
		ss.serveUDPStream(lc.bufferedConn())
	default:
		_ = c.Close()
	}
}

func (s *Server) handleControl(lc *lineConn, h hello, from string) {
	name, ok := s.authenticate(h.Token)
	if !ok {
		_ = lc.write(helloReply{OK: false, Error: "the relay did not accept this token"})
		_ = lc.c.Close()
		s.Logf("relay: rejected agent from %s: bad token", from)
		return
	}
	ss := &session{
		srv: s, id: randomID(18), token: name, name: h.Name, ctl: lc,
		listeners: map[string]*forwardListener{}, closed: make(chan struct{}),
	}
	s.mu.Lock()
	old := s.byToken[name]
	s.sessions[ss.id] = ss
	s.byToken[name] = ss
	publicHost := s.cfg.PublicHost
	s.mu.Unlock()
	if old != nil {
		old.close()
	}
	if err := lc.write(helloReply{OK: true, Session: ss.id, PublicHost: publicHost}); err != nil {
		ss.close()
		return
	}
	s.Logf("relay: agent %q (token %q) connected from %s", h.Name, name, from)
	go ss.pinger()
loop:
	for {
		var m msg
		if err := lc.read(&m, readTimeout); err != nil {
			break loop
		}
		switch m.Type {
		case "forwards":
			res := ss.applyForwards(m.Forwards)
			if lc.write(msg{Type: "forwards", Results: res}) != nil {
				break loop
			}
		case "ping":
			_ = lc.write(msg{Type: "pong"})
		}
	}
	ss.close()
	s.Logf("relay: agent %q disconnected", h.Name)
}

// session is one connected agent.
type session struct {
	srv   *Server
	id    string
	token string
	name  string
	ctl   *lineConn

	mu        sync.Mutex
	listeners map[string]*forwardListener
	udpConn   net.Conn
	udpMu     sync.Mutex // serialises writes to udpConn
	closed    chan struct{}
	closeOnce sync.Once
}

type forwardListener struct {
	f   Forward
	ln  net.Listener   // tcp and https
	pc  net.PacketConn // udp
	udp *udpTable
}

func (ss *session) pinger() {
	t := time.NewTicker(pingInterval)
	defer t.Stop()
	for {
		select {
		case <-ss.closed:
			return
		case <-t.C:
			if ss.ctl.write(msg{Type: "ping"}) != nil {
				ss.close()
				return
			}
		}
	}
}

func (ss *session) close() {
	ss.closeOnce.Do(func() {
		close(ss.closed)
		_ = ss.ctl.c.Close()
		s := ss.srv
		s.mu.Lock()
		if s.sessions[ss.id] == ss {
			delete(s.sessions, ss.id)
		}
		if s.byToken[ss.token] == ss {
			delete(s.byToken, ss.token)
		}
		for k, o := range s.owners {
			if o == ss {
				delete(s.owners, k)
			}
		}
		for id, p := range s.pending {
			if p.s == ss {
				_ = p.conn.Close()
				delete(s.pending, id)
			}
		}
		s.mu.Unlock()
		ss.mu.Lock()
		for k, fl := range ss.listeners {
			fl.close()
			delete(ss.listeners, k)
		}
		if ss.udpConn != nil {
			_ = ss.udpConn.Close()
		}
		ss.mu.Unlock()
	})
}

func (fl *forwardListener) close() {
	if fl.ln != nil {
		_ = fl.ln.Close()
	}
	if fl.pc != nil {
		_ = fl.pc.Close()
	}
}

// applyForwards makes the open listeners match the requested list.
func (ss *session) applyForwards(list []Forward) []ForwardResult {
	s := ss.srv
	s.mu.Lock()
	cfg := *s.cfg
	s.mu.Unlock()
	ranges, _ := ParsePorts(cfg.AllowPorts)
	want := map[string]Forward{}
	for _, f := range list {
		want[f.key()] = f
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	for k, fl := range ss.listeners {
		if _, ok := want[k]; !ok {
			fl.close()
			delete(ss.listeners, k)
			s.mu.Lock()
			if s.owners[k] == ss {
				delete(s.owners, k)
			}
			s.mu.Unlock()
		}
	}
	var res []ForwardResult
	for _, f := range list {
		r := ForwardResult{Forward: f, OK: true}
		k := f.key()
		if _, ok := ss.listeners[k]; ok {
			res = append(res, r)
			continue
		}
		fail := func(e string) { r.OK, r.Error = false, e; res = append(res, r) }
		switch {
		case f.Proto != ProtoTCP && f.Proto != ProtoUDP && f.Proto != ProtoHTTPS:
			fail("unknown protocol " + f.Proto)
			continue
		case !portAllowed(ranges, f.Port):
			fail(fmt.Sprintf("port %d is not allowed by the relay (allow_ports %s)", f.Port, cfg.AllowPorts))
			continue
		case f.Port == s.listenPt && f.Proto != ProtoUDP:
			fail(fmt.Sprintf("port %d is the relay's own tunnel port", f.Port))
			continue
		}
		s.mu.Lock()
		other := s.owners[k]
		// tcp and https share the TCP port space.
		if other == nil && f.Proto != ProtoUDP {
			alt := Forward{Proto: ProtoTCP, Port: f.Port}
			if f.Proto == ProtoTCP {
				alt.Proto = ProtoHTTPS
			}
			other = s.owners[alt.key()]
		}
		s.mu.Unlock()
		if other != nil && other != ss {
			fail(fmt.Sprintf("port %d/%s is already used by agent %q", f.Port, f.Proto, other.name))
			continue
		}
		fl, err := ss.open(f, cfg)
		if err != nil {
			fail(err.Error())
			continue
		}
		ss.listeners[k] = fl
		s.mu.Lock()
		s.owners[k] = ss
		s.mu.Unlock()
		res = append(res, r)
	}
	return res
}

func (ss *session) open(f Forward, cfg Config) (*forwardListener, error) {
	bind := cfg.PublicBind
	addr := net.JoinHostPort(bind, strconv.Itoa(f.Port))
	fl := &forwardListener{f: f}
	switch f.Proto {
	case ProtoUDP:
		pc, err := net.ListenPacket("udp", addr)
		if err != nil {
			return nil, err
		}
		fl.pc = pc
		fl.udp = &udpTable{byAddr: map[string]uint32{}, byID: map[uint32]*udpClient{}}
		go ss.serveUDPPort(fl)
	case ProtoTCP:
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return nil, err
		}
		fl.ln = ln
		go ss.acceptTCP(fl, false, false)
	case ProtoHTTPS:
		if cfg.PanelTLS == "off" {
			ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(f.Port)))
			if err != nil {
				return nil, err
			}
			fl.ln = ln
			go ss.acceptTCP(fl, false, true)
			break
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return nil, err
		}
		cert := ss.srv.cert
		if ss.srv.panelCert != nil {
			cert = *ss.srv.panelCert
		}
		fl.ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}})
		go ss.acceptTCP(fl, true, false)
	}
	return fl, nil
}

const maxPendingPerSession = 256

func (ss *session) acceptTCP(fl *forwardListener, isTLS, trustHeaders bool) {
	for {
		c, err := fl.ln.Accept()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			return
		}
		go func() {
			if tc, ok := c.(*tls.Conn); ok {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				err := tc.HandshakeContext(ctx)
				cancel()
				if err != nil {
					_ = c.Close()
					return
				}
			}
			s := ss.srv
			id := randomID(18)
			s.mu.Lock()
			n := 0
			for _, p := range s.pending {
				if p.s == ss {
					n++
				}
			}
			if n >= maxPendingPerSession {
				s.mu.Unlock()
				_ = c.Close()
				return
			}
			s.pending[id] = &pendingConn{conn: c, s: ss}
			s.mu.Unlock()
			err := ss.ctl.write(msg{Type: "conn", ID: id, Proto: fl.f.Proto, Port: fl.f.Port,
				Remote: c.RemoteAddr().String(), TLS: isTLS, TrustHeaders: trustHeaders})
			if err != nil {
				ss.close()
			}
			time.AfterFunc(15*time.Second, func() {
				s.mu.Lock()
				p := s.pending[id]
				delete(s.pending, id)
				s.mu.Unlock()
				if p != nil {
					_ = p.conn.Close()
				}
			})
		}()
	}
}

// ---- UDP ----

type udpClient struct {
	addr net.Addr
	last time.Time
}

type udpTable struct {
	mu     sync.Mutex
	next   uint32
	byAddr map[string]uint32
	byID   map[uint32]*udpClient
}

const maxUDPClients = 4096

func (t *udpTable) idFor(a net.Addr) (uint32, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	k := a.String()
	if id, ok := t.byAddr[k]; ok {
		t.byID[id].last = time.Now()
		return id, true
	}
	if len(t.byID) >= maxUDPClients {
		return 0, false
	}
	t.next++
	id := t.next
	t.byAddr[k] = id
	t.byID[id] = &udpClient{addr: a, last: time.Now()}
	return id, true
}

func (t *udpTable) addr(id uint32) net.Addr {
	t.mu.Lock()
	defer t.mu.Unlock()
	if c := t.byID[id]; c != nil {
		c.last = time.Now()
		return c.addr
	}
	return nil
}

func (t *udpTable) expire() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, c := range t.byID {
		if time.Since(c.last) > udpIdle {
			delete(t.byID, id)
			delete(t.byAddr, c.addr.String())
		}
	}
}

func (ss *session) serveUDPPort(fl *forwardListener) {
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				fl.udp.expire()
			}
		}
	}()
	buf := make([]byte, 65535)
	for {
		n, from, err := fl.pc.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			// Windows reports ICMP "port unreachable" from an earlier
			// reply as a read error; the socket is still fine.
			time.Sleep(10 * time.Millisecond)
			continue
		}
		id, ok := fl.udp.idFor(from)
		if !ok {
			continue
		}
		ss.mu.Lock()
		uc := ss.udpConn
		ss.mu.Unlock()
		if uc == nil {
			continue
		}
		if err := writeFrame(uc, &ss.udpMu, fl.f.Port, id, buf[:n]); err != nil {
			_ = uc.Close()
		}
	}
}

// serveUDPStream reads datagrams from the agent and sends them to players.
func (ss *session) serveUDPStream(c net.Conn) {
	ss.mu.Lock()
	select {
	case <-ss.closed:
		ss.mu.Unlock()
		_ = c.Close()
		return
	default:
	}
	if ss.udpConn != nil {
		_ = ss.udpConn.Close()
	}
	ss.udpConn = c
	ss.mu.Unlock()
	defer func() {
		ss.mu.Lock()
		if ss.udpConn == c {
			ss.udpConn = nil
		}
		ss.mu.Unlock()
		_ = c.Close()
	}()
	buf := make([]byte, 65535)
	for {
		port, id, payload, err := readFrame(c, buf)
		if err != nil {
			return
		}
		ss.mu.Lock()
		fl := ss.listeners[Forward{Proto: ProtoUDP, Port: port}.key()]
		ss.mu.Unlock()
		if fl == nil {
			continue
		}
		if a := fl.udp.addr(id); a != nil {
			_, _ = fl.pc.WriteTo(payload, a)
		}
	}
}

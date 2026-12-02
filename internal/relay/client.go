package relay

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// ClientConfig says how an agent reaches its relay.
type ClientConfig struct {
	Address     string // host:port of the relay's tunnel port
	Token       string
	Fingerprint string
	Name        string // shown in the relay's log
	Version     string
}

// Target is one port the agent wants reachable on the relay.
type Target struct {
	Forward
	Local      string `json:"local"` // host:port on this machine (not used for https)
	ServerID   string `json:"server_id,omitempty"`
	ServerName string `json:"server_name,omitempty"`
	PortName   string `json:"port_name,omitempty"`
}

// ForwardStatus is a Target plus whether the relay opened it.
type ForwardStatus struct {
	Target
	OK      bool   `json:"ok"`
	Pending bool   `json:"pending,omitempty"`
	Error   string `json:"error,omitempty"`
}

// Status is the client's state for the API.
type Status struct {
	State          string          `json:"state"` // stopped, connecting, connected, error
	Error          string          `json:"error,omitempty"`
	PublicHost     string          `json:"public_host,omitempty"`
	ConnectedSince *time.Time      `json:"connected_since,omitempty"`
	Forwards       []ForwardStatus `json:"forwards"`
}

// Client keeps an agent connected to its relay and serves forwarded
// connections. Create it with NewClient, then Start and Stop it.
type Client struct {
	cfg     ClientConfig
	targets func() []Target
	http    *tunnelHTTP
	Logf    func(format string, args ...any)
	dialer  func(ctx context.Context, network, addr string) (net.Conn, error)

	mu     sync.Mutex
	status Status
	cancel context.CancelFunc
	done   chan struct{}
}

// NewClient prepares a client. targets is polled for the ports to forward;
// handler serves https forwards (the agent's web panel and API) and may be
// nil.
func NewClient(cfg ClientConfig, targets func() []Target, handler http.Handler) *Client {
	c := &Client{cfg: cfg, targets: targets, Logf: log.Printf, status: Status{State: "stopped", Forwards: []ForwardStatus{}}}
	c.dialer = (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	if handler != nil {
		c.http = newTunnelHTTP(handler)
	}
	return c
}

// Start connects in the background and keeps reconnecting until Stop.
func (c *Client) Start() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel = cancel
	c.done = make(chan struct{})
	c.status = Status{State: "connecting", Forwards: []ForwardStatus{}}
	go c.run(ctx, c.done)
}

// Stop disconnects and waits for the client to finish.
func (c *Client) Stop() {
	c.mu.Lock()
	cancel, done := c.cancel, c.done
	c.cancel = nil
	c.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
	if c.http != nil {
		_ = c.http.srv.Close()
		_ = c.http.ln.Close()
	}
	c.mu.Lock()
	c.status = Status{State: "stopped", Forwards: []ForwardStatus{}}
	c.mu.Unlock()
}

// Status returns a snapshot of the connection state.
func (c *Client) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.status
	st.Forwards = append([]ForwardStatus{}, c.status.Forwards...)
	return st
}

func (c *Client) setStatus(fn func(*Status)) {
	c.mu.Lock()
	fn(&c.status)
	c.mu.Unlock()
}

func (c *Client) run(ctx context.Context, done chan struct{}) {
	defer close(done)
	backoff := 2 * time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := c.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			backoff = 2 * time.Second
		}
		msg := "disconnected"
		if err != nil {
			msg = err.Error()
		}
		c.Logf("relay: %s; retrying in %s", msg, backoff)
		c.setStatus(func(s *Status) {
			s.State, s.Error, s.ConnectedSince = "error", msg, nil
			for i := range s.Forwards {
				s.Forwards[i].OK, s.Forwards[i].Pending = false, true
			}
		})
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, time.Minute)
		c.setStatus(func(s *Status) { s.State = "connecting" })
	}
}

func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	addr := c.cfg.Address
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, fmt.Sprint(DefaultPort))
	}
	raw, err := c.dialer(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	tc := tls.Client(raw, pinnedTLS(c.cfg.Fingerprint))
	hctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := tc.HandshakeContext(hctx); err != nil {
		_ = raw.Close()
		return nil, err
	}
	return tc, nil
}

// relayHost is the host part of the relay address, for player addresses.
func (c *Client) relayHost() string {
	h, _, err := net.SplitHostPort(c.cfg.Address)
	if err != nil {
		return c.cfg.Address
	}
	return h
}

type clientSession struct {
	c       *Client
	ctx     context.Context
	id      string
	ctl     *lineConn
	mu      sync.Mutex
	targets map[string]Target
	udp     *agentUDP
}

func (c *Client) session(parent context.Context) error {
	if c.cfg.Fingerprint == "" {
		return errors.New("the relay's certificate fingerprint is not set")
	}
	conn, err := c.dial(parent)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	go func() { <-ctx.Done(); _ = conn.Close() }()
	ctl := newLineConn(conn)
	if err := ctl.write(hello{Type: "control", Token: c.cfg.Token, Name: c.cfg.Name, Version: c.cfg.Version}); err != nil {
		return err
	}
	var rep helloReply
	if err := ctl.read(&rep, helloTimeout); err != nil {
		return fmt.Errorf("no answer from relay: %w", err)
	}
	if !rep.OK {
		return errors.New(rep.Error)
	}
	public := rep.PublicHost
	if public == "" {
		public = c.relayHost()
	}
	now := time.Now().UTC()
	c.setStatus(func(s *Status) { s.State, s.Error, s.PublicHost, s.ConnectedSince = "connected", "", public, &now })
	c.Logf("relay: connected to %s (players use %s)", c.cfg.Address, public)

	cs := &clientSession{c: c, ctx: ctx, id: rep.Session, ctl: ctl, targets: map[string]Target{}}
	cs.udp = newAgentUDP(cs)
	defer cs.udp.close()
	go cs.udp.run()
	go cs.syncForwards()
	go func() {
		t := time.NewTicker(pingInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if ctl.write(msg{Type: "ping"}) != nil {
					cancel()
					return
				}
			}
		}
	}()
	for {
		var m msg
		if err := ctl.read(&m, readTimeout); err != nil {
			if parent.Err() != nil {
				return nil
			}
			return fmt.Errorf("lost connection to relay: %w", err)
		}
		switch m.Type {
		case "ping":
			_ = ctl.write(msg{Type: "pong"})
		case "forwards":
			cs.applyResults(m.Results)
		case "conn":
			go cs.handleConn(m)
		}
	}
}

func targetsKey(ts []Target) string {
	keys := make([]string, 0, len(ts))
	for _, t := range ts {
		keys = append(keys, t.key()+"="+t.Local)
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

// syncForwards sends the forward list whenever the agent's servers change.
func (cs *clientSession) syncForwards() {
	last := "\x00"
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		ts := cs.c.targets()
		// One target per proto/port.
		seen := map[string]bool{}
		uniq := ts[:0:0]
		for _, t := range ts {
			if !seen[t.key()] {
				seen[t.key()] = true
				uniq = append(uniq, t)
			}
		}
		if k := targetsKey(uniq); k != last {
			last = k
			fw := make([]Forward, 0, len(uniq))
			m := map[string]Target{}
			for _, t := range uniq {
				fw = append(fw, t.Forward)
				m[t.key()] = t
			}
			cs.mu.Lock()
			cs.targets = m
			cs.mu.Unlock()
			cs.c.setStatus(func(s *Status) {
				prev := map[string]ForwardStatus{}
				for _, f := range s.Forwards {
					prev[f.key()] = f
				}
				s.Forwards = make([]ForwardStatus, 0, len(uniq))
				for _, t := range uniq {
					fs := ForwardStatus{Target: t, Pending: true}
					if p, ok := prev[t.key()]; ok && p.OK {
						fs.OK, fs.Pending = true, false
					}
					s.Forwards = append(s.Forwards, fs)
				}
			})
			if cs.ctl.write(msg{Type: "forwards", Forwards: fw}) != nil {
				return
			}
		}
		select {
		case <-cs.ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (cs *clientSession) applyResults(rs []ForwardResult) {
	byKey := map[string]ForwardResult{}
	for _, r := range rs {
		byKey[r.key()] = r
		if !r.OK {
			cs.c.Logf("relay: could not open %s: %s", r.key(), r.Error)
		}
	}
	cs.c.setStatus(func(s *Status) {
		for i, f := range s.Forwards {
			if r, ok := byKey[f.key()]; ok {
				s.Forwards[i].OK, s.Forwards[i].Error, s.Forwards[i].Pending = r.OK, r.Error, false
			}
		}
	})
}

func (cs *clientSession) handleConn(m msg) {
	cs.mu.Lock()
	t, ok := cs.targets[Forward{Proto: m.Proto, Port: m.Port}.key()]
	cs.mu.Unlock()
	conn, err := cs.c.dial(cs.ctx)
	if err != nil {
		return
	}
	lc := newLineConn(conn)
	if err := lc.write(hello{Type: "data", Session: cs.id, ID: m.ID}); err != nil || !ok {
		_ = conn.Close()
		return
	}
	if m.Proto == ProtoHTTPS {
		if cs.c.http == nil {
			_ = conn.Close()
			return
		}
		cs.c.http.serve(&tunnelConn{Conn: conn, remote: m.Remote, tls: m.TLS, trust: m.TrustHeaders})
		return
	}
	local, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(cs.ctx, "tcp", t.Local)
	if err != nil {
		_ = conn.Close()
		return
	}
	pipe(conn, local)
}

// Package network applies the agent's private networking choice: it runs
// the VPS relay client when the admin picks the relay, reports Tailscale
// and NetBird status, and works out the addresses players and admins use.
package network

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chezokid44/game-server-system/internal/config"
	"github.com/chezokid44/game-server-system/internal/privnet"
	"github.com/chezokid44/game-server-system/internal/relay"
	"github.com/chezokid44/game-server-system/internal/servers"
)

// Service owns the relay client and the network settings.
type Service struct {
	store   *config.Store
	mgr     *servers.Manager
	version string
	handler http.Handler
	listen  string

	mu     sync.Mutex
	client *relay.Client

	hosts hostCache
}

// New creates the service. Call SetHandler and then Apply to start it.
func New(store *config.Store, mgr *servers.Manager, version string) *Service {
	return &Service{store: store, mgr: mgr, version: version}
}

// SetHandler sets what the relay serves on the panel port: the agent's API
// and web panel.
func (s *Service) SetHandler(h http.Handler) { s.handler = h }

// SetListen records the address the API actually listens on, when the
// --listen flag overrides agent.json.
func (s *Service) SetListen(addr string) { s.listen = addr }

// Apply starts or stops the relay client to match the saved settings.
func (s *Service) Apply() {
	n := s.store.Get().Network
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil {
		s.client.Stop()
		s.client = nil
	}
	if n.Mode != config.NetworkRelay || n.Relay.Address == "" {
		return
	}
	host, _ := os.Hostname()
	c := relay.NewClient(relay.ClientConfig{
		Address: n.Relay.Address, Token: n.Relay.Token, Fingerprint: n.Relay.Fingerprint,
		Name: host, Version: s.version,
	}, s.targets, s.handler)
	c.Start()
	s.client = c
	log.Printf("network: connecting to VPS relay %s", n.Relay.Address)
}

// Stop disconnects from the relay.
func (s *Service) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil {
		s.client.Stop()
		s.client = nil
	}
}

// targets lists the ports to forward: every player-facing port of every
// server, plus the web panel when a panel port is set.
func (s *Service) targets() []relay.Target {
	var out []relay.Target
	for _, srv := range s.mgr.List() {
		st := srv.Status()
		for _, p := range st.Ports {
			if p.Private || p.Port <= 0 {
				continue
			}
			local := net.JoinHostPort("127.0.0.1", strconv.Itoa(p.Port))
			for _, proto := range protos(p.Protocol) {
				out = append(out, relay.Target{
					Forward: relay.Forward{Proto: proto, Port: p.Port}, Local: local,
					ServerID: st.ID, ServerName: st.Name, PortName: p.Name,
				})
			}
		}
	}
	if pp := s.store.Get().Network.Relay.PanelPort; pp > 0 {
		out = append(out, relay.Target{Forward: relay.Forward{Proto: relay.ProtoHTTPS, Port: pp}, PortName: "web panel"})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		return out[i].Proto < out[j].Proto
	})
	return out
}

func protos(p string) []string {
	switch p {
	case "udp":
		return []string{relay.ProtoUDP}
	case "both":
		return []string{relay.ProtoTCP, relay.ProtoUDP}
	default:
		return []string{relay.ProtoTCP}
	}
}

// RelayStatus is the relay part of Status.
type RelayStatus struct {
	Address     string `json:"address"`
	Fingerprint string `json:"fingerprint"`
	PanelPort   int    `json:"panel_port"`
	TokenSet    bool   `json:"token_set"`
	relay.Status
}

// Address is how players reach one server port.
type Address struct {
	ServerID   string `json:"server_id"`
	ServerName string `json:"server_name"`
	PortName   string `json:"port_name"`
	Protocol   string `json:"protocol"`
	Address    string `json:"address"`
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
}

// Status is the response of GET /api/v1/network.
type Status struct {
	Mode      string         `json:"mode"`
	Relay     RelayStatus    `json:"relay"`
	Tailscale privnet.Status `json:"tailscale"`
	NetBird   privnet.Status `json:"netbird"`
	// Host is the name or IP players use in the chosen mode.
	Host      string    `json:"host,omitempty"`
	PanelURL  string    `json:"panel_url,omitempty"`
	Addresses []Address `json:"addresses"`
	Listen    string    `json:"listen"`
}

// Status probes the private network clients and reports the relay state.
func (s *Service) Status(ctx context.Context) Status {
	cfg := s.store.Get()
	n := cfg.Network
	if s.listen != "" {
		cfg.Listen = s.listen
	}
	st := Status{Mode: n.Mode, Listen: cfg.Listen, Addresses: []Address{}}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); st.Tailscale = privnet.Probe(ctx, "tailscale") }()
	go func() { defer wg.Done(); st.NetBird = privnet.Probe(ctx, "netbird") }()
	st.Relay = RelayStatus{
		Address: n.Relay.Address, Fingerprint: n.Relay.Fingerprint, PanelPort: n.Relay.PanelPort,
		TokenSet: n.Relay.Token != "", Status: relay.Status{State: "stopped", Forwards: []relay.ForwardStatus{}},
	}
	s.mu.Lock()
	if s.client != nil {
		st.Relay.Status = s.client.Status()
	}
	s.mu.Unlock()
	wg.Wait()

	_, listenPort, _ := net.SplitHostPort(cfg.Listen)
	listenHost, _, _ := net.SplitHostPort(cfg.Listen)
	scheme := "http"
	if cfg.TLSCert != "" && cfg.TLSKey != "" {
		scheme = "https"
	}
	direct := func(ps privnet.Status) {
		if !ps.Connected {
			return
		}
		st.Host = ps.DNSName
		if st.Host == "" && len(ps.IPs) > 0 {
			st.Host = ps.IPs[0]
		}
		if listenHost == "0.0.0.0" || listenHost == "::" || listenHost == "" || contains(ps.IPs, listenHost) {
			st.PanelURL = scheme + "://" + net.JoinHostPort(st.Host, listenPort) + "/"
		}
	}
	switch n.Mode {
	case config.NetworkTailscale:
		direct(st.Tailscale)
	case config.NetworkNetBird:
		direct(st.NetBird)
	case config.NetworkRelay:
		st.Host = st.Relay.PublicHost
		if st.Host != "" && n.Relay.PanelPort > 0 {
			for _, f := range st.Relay.Forwards {
				if f.Proto == relay.ProtoHTTPS && f.OK {
					st.PanelURL = "https://" + net.JoinHostPort(st.Host, strconv.Itoa(n.Relay.PanelPort)) + "/"
				}
			}
		}
	}
	if st.Host == "" {
		return st
	}
	for _, srv := range s.mgr.List() {
		st.Addresses = append(st.Addresses, serverAddresses(n.Mode, st.Host, st.Relay.Forwards, srv.Status())...)
	}
	return st
}

// serverAddresses lists how players reach each player-facing port of one
// server at host. In relay mode a port is only OK once the relay forwards it.
func serverAddresses(mode, host string, forwards []relay.ForwardStatus, ss servers.Status) []Address {
	fwd := map[string]relay.ForwardStatus{}
	for _, f := range forwards {
		fwd[fmt.Sprintf("%s/%d", f.Proto, f.Port)] = f
	}
	var out []Address
	for _, p := range ss.Ports {
		if p.Private || p.Port <= 0 {
			continue
		}
		a := Address{ServerID: ss.ID, ServerName: ss.Name, PortName: p.Name, Protocol: p.Protocol,
			Address: net.JoinHostPort(host, strconv.Itoa(p.Port)), OK: true}
		if mode == config.NetworkRelay {
			for _, proto := range protos(p.Protocol) {
				f, ok := fwd[fmt.Sprintf("%s/%d", proto, p.Port)]
				switch {
				case !ok || f.Pending:
					a.OK, a.Error = false, "waiting for the relay"
				case !f.OK:
					a.OK, a.Error = false, f.Error
				}
			}
		}
		out = append(out, a)
	}
	return out
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// Update is the body of PUT /api/v1/network.
type Update struct {
	Mode  string       `json:"mode"`
	Relay *RelayUpdate `json:"relay,omitempty"`
}

// RelayUpdate holds new relay settings.
type RelayUpdate struct {
	Address     string `json:"address"`
	Token       string `json:"token"` // empty keeps the saved token
	Fingerprint string `json:"fingerprint"`
	PanelPort   int    `json:"panel_port"`
}

// Update validates and saves new settings, then applies them.
func (s *Service) Update(u Update) error {
	n := s.store.Get().Network
	switch u.Mode {
	case config.NetworkLocal, config.NetworkTailscale, config.NetworkNetBird, config.NetworkRelay:
	default:
		return fmt.Errorf("unknown mode %q (use \"\", tailscale, netbird or relay)", u.Mode)
	}
	n.Mode = u.Mode
	if u.Relay != nil {
		addr := strings.TrimSpace(u.Relay.Address)
		addr = strings.TrimPrefix(strings.TrimPrefix(addr, "https://"), "http://")
		addr = strings.TrimSuffix(addr, "/")
		if addr != "" {
			if _, _, err := net.SplitHostPort(addr); err != nil {
				addr = net.JoinHostPort(addr, strconv.Itoa(relay.DefaultPort))
			}
		}
		n.Relay.Address = addr
		if t := strings.TrimSpace(u.Relay.Token); t != "" {
			n.Relay.Token = t
		}
		fp := relay.NormalizeFingerprint(u.Relay.Fingerprint)
		if fp != "" && len(fp) != 64 {
			return errors.New("the fingerprint should be 64 hexadecimal characters, as printed by gsagent relay")
		}
		n.Relay.Fingerprint = fp
		if u.Relay.PanelPort < 0 || u.Relay.PanelPort > 65535 {
			return errors.New("panel port must be between 1 and 65535, or 0 to not publish the panel")
		}
		n.Relay.PanelPort = u.Relay.PanelPort
	}
	if n.Mode == config.NetworkRelay {
		switch {
		case n.Relay.Address == "":
			return errors.New("enter the relay's address")
		case n.Relay.Token == "":
			return errors.New("enter the token created on the relay")
		case n.Relay.Fingerprint == "":
			return errors.New("enter the relay's certificate fingerprint")
		}
	}
	if err := s.store.SetNetwork(n); err != nil {
		return err
	}
	s.Apply()
	s.invalidateHosts()
	return nil
}

// Up connects Tailscale or NetBird on this machine.
func (s *Service) Up(ctx context.Context, provider string, o privnet.UpOptions) (privnet.UpResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	defer s.invalidateHosts()
	return privnet.Up(ctx, provider, o)
}

// Down disconnects Tailscale or NetBird on this machine.
func (s *Service) Down(ctx context.Context, provider string) error {
	defer s.invalidateHosts()
	return privnet.Down(ctx, provider)
}

package network

import (
	"context"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/chezokid44/game-server-system/internal/config"
	"github.com/chezokid44/game-server-system/internal/privnet"
	"github.com/chezokid44/game-server-system/internal/servers"
)

// ConnectAddress is one way players can reach a server's port.
type ConnectAddress struct {
	// Kind is "tailscale", "netbird", "relay" (the private network or VPS
	// relay chosen on the Network page) or "lan" (this machine's address on
	// the home network).
	Kind     string `json:"kind"`
	Label    string `json:"label"`
	PortName string `json:"port_name"`
	Protocol string `json:"protocol"`
	Address  string `json:"address"`
	OK       bool   `json:"ok"`
	Error    string `json:"error,omitempty"`
}

var kindLabels = map[string]string{
	config.NetworkTailscale: "Tailscale",
	config.NetworkNetBird:   "NetBird",
	config.NetworkRelay:     "VPS relay",
	"lan":                   "Local network",
}

// hostCache keeps slow lookups (the Tailscale/NetBird CLI, network
// interfaces) out of every server list request.
type hostCache struct {
	mu        sync.Mutex
	mode      string
	probe     privnet.Status
	probedAt  time.Time
	probing   bool
	lan       string
	lanAt     time.Time
	lanLookup func() string
}

const (
	probeTTL = 30 * time.Second
	lanTTL   = 60 * time.Second
)

func (s *Service) invalidateHosts() {
	s.hosts.mu.Lock()
	s.hosts.probedAt = time.Time{}
	s.hosts.mode = ""
	s.hosts.mu.Unlock()
}

// privateHost returns the Tailscale or NetBird name players use, from a
// cached probe. The first call for a mode waits for the probe; later ones
// refresh it in the background.
func (s *Service) privateHost(ctx context.Context, mode string) (string, string) {
	c := &s.hosts
	c.mu.Lock()
	if c.mode != mode || c.probedAt.IsZero() {
		c.mu.Unlock()
		ps := privnet.Probe(ctx, mode)
		c.mu.Lock()
		c.mode, c.probe, c.probedAt = mode, ps, time.Now()
	} else if time.Since(c.probedAt) > probeTTL && !c.probing {
		c.probing = true
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			ps := privnet.Probe(ctx, mode)
			c.mu.Lock()
			if c.mode == mode {
				c.probe, c.probedAt = ps, time.Now()
			}
			c.probing = false
			c.mu.Unlock()
		}()
	}
	ps := c.probe
	c.mu.Unlock()
	if !ps.Connected {
		switch {
		case !ps.Installed:
			return "", kindLabels[mode] + " is not installed on this machine"
		case ps.Error != "":
			return "", ps.Error
		default:
			return "", kindLabels[mode] + " is not connected"
		}
	}
	host := ps.DNSName
	if host == "" && len(ps.IPs) > 0 {
		host = ps.IPs[0]
	}
	return host, ""
}

// lanHost returns this machine's address on its local network.
func (s *Service) lanHost() string {
	c := &s.hosts
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lanAt.IsZero() || time.Since(c.lanAt) > lanTTL {
		lookup := c.lanLookup
		if lookup == nil {
			lookup = detectLANIP
		}
		c.lan, c.lanAt = lookup(), time.Now()
	}
	return c.lan
}

// ServerAddresses lists the addresses players use for a server's
// player-facing ports: first the private network or VPS relay chosen on the
// Network page, then the local network address.
func (s *Service) ServerAddresses(ctx context.Context, ss servers.Status) []ConnectAddress {
	out := []ConnectAddress{}
	add := func(kind, errMsg string, addrs []Address) {
		for _, a := range addrs {
			ca := ConnectAddress{Kind: kind, Label: kindLabels[kind], PortName: a.PortName, Protocol: a.Protocol,
				Address: a.Address, OK: a.OK, Error: a.Error}
			if errMsg != "" {
				// No host yet: list the port anyway so the panel can say
				// what is wrong.
				ca.Address, ca.OK, ca.Error = "", false, errMsg
			}
			out = append(out, ca)
		}
	}
	mode := s.store.Get().Network.Mode
	switch mode {
	case config.NetworkTailscale, config.NetworkNetBird:
		if host, errMsg := s.privateHost(ctx, mode); host == "" {
			add(mode, errMsg, serverAddresses(mode, "", nil, ss))
		} else {
			add(mode, "", serverAddresses(mode, host, nil, ss))
		}
	case config.NetworkRelay:
		s.mu.Lock()
		client := s.client
		s.mu.Unlock()
		if client != nil {
			rs := client.Status()
			if rs.PublicHost != "" {
				add(mode, "", serverAddresses(mode, rs.PublicHost, rs.Forwards, ss))
			} else {
				msg := rs.Error
				if msg == "" {
					msg = "waiting for the relay"
				}
				add(mode, msg, serverAddresses(mode, "", nil, ss))
			}
		}
	}
	if lan := s.lanHost(); lan != "" {
		add("lan", "", serverAddresses("", lan, nil, ss))
	}
	return out
}

// skipInterface matches virtual adapters whose addresses players on the
// home network cannot use.
func skipInterface(name string) bool {
	n := strings.ToLower(name)
	for _, p := range []string{"docker", "br-", "veth", "virbr", "vmnet", "vboxnet", "lxc", "lxd", "cni", "flannel",
		"tailscale", "wt", "utun", "zt", "netbird", "vethernet", "virtualbox", "vmware", "hyper-v", "wsl", "loopback"} {
		if strings.HasPrefix(n, p) || strings.Contains(n, " "+p) || strings.Contains(n, "("+p) {
			return true
		}
	}
	return false
}

// cgnat is the range Tailscale and NetBird give out; those addresses are
// reported as the private network, not the local one.
var cgnat = &net.IPNet{IP: net.IPv4(100, 64, 0, 0).To4(), Mask: net.CIDRMask(10, 32)}

// detectLANIP finds this machine's IPv4 address on its local network (or
// its public address on a machine without one, such as a VPS). The address
// the OS would use for internet traffic wins; otherwise private addresses on
// physical-looking adapters come first.
func detectLANIP() string {
	var candidates []net.IP
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || skipInterface(ifc.Name) {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if ip4 := ipn.IP.To4(); ip4 != nil && ip4.IsGlobalUnicast() && !cgnat.Contains(ip4) {
				candidates = append(candidates, ip4)
			}
		}
	}
	if len(candidates) == 0 {
		return ""
	}
	// No packet is sent: connecting a UDP socket only picks the route.
	if c, err := net.Dial("udp4", "192.0.2.1:9"); err == nil {
		local := c.LocalAddr().(*net.UDPAddr).IP
		c.Close()
		for _, ip := range candidates {
			if ip.Equal(local) {
				return ip.String()
			}
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool { return lanRank(candidates[i]) < lanRank(candidates[j]) })
	return candidates[0].String()
}

// lanRank prefers the ranges home routers use.
func lanRank(ip net.IP) int {
	switch {
	case ip[0] == 192 && ip[1] == 168:
		return 0
	case ip[0] == 10:
		return 1
	case ip.IsPrivate():
		return 2
	default:
		return 3
	}
}

package relay

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// freePort returns a port that is free for proto on 127.0.0.1. Windows
// reserves different port ranges per protocol, so TCP and UDP are picked
// separately.
func freePort(t *testing.T, proto string) int {
	t.Helper()
	if proto == "udp" {
		u, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer u.Close()
		return u.LocalAddr().(*net.UDPAddr).Port
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

type harness struct {
	srv    *Server
	addr   string
	token  string
	cancel context.CancelFunc
}

func startRelay(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.PublicBind = "127.0.0.1"
	tok, err := cfg.CreateToken("home")
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv.Logf = t.Logf
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go srv.Serve(ctx, ln)
	t.Cleanup(cancel)
	return &harness{srv: srv, addr: ln.Addr().String(), token: tok, cancel: cancel}
}

func waitFor(t *testing.T, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestRelayForwardsTCPUDPAndPanel(t *testing.T) {
	h := startRelay(t)

	// Local "game": TCP and UDP echo servers.
	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcpLn.Close()
	go func() {
		for {
			c, err := tcpLn.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()
	udpLocal, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udpLocal.Close()
	seen := make(chan string, 10)
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := udpLocal.ReadFrom(buf)
			if err != nil {
				return
			}
			seen <- from.String()
			udpLocal.WriteTo(append([]byte("echo:"), buf[:n]...), from)
		}
	}()

	pubTCP, pubUDP, pubPanel := freePort(t, "tcp"), freePort(t, "udp"), freePort(t, "tcp")
	targets := []Target{
		{Forward: Forward{Proto: ProtoTCP, Port: pubTCP}, Local: tcpLn.Addr().String()},
		{Forward: Forward{Proto: ProtoUDP, Port: pubUDP}, Local: udpLocal.LocalAddr().String()},
		{Forward: Forward{Proto: ProtoHTTPS, Port: pubPanel}},
	}
	var mu sync.Mutex
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "proto=%s remote=%s", r.Header.Get("X-Forwarded-Proto"), r.RemoteAddr)
	})
	c := NewClient(ClientConfig{Address: h.addr, Token: h.token, Fingerprint: FormatFingerprint(h.srv.Fingerprint()), Name: "test"},
		func() []Target { mu.Lock(); defer mu.Unlock(); return targets }, handler)
	c.Logf = t.Logf
	c.Start()
	defer c.Stop()
	waitFor(t, "forwards", func() bool {
		st := c.Status()
		if st.State != "connected" || len(st.Forwards) != 3 {
			return false
		}
		for _, f := range st.Forwards {
			if !f.OK {
				return false
			}
		}
		return true
	})
	if st := c.Status(); st.PublicHost != "127.0.0.1" {
		t.Errorf("public host = %q", st.PublicHost)
	}

	// TCP through the relay.
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", pubTCP))
	if err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(conn, "hello\n")
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || line != "hello\n" {
		t.Fatalf("tcp echo: %q %v", line, err)
	}
	conn.Close()

	// UDP through the relay, from two players.
	for i, msg := range []string{"p1", "p2"} {
		u, err := net.Dial("udp", fmt.Sprintf("127.0.0.1:%d", pubUDP))
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 100)
		var got string
		for try := 0; try < 20 && got == ""; try++ {
			u.Write([]byte(msg))
			u.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
			if n, err := u.Read(buf); err == nil {
				got = string(buf[:n])
			}
		}
		u.Close()
		if got != "echo:"+msg {
			t.Fatalf("udp player %d: got %q", i, got)
		}
	}
	addrs := map[string]bool{}
	for len(seen) > 0 {
		addrs[<-seen] = true
	}
	if len(addrs) < 2 {
		t.Errorf("each player should get its own local UDP socket, saw %v", addrs)
	}

	// The panel over HTTPS with the relay's certificate.
	hc := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := hc.Get(fmt.Sprintf("https://127.0.0.1:%d/", pubPanel))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.HasPrefix(string(body), "proto=https remote=127.0.0.1:") {
		t.Errorf("panel response %q", body)
	}

	// Removing a target closes its port on the relay.
	mu.Lock()
	targets = targets[:1]
	mu.Unlock()
	waitFor(t, "udp forward removed", func() bool { return len(c.Status().Forwards) == 1 })
	waitFor(t, "https port closed", func() bool {
		cn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", pubPanel), time.Second)
		if err != nil {
			return true
		}
		cn.Close()
		return false
	})
}

func TestRelayRejectsBadTokenAndFingerprint(t *testing.T) {
	h := startRelay(t)
	c := NewClient(ClientConfig{Address: h.addr, Token: "gsr_wrong", Fingerprint: h.srv.Fingerprint()}, func() []Target { return nil }, nil)
	c.Logf = t.Logf
	c.Start()
	waitFor(t, "token error", func() bool { st := c.Status(); return st.State == "error" && strings.Contains(st.Error, "token") })
	c.Stop()

	c = NewClient(ClientConfig{Address: h.addr, Token: h.token, Fingerprint: strings.Repeat("ab", 32)}, func() []Target { return nil }, nil)
	c.Logf = t.Logf
	c.Start()
	waitFor(t, "fingerprint error", func() bool { st := c.Status(); return st.State == "error" && strings.Contains(st.Error, "fingerprint") })
	c.Stop()
}

func TestRelayPortRules(t *testing.T) {
	h := startRelay(t)
	h.srv.mu.Lock()
	h.srv.cfg.AllowPorts = "20000-20010"
	h.srv.mu.Unlock()
	c := NewClient(ClientConfig{Address: h.addr, Token: h.token, Fingerprint: h.srv.Fingerprint()},
		func() []Target {
			return []Target{{Forward: Forward{Proto: ProtoTCP, Port: 30000}, Local: "127.0.0.1:1"}}
		}, nil)
	c.Logf = t.Logf
	c.Start()
	defer c.Stop()
	waitFor(t, "port refused", func() bool {
		st := c.Status()
		return len(st.Forwards) == 1 && !st.Forwards[0].Pending && strings.Contains(st.Forwards[0].Error, "not allowed")
	})
}

func TestParsePorts(t *testing.T) {
	r, err := ParsePorts("25565, 27000-27010")
	if err != nil || !portAllowed(r, 25565) || !portAllowed(r, 27005) || portAllowed(r, 27011) {
		t.Fatalf("ParsePorts: %v %v", r, err)
	}
	for _, bad := range []string{"0", "10-5", "x", "70000"} {
		if _, err := ParsePorts(bad); err == nil {
			t.Errorf("ParsePorts(%q) should fail", bad)
		}
	}
}

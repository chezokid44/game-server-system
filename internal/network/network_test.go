package network

import (
	"context"
	"fmt"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/chezokid44/game-server-system/internal/config"
	"github.com/chezokid44/game-server-system/internal/relay"
	"github.com/chezokid44/game-server-system/internal/servers"
	"github.com/chezokid44/game-server-system/internal/templates"
)

// freePort returns a port free for both TCP and UDP on 127.0.0.1. Ephemeral
// TCP ports can fall in ranges Windows reserves for UDP, so this tries
// random ports in a range that is normally unreserved.
func freePort(t *testing.T) int {
	t.Helper()
	for i := 0; i < 200; i++ {
		p := 20000 + rand.Intn(20000)
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err != nil {
			continue
		}
		u, err := net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", p))
		l.Close()
		if err == nil {
			u.Close()
			return p
		}
	}
	t.Fatal("no free port")
	return 0
}

// An agent in relay mode forwards each server's public ports, skips private
// ones, and reports the relay address players use.
func TestRelayModeForwardsServerPorts(t *testing.T) {
	relayDir := t.TempDir()
	rc, err := relay.LoadConfig(relayDir)
	if err != nil {
		t.Fatal(err)
	}
	rc.PublicBind = "127.0.0.1"
	rc.PublicHost = "play.example.com"
	tok, _ := rc.CreateToken("home")
	if err := relay.SaveConfig(relayDir, rc); err != nil {
		t.Fatal(err)
	}
	rs, err := relay.NewServer(relayDir)
	if err != nil {
		t.Fatal(err)
	}
	// The relay may still log (e.g. "agent disconnected") after the test
	// ends, which t.Logf turns into a panic; drop those late lines.
	var logMu sync.Mutex
	testDone := false
	t.Cleanup(func() { logMu.Lock(); testDone = true; logMu.Unlock() })
	rs.Logf = func(format string, args ...any) {
		logMu.Lock()
		defer logMu.Unlock()
		if !testDone {
			t.Logf(format, args...)
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go rs.Serve(ctx, ln)

	data := t.TempDir()
	store, err := config.Load(data)
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(data, "templates"), 0o755)
	os.WriteFile(filepath.Join(data, "templates", "g.json"), []byte(`{"id":"g","name":"G",
	  "ports":[{"name":"game","default":40000,"protocol":"both"},{"name":"admin","default":40001,"private":true}],
	  "start":{"command":"x"}}`), 0o644)
	reg, err := templates.NewRegistry(filepath.Join(data, "templates"))
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := servers.NewManager(data, reg)
	if err != nil {
		t.Fatal(err)
	}
	game, admin := freePort(t), freePort(t)
	if _, err := mgr.Create(servers.CreateRequest{Name: "World", Template: "g", Ports: map[string]int{"game": game, "admin": admin}}); err != nil {
		t.Fatal(err)
	}

	svc := New(store, mgr, "test")
	defer svc.Stop()
	err = svc.Update(Update{Mode: "relay", Relay: &RelayUpdate{Address: ln.Addr().String(), Token: tok, Fingerprint: rs.Fingerprint()}})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	var st Status
	for time.Now().Before(deadline) {
		st = svc.Status(context.Background())
		if len(st.Addresses) == 1 && st.Addresses[0].OK {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(st.Addresses) != 1 || !st.Addresses[0].OK {
		t.Fatalf("addresses: %+v relay: %+v", st.Addresses, st.Relay)
	}
	if want := fmt.Sprintf("play.example.com:%d", game); st.Addresses[0].Address != want || st.Host != "play.example.com" {
		t.Fatalf("address %q, want %q", st.Addresses[0].Address, want)
	}
	if len(st.Relay.Forwards) != 2 {
		t.Fatalf("want tcp+udp forwards only, got %+v", st.Relay.Forwards)
	}
	for _, f := range st.Relay.Forwards {
		if f.Port == admin {
			t.Fatal("private port was forwarded")
		}
	}
	// The relay now listens on the game port.
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", game), 2*time.Second)
	if err != nil {
		t.Fatalf("relay is not listening on the game port: %v", err)
	}
	c.Close()
}

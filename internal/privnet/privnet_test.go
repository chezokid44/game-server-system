package privnet

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func fake(t *testing.T, out string, err error) {
	t.Helper()
	oldRun, oldLook := run, lookPath
	t.Cleanup(func() { run, lookPath = oldRun, oldLook })
	lookPath = func(p string) string { return "/usr/bin/" + p }
	run = func(ctx context.Context, name string, args ...string) ([]byte, error) { return []byte(out), err }
}

func TestTailscaleStatus(t *testing.T) {
	fake(t, `{"Version":"1.76.1-t1234","BackendState":"Running","AuthURL":"",
	  "Self":{"HostName":"homepc","DNSName":"homepc.tail1234.ts.net.","TailscaleIPs":["100.101.102.103","fd7a:115c::1"],"Online":true},
	  "CurrentTailnet":{"Name":"mike@example.com"},"Peer":{"a":{"Online":true},"b":{"Online":false}}}`, nil)
	st := Probe(context.Background(), "tailscale")
	if !st.Installed || !st.Connected || st.IPs[0] != "100.101.102.103" || st.DNSName != "homepc.tail1234.ts.net" || st.Version != "1.76.1" || st.Peers != "1/2 online" {
		t.Fatalf("%+v", st)
	}
	fake(t, `{"Version":"1.76.1","BackendState":"NeedsLogin","AuthURL":"https://login.tailscale.com/a/abc","Self":{"TailscaleIPs":[]}}`, errors.New("exit 1"))
	st = Probe(context.Background(), "tailscale")
	if st.Connected || st.LoginURL != "https://login.tailscale.com/a/abc" || st.State != "NeedsLogin" {
		t.Fatalf("%+v", st)
	}
	fake(t, "failed to connect to local tailscaled; it doesn't appear to be running", errors.New("exit 1"))
	st = Probe(context.Background(), "tailscale")
	if st.Running || !strings.Contains(st.Error, "tailscaled") {
		t.Fatalf("%+v", st)
	}
}

func TestNetbirdStatus(t *testing.T) {
	fake(t, `{"peers":{"total":3,"connected":2,"details":[]},"cliVersion":"0.31.0","daemonVersion":"0.31.0",
	  "management":{"url":"https://api.netbird.io:443","connected":true,"error":""},"netbirdIp":"100.92.1.2/16","fqdn":"homepc.netbird.cloud"}`, nil)
	st := Probe(context.Background(), "netbird")
	if !st.Connected || st.IPs[0] != "100.92.1.2" || st.Hostname != "homepc" || st.Peers != "2/3 connected" {
		t.Fatalf("%+v", st)
	}
	fake(t, "Daemon status: NeedsLogin\n\nRun UP command to log in with SSO", errors.New("exit 1"))
	st = Probe(context.Background(), "netbird")
	if st.Connected || !st.Running || st.State != "NeedsLogin" {
		t.Fatalf("%+v", st)
	}
}

func TestNotInstalled(t *testing.T) {
	old := lookPath
	defer func() { lookPath = old }()
	lookPath = func(string) string { return "" }
	if st := Probe(context.Background(), "netbird"); st.Installed {
		t.Fatal("should not be installed")
	}
	if _, err := Up(context.Background(), "tailscale", UpOptions{}); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("err = %v", err)
	}
	if st := Probe(context.Background(), "zerotier"); st.Error == "" {
		t.Fatal("unknown provider should fail")
	}
}

func TestUpReturnsLoginURL(t *testing.T) {
	oldStart, oldLook := start, lookPath
	defer func() { start, lookPath = oldStart, oldLook }()
	lookPath = func(p string) string { return "/usr/bin/" + p }
	var gotArgs []string
	release := make(chan struct{})
	start = func(ctx context.Context, onLine func(string), name string, args ...string) (func() error, error) {
		gotArgs = args
		go func() {
			onLine("To authenticate, visit:")
			onLine("\thttps://login.tailscale.com/a/xyz")
		}()
		return func() error { <-release; return nil }, nil
	}
	res, err := Up(context.Background(), "tailscale", UpOptions{Hostname: "home"})
	if err != nil || res.LoginURL != "https://login.tailscale.com/a/xyz" || res.Done {
		t.Fatalf("%+v %v", res, err)
	}
	if strings.Join(gotArgs, " ") != "up --hostname=home" {
		t.Fatalf("args %v", gotArgs)
	}
	close(release)

	start = func(ctx context.Context, onLine func(string), name string, args ...string) (func() error, error) {
		gotArgs = args
		onLine("Error: invalid setup key")
		return func() error { return errors.New("exit status 1") }, nil
	}
	_, err = Up(context.Background(), "netbird", UpOptions{AuthKey: "bad", ControlURL: "https://nb.example.com"})
	if err == nil || !strings.Contains(err.Error(), "invalid setup key") {
		t.Fatalf("err = %v", err)
	}
	if strings.Join(gotArgs, " ") != "up --setup-key bad --management-url https://nb.example.com" {
		t.Fatalf("args %v", gotArgs)
	}
}

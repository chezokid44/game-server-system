// Package privnet talks to the Tailscale and NetBird clients installed on
// this machine: it reads their status (addresses players and the panel can
// use) and can connect them with an auth key or setup key.
//
// gsagent does not bundle either client. Install Tailscale or NetBird
// normally; the agent drives it through its command-line tool.
package privnet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Providers lists the supported private networks.
var Providers = []string{"tailscale", "netbird"}

// Status describes a private network client on this machine.
type Status struct {
	Provider  string   `json:"provider"`
	Installed bool     `json:"installed"`
	Binary    string   `json:"binary,omitempty"`
	Version   string   `json:"version,omitempty"`
	Running   bool     `json:"running"`   // the background service answers
	Connected bool     `json:"connected"` // logged in and up
	State     string   `json:"state,omitempty"`
	IPs       []string `json:"ips,omitempty"`
	DNSName   string   `json:"dns_name,omitempty"`
	Hostname  string   `json:"hostname,omitempty"`
	Network   string   `json:"network,omitempty"` // tailnet name or management URL
	Peers     string   `json:"peers,omitempty"`   // e.g. "3/5 connected"
	LoginURL  string   `json:"login_url,omitempty"`
	Error     string   `json:"error,omitempty"`
}

// UpOptions are used to connect a client.
type UpOptions struct {
	// AuthKey is a Tailscale auth key or a NetBird setup key. Without one
	// the client prints a login URL for the admin to open.
	AuthKey string `json:"auth_key,omitempty"`
	// Hostname is the name this machine gets on the private network.
	Hostname string `json:"hostname,omitempty"`
	// ControlURL is a self-hosted Headscale server (Tailscale) or NetBird
	// management URL. Empty uses the provider's cloud service.
	ControlURL string `json:"control_url,omitempty"`
}

// UpResult is what happened when connecting.
type UpResult struct {
	Done     bool   `json:"done"`                // the command finished
	LoginURL string `json:"login_url,omitempty"` // open this to finish signing in
	Output   string `json:"output,omitempty"`
}

// run executes a command and returns its combined output. Tests replace it.
var run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	hideWindow(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.Bytes(), err
}

// start runs a command in the background, passing its output lines to
// onLine. Tests replace it.
var start = func(ctx context.Context, onLine func(string), name string, args ...string) (wait func() error, err error) {
	cmd := exec.CommandContext(ctx, name, args...)
	hideWindow(cmd)
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		return nil, err
	}
	pw.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 4096)
		var line []byte
		for {
			n, err := pr.Read(buf)
			for _, b := range buf[:n] {
				if b == '\n' || b == '\r' {
					if len(line) > 0 {
						onLine(string(line))
					}
					line = line[:0]
				} else if len(line) < 4096 {
					line = append(line, b)
				}
			}
			if err != nil {
				if len(line) > 0 {
					onLine(string(line))
				}
				pr.Close()
				return
			}
		}
	}()
	return func() error { err := cmd.Wait(); <-done; return err }, nil
}

// lookPath finds a client's command-line tool, also in its default install
// folder on Windows and macOS, which are often not on PATH for services.
var lookPath = func(provider string) string {
	if p, err := exec.LookPath(provider); err == nil {
		return p
	}
	var candidates []string
	switch runtime.GOOS {
	case "windows":
		pf := os.Getenv("ProgramFiles")
		if pf == "" {
			pf = `C:\Program Files`
		}
		switch provider {
		case "tailscale":
			candidates = []string{filepath.Join(pf, "Tailscale", "tailscale.exe")}
		case "netbird":
			candidates = []string{filepath.Join(pf, "Netbird", "netbird.exe"), filepath.Join(pf, "NetBird", "netbird.exe")}
		}
	case "darwin":
		if provider == "tailscale" {
			candidates = []string{"/Applications/Tailscale.app/Contents/MacOS/Tailscale"}
		}
	default:
		candidates = []string{"/usr/bin/" + provider, "/usr/local/bin/" + provider, "/usr/sbin/" + provider}
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

func validProvider(p string) error {
	for _, v := range Providers {
		if v == p {
			return nil
		}
	}
	return fmt.Errorf("unknown private network %q (use tailscale or netbird)", p)
}

// pending login URLs from Up, shown in Status until the client connects.
var (
	loginMu   sync.Mutex
	loginURLs = map[string]string{}
)

// Probe reads a client's status.
func Probe(ctx context.Context, provider string) Status {
	st := Status{Provider: provider}
	if err := validProvider(provider); err != nil {
		st.Error = err.Error()
		return st
	}
	bin := lookPath(provider)
	if bin == "" {
		return st
	}
	st.Installed, st.Binary = true, bin
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, err := run(ctx, bin, "status", "--json")
	switch provider {
	case "tailscale":
		parseTailscale(&st, out, err)
	case "netbird":
		parseNetbird(&st, out, err)
	}
	loginMu.Lock()
	if st.Connected {
		delete(loginURLs, provider)
	} else if st.LoginURL == "" {
		st.LoginURL = loginURLs[provider]
	}
	loginMu.Unlock()
	return st
}

func firstLine(b []byte) string {
	s := strings.TrimSpace(string(b))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

func parseTailscale(st *Status, out []byte, runErr error) {
	var ts struct {
		Version      string
		BackendState string
		AuthURL      string
		Self         *struct {
			HostName     string
			DNSName      string
			TailscaleIPs []string
			Online       bool
		}
		CurrentTailnet *struct{ Name string }
		Peer           map[string]struct{ Online bool }
	}
	if err := json.Unmarshal(out, &ts); err != nil {
		st.State = "unavailable"
		if runErr != nil {
			st.Error = firstLine(out)
			if st.Error == "" {
				st.Error = runErr.Error()
			}
		}
		return
	}
	st.Running = true
	st.Version = strings.SplitN(ts.Version, "-", 2)[0]
	st.State = ts.BackendState
	st.LoginURL = ts.AuthURL
	st.Connected = ts.BackendState == "Running"
	if ts.Self != nil {
		st.Hostname = ts.Self.HostName
		st.DNSName = strings.TrimSuffix(ts.Self.DNSName, ".")
		if st.Connected {
			st.IPs = ts.Self.TailscaleIPs
		}
	}
	if ts.CurrentTailnet != nil {
		st.Network = ts.CurrentTailnet.Name
	}
	if len(ts.Peer) > 0 {
		on := 0
		for _, p := range ts.Peer {
			if p.Online {
				on++
			}
		}
		st.Peers = fmt.Sprintf("%d/%d online", on, len(ts.Peer))
	}
}

func parseNetbird(st *Status, out []byte, runErr error) {
	var nb struct {
		DaemonVersion string `json:"daemonVersion"`
		CliVersion    string `json:"cliVersion"`
		NetbirdIP     string `json:"netbirdIp"`
		FQDN          string `json:"fqdn"`
		Management    struct {
			URL       string `json:"url"`
			Connected bool   `json:"connected"`
			Error     string `json:"error"`
		} `json:"management"`
		Peers struct {
			Total     int `json:"total"`
			Connected int `json:"connected"`
		} `json:"peers"`
	}
	text := strings.TrimSpace(string(out))
	if i := strings.IndexByte(text, '{'); i > 0 {
		text = text[i:] // skip any warning printed before the JSON
	}
	if err := json.Unmarshal([]byte(text), &nb); err != nil {
		// "netbird status" fails with a message such as
		// "Daemon status: NeedsLogin" when not signed in.
		msg := firstLine(out)
		switch {
		case strings.Contains(msg, "NeedsLogin"), strings.Contains(msg, "LoginFailed"):
			st.Running, st.State = true, "NeedsLogin"
		case strings.Contains(msg, "Idle"):
			st.Running, st.State = true, "Idle"
		default:
			st.State = "unavailable"
			st.Error = msg
			if st.Error == "" && runErr != nil {
				st.Error = runErr.Error()
			}
		}
		return
	}
	st.Running = true
	st.Version = nb.DaemonVersion
	if st.Version == "" {
		st.Version = nb.CliVersion
	}
	st.Network = nb.Management.URL
	st.DNSName = strings.TrimSuffix(nb.FQDN, ".")
	if h, _, ok := strings.Cut(st.DNSName, "."); ok {
		st.Hostname = h
	}
	ip, _, _ := strings.Cut(nb.NetbirdIP, "/")
	st.Connected = nb.Management.Connected && ip != ""
	if st.Connected {
		st.State = "Connected"
		st.IPs = []string{ip}
	} else {
		st.State = "Disconnected"
		st.Error = nb.Management.Error
	}
	if nb.Peers.Total > 0 {
		st.Peers = fmt.Sprintf("%d/%d connected", nb.Peers.Connected, nb.Peers.Total)
	}
}

var urlRe = regexp.MustCompile(`https://[^\s"'<>]+`)

// Up connects the client. With an auth key it waits for the result; without
// one it returns the login URL the client prints, and keeps waiting for the
// login in the background for up to 10 minutes.
func Up(ctx context.Context, provider string, o UpOptions) (UpResult, error) {
	if err := validProvider(provider); err != nil {
		return UpResult{}, err
	}
	bin := lookPath(provider)
	if bin == "" {
		return UpResult{}, fmt.Errorf("%s is not installed on this machine", provider)
	}
	var args []string
	switch provider {
	case "tailscale":
		args = []string{"up"}
		if o.AuthKey != "" {
			args = append(args, "--auth-key="+o.AuthKey)
		}
		if o.Hostname != "" {
			args = append(args, "--hostname="+o.Hostname)
		}
		if o.ControlURL != "" {
			args = append(args, "--login-server="+o.ControlURL)
		}
	case "netbird":
		args = []string{"up"}
		if o.AuthKey != "" {
			args = append(args, "--setup-key", o.AuthKey)
		}
		if o.Hostname != "" {
			args = append(args, "--hostname", o.Hostname)
		}
		if o.ControlURL != "" {
			args = append(args, "--management-url", o.ControlURL)
		}
	}
	bg, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	var (
		mu     sync.Mutex
		lines  []string
		urlCh  = make(chan string, 1)
		doneCh = make(chan error, 1)
	)
	wait, err := start(bg, func(line string) {
		mu.Lock()
		if len(lines) < 50 {
			lines = append(lines, line)
		}
		mu.Unlock()
		if u := urlRe.FindString(line); u != "" && !strings.Contains(line, "docs") {
			select {
			case urlCh <- u:
			default:
			}
		}
	}, bin, args...)
	if err != nil {
		cancel()
		return UpResult{}, err
	}
	go func() { doneCh <- wait(); cancel() }()
	output := func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(lines, "\n")
	}
	timer := time.NewTimer(45 * time.Second)
	defer timer.Stop()
	select {
	case err := <-doneCh:
		if err != nil {
			out := output()
			if out == "" {
				out = err.Error()
			}
			return UpResult{Done: true, Output: out}, fmt.Errorf("%s up failed: %s", provider, lastLines(out, 3))
		}
		return UpResult{Done: true, Output: output()}, nil
	case u := <-urlCh:
		loginMu.Lock()
		loginURLs[provider] = u
		loginMu.Unlock()
		go func() {
			<-doneCh
			loginMu.Lock()
			if loginURLs[provider] == u {
				delete(loginURLs, provider)
			}
			loginMu.Unlock()
		}()
		return UpResult{LoginURL: u, Output: output()}, nil
	case <-timer.C:
		return UpResult{Output: output()}, nil
	case <-ctx.Done():
		return UpResult{Output: output()}, ctx.Err()
	}
}

func lastLines(s string, n int) string {
	ls := strings.Split(strings.TrimSpace(s), "\n")
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, " ")
}

// Down disconnects the client from its private network.
func Down(ctx context.Context, provider string) error {
	if err := validProvider(provider); err != nil {
		return err
	}
	bin := lookPath(provider)
	if bin == "" {
		return fmt.Errorf("%s is not installed on this machine", provider)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := run(ctx, bin, "down")
	if err != nil {
		msg := firstLine(out)
		if msg == "" {
			msg = err.Error()
		}
		return errors.New(provider + " down failed: " + msg)
	}
	return nil
}

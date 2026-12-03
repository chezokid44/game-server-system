package main

import (
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/chezokid44/game-server-system/internal/config"
	"github.com/chezokid44/game-server-system/internal/panel"
	"github.com/chezokid44/game-server-system/internal/relay"
)

// A role is one way of running gsagent as a background service.
type role struct {
	Name        string // agent, panel, relay
	Service     string // service / unit name
	DisplayName string
	Description string
	Command     string // gsagent subcommand
}

var roles = []role{
	{"agent", "gsagent", "Game Server Agent", "Runs game servers, their API and the admin web panel.", "serve"},
	{"panel", "gsagent-panel", "Game Server Panel", "Admin web panel for game server agents on other machines.", "panel"},
	{"relay", "gsagent-relay", "Game Server Relay", "VPS relay that forwards players to game servers without open ports at home.", "relay"},
}

func findRole(name string) (role, error) {
	for _, r := range roles {
		if r.Name == name || r.Service == name {
			return r, nil
		}
	}
	return role{}, fmt.Errorf("unknown role %q (use agent, panel or relay)", name)
}

// serviceArgs are the arguments the service runs gsagent with.
func (r role) serviceArgs(dataDir, listen string) []string {
	args := []string{r.Command, "--data", dataDir}
	if listen != "" {
		args = append(args, "--listen", listen)
	}
	return args
}

type serviceOptions struct {
	Role    role
	DataDir string
	Listen  string
	User    string // Linux only: the account the service runs as
}

func cmdService(args []string) error {
	fs := flag.NewFlagSet("service", flag.ExitOnError)
	data := dataFlag(fs)
	roleName := fs.String("role", "agent", "agent (game servers + panel), panel (panel only) or relay (VPS relay)")
	listen := fs.String("listen", "", "listen address for the service, e.g. 0.0.0.0:8650 (install only)")
	user := fs.String("user", defaultServiceUser, "Linux: account the service runs as, created if missing; \"root\" runs it as root (install only)")
	all := fs.Bool("all", false, "act on every installed role (stop, start, restart, status, uninstall)")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: gsagent service install|uninstall|start|stop|restart|status [--role agent|panel|relay]")
	}
	r, err := findRole(*roleName)
	if err != nil {
		return err
	}
	dataDir, err := filepath.Abs(*data)
	if err != nil {
		return err
	}
	if *listen != "" {
		if _, _, err := net.SplitHostPort(*listen); err != nil {
			return fmt.Errorf("--listen %q: %v", *listen, err)
		}
	}
	targets := []role{r}
	if *all {
		targets = roles
	}
	switch pos[0] {
	case "install":
		if *all {
			return fmt.Errorf("install one role at a time")
		}
		return installService(serviceOptions{Role: r, DataDir: dataDir, Listen: *listen, User: *user})
	case "uninstall", "remove":
		for _, t := range targets {
			if err := uninstallService(t, *all); err != nil {
				return err
			}
		}
		fmt.Printf("Your data in %s was kept. Delete that folder to remove servers and saves too.\n", dataDir)
		return nil
	case "start", "stop", "restart", "status":
		for _, t := range targets {
			if err := controlService(t, pos[0], *all); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("unknown service command %q", pos[0])
	}
}

func cmdSetup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	data := dataFlag(fs)
	roleName := fs.String("role", "agent", "agent, panel or relay")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	r, err := findRole(*roleName)
	if err != nil {
		return err
	}
	dataDir, err := filepath.Abs(*data)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	if err := runAsDataOwner(dataDir); err != nil {
		return err
	}
	return firstRunSetup(r, dataDir, "")
}

// firstRunSetup creates the logins a fresh install needs and prints them:
// the "admin" web panel user and API token for an agent, the panel user for
// a panel, and the first agent token for a relay. Existing ones are kept.
func firstRunSetup(r role, dataDir, listen string) error {
	var lines []string
	secrets := false
	add := func(format string, a ...any) { lines = append(lines, fmt.Sprintf(format, a...)) }
	switch r.Name {
	case "agent", "panel":
		ps, err := panel.LoadStore(dataDir)
		if err != nil {
			return err
		}
		if len(ps.Get().Users) == 0 {
			pw := randomPassword()
			if err := ps.AddUser("admin", pw); err != nil {
				return err
			}
			secrets = true
			add("Web panel sign-in:  user admin, password %s", pw)
			add("                    (change it in the panel under your account)")
		}
		if r.Name == "agent" {
			store, err := config.Load(dataDir)
			if err != nil {
				return err
			}
			if len(store.Get().Tokens) == 0 {
				secret, err := store.CreateToken("admin")
				if err != nil {
					return err
				}
				secrets = true
				add("API token:          %s", secret)
				add("                    (only needed for scripts; the panel signs in for you)")
			}
			addr := listen
			if addr == "" {
				addr = store.Get().Listen
			}
			add("Open the panel:     %s", panelURL(addr, store.Get().TLSCert != ""))
		} else {
			addr := listen
			if addr == "" {
				addr = ps.Get().Listen
			}
			if addr == "" {
				addr = panel.DefaultListen
			}
			add("Open the panel:     %s", panelURL(addr, ps.Get().TLSCert != ""))
			add("Then add your game server machines under Hosts.")
		}
	case "relay":
		cfg, err := relay.LoadConfig(dataDir)
		if err != nil {
			return err
		}
		if listen != "" {
			cfg.Listen = listen
		}
		token := ""
		if len(cfg.Tokens) == 0 {
			if token, err = cfg.CreateToken("agent"); err != nil {
				return err
			}
			if err := relay.SaveConfig(dataDir, cfg); err != nil {
				return err
			}
		}
		fp, err := relay.CertFingerprint(dataDir)
		if err != nil {
			return err
		}
		_, port, _ := net.SplitHostPort(cfg.Listen)
		add("In the web panel open Network, choose \"VPS relay\" and enter:")
		add("  Relay address:  <this server's public IP or name>:%s", port)
		if token != "" {
			secrets = true
			add("  Token:          %s", token)
		} else {
			add("  Token:          (make a new one with: gsagent relay token create NAME)")
		}
		add("  Fingerprint:    %s", relay.FormatFingerprint(fp))
		add("Open TCP port %s on this server's firewall, plus the game ports players use.", port)
	}
	if len(lines) == 0 {
		return nil
	}
	fmt.Println()
	for _, l := range lines {
		fmt.Println("  " + l)
	}
	if secrets {
		fmt.Println("\n  Passwords and tokens are shown only once, so copy them now.")
	}
	fmt.Println()
	return nil
}

func panelURL(addr string, tls bool) string {
	scheme := "http"
	if tls {
		scheme = "https"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return scheme + "://" + addr + "/"
	}
	switch host {
	case "", "0.0.0.0", "::":
		return fmt.Sprintf("%s://127.0.0.1:%s/ (or this machine's address from other computers)", scheme, port)
	}
	return scheme + "://" + net.JoinHostPort(host, port) + "/"
}

// dataDirFromArgs finds --data in a service's arguments.
func dataDirFromArgs(args []string) string {
	for i, a := range args {
		if (a == "--data" || a == "-data") && i+1 < len(args) {
			return args[i+1]
		}
		if v, ok := strings.CutPrefix(a, "--data="); ok {
			return v
		}
	}
	if d := os.Getenv("GSAGENT_DATA"); d != "" {
		return d
	}
	return config.DefaultDataDir()
}

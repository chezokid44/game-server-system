// Command gsagent is the Game Server Agent: it installs, runs and monitors
// dedicated game servers on this machine and exposes an HTTP API for the web
// panel.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/chezokid44/game-server-system/internal/api"
	"github.com/chezokid44/game-server-system/internal/config"
	"github.com/chezokid44/game-server-system/internal/network"
	"github.com/chezokid44/game-server-system/internal/panel"
	"github.com/chezokid44/game-server-system/internal/servers"
	"github.com/chezokid44/game-server-system/internal/templates"
)

// version is set at build time with -ldflags "-X main.version=v0.1.0".
var version = "dev"

const usage = `Game Server Agent %s

Usage:
  gsagent serve   [--data DIR] [--listen ADDR] [--no-panel]
                                                 run the agent, its API and the web panel
  gsagent panel   [--data DIR] [--listen ADDR]   run only the web panel, managing agents
                                                 on other machines (e.g. on a cloud VM)
  gsagent user add NAME [--data DIR]             create a web panel user (prints a password)
  gsagent user list [--data DIR]                 list web panel users
  gsagent user reset-password NAME [--data DIR]  set a new random password (printed)
  gsagent user remove NAME [--data DIR]          delete a web panel user
  gsagent token create NAME [--data DIR]         create an API token (shown once)
  gsagent token list   [--data DIR]              list API tokens
  gsagent token revoke NAME [--data DIR]         delete an API token
  gsagent templates [--data DIR]                 list available game templates
  gsagent detect FOLDER [--data DIR]             show how the agent would add a game that
                                                 is already installed in FOLDER
  gsagent relay   [--data DIR] [--listen ADDR]   run the VPS relay that forwards players
                                                 to agents without open ports at home
  gsagent relay token create|list|revoke [NAME]  manage agent tokens on the relay
  gsagent relay info [--data DIR]                show the relay's certificate fingerprint
  gsagent service install [--role agent|panel|relay] [--listen ADDR] [--data DIR]
                                                 run gsagent in the background at boot
                                                 (Windows service or systemd unit)
  gsagent service uninstall|start|stop|restart|status [--role ROLE]
  gsagent setup [--role agent|panel|relay]       create the first admin login, API token
                                                 or relay token if there are none yet
  gsagent update [--check] [--to vX.Y.Z]         download and install the latest release,
                                                 then restart the installed services
  gsagent version                                print the version

The data directory holds agent.json, panel.json, servers, saves and custom
templates. Default: %s
`

func main() {
	servers.Version = version
	cleanupOldExecutable()
	if runAsService() {
		return // ran as a Windows service
	}
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, usage, version, config.DefaultDataDir())
		os.Exit(2)
	}
	if err := run(os.Args[1:]); err != nil {
		if errors.Is(err, errUsage) {
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

var errUsage = errors.New("usage")

// run executes one gsagent command. args[0] is the command name.
func run(args []string) error {
	switch args[0] {
	case "serve":
		return cmdServe(args[1:])
	case "panel":
		return cmdPanel(args[1:])
	case "user", "users":
		return cmdUser(args[1:])
	case "token":
		return cmdToken(args[1:])
	case "detect":
		return cmdDetect(args[1:])
	case "templates":
		return cmdTemplates(args[1:])
	case "relay":
		return cmdRelay(args[1:])
	case "service":
		return cmdService(args[1:])
	case "setup":
		return cmdSetup(args[1:])
	case "update":
		return cmdUpdate(args[1:])
	case "version", "--version", "-v":
		fmt.Println(version)
	case "help", "--help", "-h":
		fmt.Printf(usage, version, config.DefaultDataDir())
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", args[0])
		fmt.Fprintf(os.Stderr, usage, version, config.DefaultDataDir())
		return errUsage
	}
	return nil
}

// parseFlags allows flags before or after positional arguments.
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return positional, nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

func dataFlag(fs *flag.FlagSet) *string {
	def := os.Getenv("GSAGENT_DATA")
	if def == "" {
		def = config.DefaultDataDir()
	}
	return fs.String("data", def, "data directory (or set GSAGENT_DATA)")
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	data := dataFlag(fs)
	listen := fs.String("listen", "", "API listen address, overrides agent.json (e.g. 0.0.0.0:8650)")
	noPanel := fs.Bool("no-panel", false, "don't serve the web panel (also: disable_panel in agent.json)")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	dataDir, err := filepath.Abs(*data)
	if err != nil {
		return err
	}
	if err := runAsDataOwner(dataDir); err != nil {
		return err
	}
	store, err := config.Load(dataDir)
	if err != nil {
		return err
	}
	if len(store.Get().Tokens) == 0 {
		secret, err := store.CreateToken("admin")
		if err != nil {
			return err
		}
		fmt.Printf("\n  First run: created API token \"admin\". It is shown only once, so copy it now:\n\n      %s\n\n  Create more with: gsagent token create NAME\n\n", secret)
	}
	tmplDir := filepath.Join(dataDir, "templates")
	_ = os.MkdirAll(tmplDir, 0o755)
	reg, err := templates.NewRegistry(tmplDir)
	if err != nil {
		if reg == nil {
			return err
		}
		log.Printf("warning: %v", err)
	}
	mgr, err := servers.NewManager(dataDir, reg)
	if err != nil {
		return err
	}
	cfg := store.Get()
	addr := cfg.Listen
	if *listen != "" {
		addr = *listen
	}
	netsvc := network.New(store, mgr, version)
	apiHandler := api.New(mgr, store, netsvc, version)
	handler := apiHandler
	tlsOn := cfg.TLSCert != "" && cfg.TLSKey != ""
	scheme := "http"
	if tlsOn {
		scheme = "https"
	}
	log.Printf("Game Server Agent %s", version)
	log.Printf("data directory: %s", dataDir)
	log.Printf("API listening on %s://%s/api/v1", scheme, addr)
	if !*noPanel && !cfg.DisablePanel {
		pstore, err := panel.LoadStore(dataDir)
		if err != nil {
			return err
		}
		localToken, err := store.EphemeralToken("web panel")
		if err != nil {
			return err
		}
		host, _ := os.Hostname()
		p := panel.New(panel.Options{
			Store: pstore, Version: version,
			Local: apiHandler, LocalToken: localToken, LocalName: "This machine (" + host + ")",
			SetupCode: setupCode(pstore),
		})
		mux := http.NewServeMux()
		mux.Handle("/api/", apiHandler)
		mux.Handle("/", p)
		handler = mux
		logPanelURL(scheme, addr)
	}
	if !isLoopback(addr) && !tlsOn {
		log.Printf("note: the API is reachable from other machines over plain HTTP; use a private network (Tailscale/NetBird) or set tls_cert/tls_key in %s", store.Path())
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	mgr.AutoStart()
	netsvc.SetHandler(handler)
	netsvc.SetListen(addr)
	netsvc.Apply()
	defer netsvc.Stop()

	errCh := make(chan error, 1)
	go func() {
		var err error
		if tlsOn {
			err = srv.ListenAndServeTLS(cfg.TLSCert, cfg.TLSKey)
		} else {
			err = srv.ListenAndServe()
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	stopCtx, stopCancel := stopContext()
	defer stopCancel()
	select {
	case <-stopCtx.Done():
		log.Printf("stop requested, stopping game servers")
	case err := <-errCh:
		log.Printf("API server error: %v; stopping game servers", err)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		mgr.Shutdown(ctx)
		cancel()
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	_ = srv.Shutdown(ctx)
	mgr.Shutdown(ctx)
	log.Printf("bye")
	return nil
}

func isLoopback(addr string) bool {
	return strings.HasPrefix(addr, "127.0.0.1:") || strings.HasPrefix(addr, "localhost:") || strings.HasPrefix(addr, "[::1]:")
}

// logPanelURL prints where to open the panel.
func logPanelURL(scheme, addr string) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		log.Printf("web panel on %s://%s/", scheme, addr)
		return
	}
	switch host {
	case "", "0.0.0.0", "::":
		log.Printf("web panel: %s://127.0.0.1:%s/ on this machine, or http(s)://<this machine's address>:%s/ from others", scheme, port, port)
	default:
		log.Printf("web panel: %s://%s/", scheme, net.JoinHostPort(host, port))
	}
}

// setupCode returns a first-run setup code when the panel has no users yet,
// and prints it.
func setupCode(ps *panel.Store) string {
	if len(ps.Get().Users) > 0 {
		return ""
	}
	code := panel.NewSetupCode()
	fmt.Printf("\n  Web panel first run: open the panel in a browser and enter this setup code\n  to create the first admin account:\n\n      %s\n\n  (or create a user with: gsagent user add NAME)\n\n", code)
	return code
}

func cmdPanel(args []string) error {
	fs := flag.NewFlagSet("panel", flag.ExitOnError)
	data := dataFlag(fs)
	listen := fs.String("listen", "", "panel listen address, overrides panel.json (default "+panel.DefaultListen+")")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	dataDir, err := filepath.Abs(*data)
	if err != nil {
		return err
	}
	if err := runAsDataOwner(dataDir); err != nil {
		return err
	}
	ps, err := panel.LoadStore(dataDir)
	if err != nil {
		return err
	}
	cfg := ps.Get()
	addr := cfg.Listen
	if addr == "" {
		addr = panel.DefaultListen
	}
	if *listen != "" {
		addr = *listen
	}
	tlsOn := cfg.TLSCert != "" && cfg.TLSKey != ""
	scheme := "http"
	if tlsOn {
		scheme = "https"
	}
	log.Printf("Game Server Panel %s", version)
	log.Printf("settings: %s", ps.Path())
	logPanelURL(scheme, addr)
	if !isLoopback(addr) && !tlsOn {
		log.Printf("note: the panel is reachable from other machines over plain HTTP; use a private network (Tailscale/NetBird), put it behind an HTTPS reverse proxy, or set tls_cert/tls_key in %s", ps.Path())
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           panel.New(panel.Options{Store: ps, Version: version, SetupCode: setupCode(ps)}),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	errCh := make(chan error, 1)
	go func() {
		var err error
		if tlsOn {
			err = srv.ListenAndServeTLS(cfg.TLSCert, cfg.TLSKey)
		} else {
			err = srv.ListenAndServe()
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	stopCtx, stopCancel := stopContext()
	defer stopCancel()
	select {
	case <-stopCtx.Done():
	case err := <-errCh:
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	return nil
}

func randomPassword() string {
	const alphabet = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

func cmdUser(args []string) error {
	fs := flag.NewFlagSet("user", flag.ExitOnError)
	data := dataFlag(fs)
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return fmt.Errorf("usage: gsagent user add|list|reset-password|remove [NAME]")
	}
	if err := runAsDataOwner(*data); err != nil {
		return err
	}
	ps, err := panel.LoadStore(*data)
	if err != nil {
		return err
	}
	needName := func() error {
		if len(pos) != 2 {
			return fmt.Errorf("usage: gsagent user %s NAME", pos[0])
		}
		return nil
	}
	switch pos[0] {
	case "add", "create":
		if err := needName(); err != nil {
			return err
		}
		pw := randomPassword()
		if err := ps.AddUser(pos[1], pw); err != nil {
			return err
		}
		fmt.Printf("User %q created. Password (change it in the panel under your account):\n\n%s\n", pos[1], pw)
	case "reset-password", "passwd":
		if err := needName(); err != nil {
			return err
		}
		pw := randomPassword()
		if err := ps.SetPassword(pos[1], pw); err != nil {
			return err
		}
		fmt.Printf("New password for %q:\n\n%s\n", pos[1], pw)
	case "list":
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "USERNAME\tCREATED")
		for _, u := range ps.Get().Users {
			fmt.Fprintf(tw, "%s\t%s\n", u.Username, u.CreatedAt.Local().Format("2006-01-02 15:04"))
		}
		tw.Flush()
	case "remove", "delete":
		if err := needName(); err != nil {
			return err
		}
		if err := ps.RemoveUser(pos[1]); err != nil {
			return err
		}
		fmt.Printf("User %q removed.\n", pos[1])
	default:
		return fmt.Errorf("unknown user command %q", pos[0])
	}
	return nil
}

func cmdToken(args []string) error {
	fs := flag.NewFlagSet("token", flag.ExitOnError)
	data := dataFlag(fs)
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return fmt.Errorf("usage: gsagent token create|list|revoke [NAME]")
	}
	if err := runAsDataOwner(*data); err != nil {
		return err
	}
	store, err := config.Load(*data)
	if err != nil {
		return err
	}
	switch pos[0] {
	case "create":
		if len(pos) != 2 {
			return fmt.Errorf("usage: gsagent token create NAME")
		}
		secret, err := store.CreateToken(pos[1])
		if err != nil {
			return err
		}
		fmt.Printf("Token %q created. It is shown only once:\n\n%s\n", pos[1], secret)
	case "list":
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tCREATED")
		for _, t := range store.Get().Tokens {
			fmt.Fprintf(tw, "%s\t%s\n", t.Name, t.CreatedAt.Local().Format("2006-01-02 15:04"))
		}
		tw.Flush()
	case "revoke":
		if len(pos) != 2 {
			return fmt.Errorf("usage: gsagent token revoke NAME")
		}
		if err := store.RevokeToken(pos[1]); err != nil {
			return err
		}
		fmt.Printf("Token %q revoked.\n", pos[1])
	default:
		return fmt.Errorf("unknown token command %q", pos[0])
	}
	return nil
}

func cmdTemplates(args []string) error {
	fs := flag.NewFlagSet("templates", flag.ExitOnError)
	data := dataFlag(fs)
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := runAsDataOwner(*data); err != nil {
		return err
	}
	reg, err := templates.NewRegistry(filepath.Join(*data, "templates"))
	if err != nil && reg == nil {
		return err
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "warning:", err)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tSOURCE")
	for _, t := range reg.List() {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", t.ID, t.Name, t.Source)
	}
	return tw.Flush()
}

func cmdDetect(args []string) error {
	fs := flag.NewFlagSet("detect", flag.ExitOnError)
	data := dataFlag(fs)
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return fmt.Errorf("usage: gsagent detect FOLDER")
	}
	if err := runAsDataOwner(*data); err != nil {
		return err
	}
	reg, err := templates.NewRegistry(filepath.Join(*data, "templates"))
	if err != nil && reg == nil {
		return err
	}
	m, err := servers.NewManager(*data, reg)
	if err != nil {
		return err
	}
	d, err := m.Detect(pos[0])
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "Folder\t%s\n", d.Path)
	fmt.Fprintf(tw, "Game\t%s (template %s)\n", d.Game, d.Template)
	fmt.Fprintf(tw, "Name\t%s\n", d.Name)
	tpl, _ := reg.Get(d.Template)
	for _, k := range sortedKeys(d.Settings) {
		v := d.Settings[k]
		if tpl != nil {
			if def, ok := tpl.Setting(k); ok && def.IsSecret() && v != "" {
				v = "(set, hidden)"
			}
		}
		fmt.Fprintf(tw, "Setting %s\t%s\n", k, v)
	}
	for _, k := range sortedKeys(d.Ports) {
		fmt.Fprintf(tw, "Port %s\t%d\n", k, d.Ports[k])
	}
	for i, p := range d.Programs {
		label := ""
		if i == 0 {
			label = "Programs found"
		}
		fmt.Fprintf(tw, "%s\t%s\n", label, p)
	}
	tw.Flush()
	for _, n := range d.Notes {
		fmt.Println("Note:", n)
	}
	fmt.Println("\nAdd it in the web panel (New server, Use a game that is already installed)")
	fmt.Println("or with POST /api/v1/servers and \"install_dir\" (see docs/API.md).")
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

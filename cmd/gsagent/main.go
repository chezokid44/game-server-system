// Command gsagent is the Game Server Agent: it installs, runs and monitors
// dedicated game servers on this machine and exposes an HTTP API for the web
// panel.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/chezokid44/game-server-system/internal/api"
	"github.com/chezokid44/game-server-system/internal/config"
	"github.com/chezokid44/game-server-system/internal/servers"
	"github.com/chezokid44/game-server-system/internal/templates"
)

// version is set at build time with -ldflags "-X main.version=v0.1.0".
var version = "dev"

const usage = `Game Server Agent %s

Usage:
  gsagent serve   [--data DIR] [--listen ADDR]   run the agent and its API
  gsagent token create NAME [--data DIR]         create an API token (shown once)
  gsagent token list   [--data DIR]              list API tokens
  gsagent token revoke NAME [--data DIR]         delete an API token
  gsagent templates [--data DIR]                 list available game templates
  gsagent version                                print the version

The data directory holds agent.json, servers, saves and custom templates.
Default: %s
`

func main() {
	servers.Version = version
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, usage, version, config.DefaultDataDir())
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = cmdServe(os.Args[2:])
	case "token":
		err = cmdToken(os.Args[2:])
	case "templates":
		err = cmdTemplates(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Println(version)
	case "help", "--help", "-h":
		fmt.Printf(usage, version, config.DefaultDataDir())
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", os.Args[1])
		fmt.Fprintf(os.Stderr, usage, version, config.DefaultDataDir())
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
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
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	dataDir, err := filepath.Abs(*data)
	if err != nil {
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
	srv := &http.Server{
		Addr:              addr,
		Handler:           api.New(mgr, store, version),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	tlsOn := cfg.TLSCert != "" && cfg.TLSKey != ""
	scheme := "http"
	if tlsOn {
		scheme = "https"
	}
	log.Printf("Game Server Agent %s", version)
	log.Printf("data directory: %s", dataDir)
	log.Printf("API listening on %s://%s", scheme, addr)
	if !strings.HasPrefix(addr, "127.0.0.1:") && !strings.HasPrefix(addr, "localhost:") && !tlsOn {
		log.Printf("note: the API is reachable from other machines over plain HTTP; use a private network (Tailscale/NetBird) or set tls_cert/tls_key in %s", store.Path())
	}
	mgr.AutoStart()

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
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	select {
	case s := <-sig:
		log.Printf("received %s, stopping game servers", s)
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

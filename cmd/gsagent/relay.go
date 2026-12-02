package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"text/tabwriter"

	"github.com/chezokid44/game-server-system/internal/relay"
)

// cmdRelay runs the VPS relay or manages its tokens.
func cmdRelay(args []string) error {
	fs := flag.NewFlagSet("relay", flag.ExitOnError)
	data := dataFlag(fs)
	listen := fs.String("listen", "", fmt.Sprintf("tunnel address agents dial, overrides relay.json (default :%d)", relay.DefaultPort))
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	dataDir, err := filepath.Abs(*data)
	if err != nil {
		return err
	}
	if len(pos) == 0 || pos[0] == "serve" {
		return relayServe(dataDir, *listen)
	}
	switch pos[0] {
	case "info":
		cfg, err := relay.LoadConfig(dataDir)
		if err != nil {
			return err
		}
		fp, err := relay.CertFingerprint(dataDir)
		if err != nil {
			return err
		}
		fmt.Printf("Settings:     %s\nTunnel port:  %s\nPorts open to agents: %s\nFingerprint:  %s\n", relay.ConfigPath(dataDir), cfg.Listen, cfg.AllowPorts, relay.FormatFingerprint(fp))
		return nil
	case "token", "tokens":
		return relayToken(dataDir, pos[1:])
	default:
		return fmt.Errorf("unknown relay command %q (use serve, info or token)", pos[0])
	}
}

func relayToken(dataDir string, pos []string) error {
	if len(pos) == 0 {
		return fmt.Errorf("usage: gsagent relay token create|list|revoke [NAME]")
	}
	cfg, err := relay.LoadConfig(dataDir)
	if err != nil {
		return err
	}
	switch pos[0] {
	case "create":
		if len(pos) != 2 {
			return fmt.Errorf("usage: gsagent relay token create NAME")
		}
		secret, err := cfg.CreateToken(pos[1])
		if err != nil {
			return err
		}
		if err := relay.SaveConfig(dataDir, cfg); err != nil {
			return err
		}
		fmt.Printf("Relay token %q created. It is shown only once:\n\n%s\n", pos[1], secret)
	case "list":
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tCREATED")
		for _, t := range cfg.Tokens {
			fmt.Fprintf(tw, "%s\t%s\n", t.Name, t.CreatedAt.Local().Format("2006-01-02 15:04"))
		}
		return tw.Flush()
	case "revoke":
		if len(pos) != 2 {
			return fmt.Errorf("usage: gsagent relay token revoke NAME")
		}
		if err := cfg.RevokeToken(pos[1]); err != nil {
			return err
		}
		if err := relay.SaveConfig(dataDir, cfg); err != nil {
			return err
		}
		fmt.Printf("Relay token %q revoked. An agent using it is disconnected the next time it reconnects; restart the relay to drop it now.\n", pos[1])
	default:
		return fmt.Errorf("unknown relay token command %q", pos[0])
	}
	return nil
}

func relayServe(dataDir, listen string) error {
	cfg, err := relay.LoadConfig(dataDir)
	if err != nil {
		return err
	}
	if listen != "" {
		cfg.Listen = listen
		if err := relay.SaveConfig(dataDir, cfg); err != nil {
			return err
		}
	}
	firstToken := ""
	if len(cfg.Tokens) == 0 {
		if firstToken, err = cfg.CreateToken("agent"); err != nil {
			return err
		}
		if err := relay.SaveConfig(dataDir, cfg); err != nil {
			return err
		}
	}
	srv, err := relay.NewServer(dataDir)
	if err != nil {
		return err
	}
	_, port, _ := net.SplitHostPort(cfg.Listen)
	fmt.Printf("\n  Game Server Relay %s\n\n", version)
	fmt.Printf("  In the web panel open Network, choose \"VPS relay\" and enter:\n\n")
	fmt.Printf("      Relay address:  <this server's IP or name>:%s\n", port)
	if firstToken != "" {
		fmt.Printf("      Token:          %s\n", firstToken)
	} else {
		fmt.Printf("      Token:          (create one with: gsagent relay token create NAME)\n")
	}
	fmt.Printf("      Fingerprint:    %s\n\n", relay.FormatFingerprint(srv.Fingerprint()))
	if firstToken != "" {
		fmt.Printf("  The token is shown only once, so copy it now.\n\n")
	}
	log.Printf("relay: settings %s", relay.ConfigPath(dataDir))
	log.Printf("relay: agents connect on %s (TCP); game ports allowed: %s", cfg.Listen, cfg.AllowPorts)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return srv.ListenAndServe(ctx)
}

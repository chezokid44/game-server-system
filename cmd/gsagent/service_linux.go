package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

const defaultServiceUser = "gsagent"

var unitDir = "/etc/systemd/system"

func unitPath(r role) string { return filepath.Join(unitDir, r.Service+".service") }

// systemdUnit renders the systemd unit for a role.
func systemdUnit(r role, exe string, opt serviceOptions) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Written by \"gsagent service install\". Re-run it to change settings.\n")
	fmt.Fprintf(&b, "[Unit]\nDescription=%s\nDocumentation=https://github.com/chezokid44/game-server-system\n", r.DisplayName)
	fmt.Fprintf(&b, "After=network-online.target\nWants=network-online.target\n\n")
	fmt.Fprintf(&b, "[Service]\nType=simple\n")
	if opt.User != "" && opt.User != "root" {
		fmt.Fprintf(&b, "User=%s\nGroup=%s\n", opt.User, opt.User)
	}
	args := r.serviceArgs(opt.DataDir, opt.Listen)
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = systemdQuote(a)
	}
	fmt.Fprintf(&b, "Environment=GSAGENT_DATA=%s\n", systemdQuote(opt.DataDir))
	fmt.Fprintf(&b, "WorkingDirectory=%s\n", systemdQuote(opt.DataDir))
	fmt.Fprintf(&b, "ExecStart=%s %s\n", systemdQuote(exe), strings.Join(quoted, " "))
	fmt.Fprintf(&b, "Restart=on-failure\nRestartSec=5\n")
	if r.Name == "agent" {
		// Only the agent gets SIGTERM; it stops each game server cleanly
		// (saving worlds) before exiting. Anything left after the timeout
		// is killed.
		fmt.Fprintf(&b, "KillMode=mixed\nTimeoutStopSec=150\n")
	}
	if r.Name == "relay" {
		// The relay may publish the panel on 443 or games on low ports.
		fmt.Fprintf(&b, "AmbientCapabilities=CAP_NET_BIND_SERVICE\n")
	} else {
		fmt.Fprintf(&b, "NoNewPrivileges=yes\n")
	}
	fmt.Fprintf(&b, "LimitNOFILE=65536\nPrivateTmp=yes\n\n")
	fmt.Fprintf(&b, "[Install]\nWantedBy=multi-user.target\n")
	return b.String()
}

func systemdQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"'\\$%;") {
		return s
	}
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, `%`, `%%`)
	s = strings.ReplaceAll(s, `$`, `$$`)
	return `"` + s + `"`
}

func requireRoot() error {
	if os.Geteuid() != 0 {
		return errors.New("this needs root: run it with sudo")
	}
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return errors.New("systemd is not running on this machine; start gsagent with your own init system or use the Docker image")
	}
	return nil
}

func systemctl(args ...string) error {
	cmd := exec.Command("systemctl", args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("systemctl %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

func installService(opt serviceOptions) error {
	if err := requireRoot(); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	if strings.HasPrefix(exe, "/tmp/") || strings.HasPrefix(exe, "/home/") {
		fmt.Printf("note: the service will run %s; if you move or delete that file the service stops working.\n      The install script copies gsagent to /usr/local/bin first.\n", exe)
	}
	uid, gid := 0, 0
	if opt.User != "" && opt.User != "root" {
		if uid, gid, err = ensureUser(opt.User, opt.DataDir); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(opt.DataDir, 0o750); err != nil {
		return err
	}
	if err := firstRunSetup(opt.Role, opt.DataDir, opt.Listen); err != nil {
		return err
	}
	if uid != 0 {
		if err := chownTree(opt.DataDir, uid, gid); err != nil {
			return err
		}
	}
	unit := systemdUnit(opt.Role, exe, opt)
	if err := os.WriteFile(unitPath(opt.Role), []byte(unit), 0o644); err != nil {
		return err
	}
	if err := systemctl("daemon-reload"); err != nil {
		return err
	}
	if err := systemctl("enable", "--quiet", opt.Role.Service); err != nil {
		return err
	}
	if err := systemctl("restart", opt.Role.Service); err != nil {
		return err
	}
	fmt.Printf("Installed and started the %s service (%s). It starts at boot.\n", opt.Role.DisplayName, opt.Role.Service)
	fmt.Printf("  Status: sudo systemctl status %s\n  Logs:   sudo journalctl -u %s -f\n", opt.Role.Service, opt.Role.Service)
	return nil
}

func ensureUser(name, home string) (int, int, error) {
	u, err := user.Lookup(name)
	if err != nil {
		var unknown user.UnknownUserError
		if !errors.As(err, &unknown) {
			return 0, 0, err
		}
		shell := "/usr/sbin/nologin"
		if _, err := os.Stat(shell); err != nil {
			shell = "/bin/false"
		}
		cmd := exec.Command("useradd", "--system", "--user-group", "--home-dir", home, "--no-create-home", "--shell", shell, name)
		if out, err := cmd.CombinedOutput(); err != nil {
			return 0, 0, fmt.Errorf("creating user %s: %v: %s", name, err, strings.TrimSpace(string(out)))
		}
		fmt.Printf("Created system user %q to run the game servers.\n", name)
		if u, err = user.Lookup(name); err != nil {
			return 0, 0, err
		}
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	return uid, gid, nil
}

func chownTree(root string, uid, gid int) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, uid, gid)
	})
}

func uninstallService(r role, quiet bool) error {
	if err := requireRoot(); err != nil {
		return err
	}
	if _, err := os.Stat(unitPath(r)); err != nil {
		if !quiet {
			fmt.Printf("The %s service is not installed.\n", r.Service)
		}
		return nil
	}
	_ = exec.Command("systemctl", "disable", "--now", r.Service).Run()
	if err := os.Remove(unitPath(r)); err != nil {
		return err
	}
	_ = systemctl("daemon-reload")
	fmt.Printf("Removed the %s service.\n", r.Service)
	return nil
}

func controlService(r role, action string, quiet bool) error {
	if _, err := os.Stat(unitPath(r)); err != nil {
		if quiet {
			return nil
		}
		return fmt.Errorf("the %s service is not installed (gsagent service install --role %s)", r.Service, r.Name)
	}
	if action == "status" {
		cmd := exec.Command("systemctl", "status", "--no-pager", "--lines=5", r.Service)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		_ = cmd.Run() // non-zero when stopped; the output says so
		return nil
	}
	if err := requireRoot(); err != nil {
		return err
	}
	return systemctl(action, r.Service)
}

// restartRunningServices restarts the installed services that are running,
// after an update replaced the program.
func restartRunningServices() {
	if os.Geteuid() != 0 {
		return
	}
	for _, r := range roles {
		if _, err := os.Stat(unitPath(r)); err != nil {
			continue
		}
		if exec.Command("systemctl", "is-active", "--quiet", r.Service).Run() != nil {
			continue
		}
		fmt.Printf("Restarting %s...\n", r.Service)
		if err := systemctl("restart", r.Service); err != nil {
			fmt.Println("warning:", err)
		}
	}
}

func runAsService() bool    { return false }
func cleanupOldExecutable() {}

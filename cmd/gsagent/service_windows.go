package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const defaultServiceUser = ""

// cleanupOldExecutable removes the program file an update renamed aside.
func cleanupOldExecutable() {
	if exe, err := os.Executable(); err == nil {
		_ = os.Remove(exe + ".old")
	}
}

// runAsService runs gsagent under the Windows service manager when it was
// started by it. It returns false for a normal console start.
func runAsService() bool {
	is, err := svc.IsWindowsService()
	if err != nil || !is {
		return false
	}
	args := os.Args[1:]
	r := roles[0]
	if len(args) > 0 {
		for _, x := range roles {
			if x.Command == args[0] {
				r = x
			}
		}
	}
	logFile := openServiceLog(dataDirFromArgs(args), r.Service)
	if logFile != nil {
		defer logFile.Close()
	}
	if err := svc.Run(r.Service, &winService{args: args}); err != nil {
		log.Printf("service: %v", err)
		os.Exit(1)
	}
	return true
}

// openServiceLog sends all output to <data>\logs\<service>.log, keeping
// the previous file as .1 once it passes 10 MB.
func openServiceLog(dataDir, name string) *os.File {
	dir := filepath.Join(dataDir, "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil
	}
	path := filepath.Join(dir, name+".log")
	if fi, err := os.Stat(path); err == nil && fi.Size() > 10<<20 {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil
	}
	os.Stdout = f
	os.Stderr = f
	log.SetOutput(io.Writer(f))
	return f
}

type winService struct{ args []string }

func (w *winService) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	const accepts = svc.AcceptStop | svc.AcceptShutdown
	status <- svc.Status{State: svc.StartPending}
	done := make(chan error, 1)
	go func() { done <- run(w.args) }()
	status <- svc.Status{State: svc.Running, Accepts: accepts}
	finish := func(err error) (bool, uint32) {
		if err != nil {
			log.Printf("stopped with error: %v", err)
			return true, 1 // non-zero: the recovery settings restart us
		}
		return false, 0
	}
	for {
		select {
		case err := <-done:
			return finish(err)
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				log.Printf("service stop requested")
				checkpoint := uint32(1)
				status <- svc.Status{State: svc.StopPending, CheckPoint: checkpoint, WaitHint: 30000}
				requestStop()
				tick := time.NewTicker(10 * time.Second)
				defer tick.Stop()
				for {
					select {
					case err := <-done:
						if errors.Is(err, errUsage) {
							err = nil
						}
						_, code := finish(err)
						return false, code
					case <-tick.C:
						checkpoint++
						status <- svc.Status{State: svc.StopPending, CheckPoint: checkpoint, WaitHint: 30000}
					}
				}
			}
		}
	}
}

func connectManager() (*mgr.Mgr, error) {
	m, err := mgr.Connect()
	if err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return nil, errors.New("this needs administrator rights: run it from an Administrator terminal")
		}
		return nil, err
	}
	return m, nil
}

func installService(opt serviceOptions) error {
	m, err := connectManager()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(opt.DataDir, 0o755); err != nil {
		return err
	}
	if err := firstRunSetup(opt.Role, opt.DataDir, opt.Listen); err != nil {
		return err
	}
	args := opt.Role.serviceArgs(opt.DataDir, opt.Listen)
	cfg := mgr.Config{
		DisplayName:      opt.Role.DisplayName,
		Description:      opt.Role.Description,
		StartType:        mgr.StartAutomatic,
		DelayedAutoStart: true,
	}
	s, err := m.OpenService(opt.Role.Service)
	if err == nil {
		// Already installed: update it in place and restart.
		_ = stopAndWait(s, 3*time.Minute)
		old, err := s.Config()
		if err != nil {
			s.Close()
			return err
		}
		cmdline := []string{windows.EscapeArg(exe)}
		for _, a := range args {
			cmdline = append(cmdline, windows.EscapeArg(a))
		}
		old.BinaryPathName = strings.Join(cmdline, " ")
		old.DisplayName, old.Description = cfg.DisplayName, cfg.Description
		old.StartType, old.DelayedAutoStart = cfg.StartType, cfg.DelayedAutoStart
		if err := s.UpdateConfig(old); err != nil {
			s.Close()
			return err
		}
	} else {
		if s, err = m.CreateService(opt.Role.Service, exe, cfg, args...); err != nil {
			return fmt.Errorf("creating service: %w", err)
		}
	}
	defer s.Close()
	_ = s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 2 * time.Minute},
	}, 24*60*60)
	_ = s.SetRecoveryActionsOnNonCrashFailures(true)
	if err := s.Start(); err != nil {
		return fmt.Errorf("starting service: %w", err)
	}
	if err := waitState(s, svc.Running, 30*time.Second); err != nil {
		return fmt.Errorf("%w; see %s", err, filepath.Join(opt.DataDir, "logs", opt.Role.Service+".log"))
	}
	fmt.Printf("Installed and started the %s service (%s). It starts with Windows.\n", opt.Role.DisplayName, opt.Role.Service)
	fmt.Printf("  Log: %s\n", filepath.Join(opt.DataDir, "logs", opt.Role.Service+".log"))
	return nil
}

func waitState(s *mgr.Service, want svc.State, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		st, err := s.Query()
		if err != nil {
			return err
		}
		if st.State == want {
			return nil
		}
		if want == svc.Running && st.State == svc.Stopped {
			return errors.New("the service stopped right after starting")
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for the service (state %d)", st.State)
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func stopAndWait(s *mgr.Service, timeout time.Duration) error {
	st, err := s.Query()
	if err != nil {
		return err
	}
	if st.State == svc.Stopped {
		return nil
	}
	if st.State != svc.StopPending {
		if _, err := s.Control(svc.Stop); err != nil {
			return err
		}
	}
	return waitState(s, svc.Stopped, timeout)
}

func uninstallService(r role, quiet bool) error {
	m, err := connectManager()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(r.Service)
	if err != nil {
		if !quiet {
			fmt.Printf("The %s service is not installed.\n", r.Service)
		}
		return nil
	}
	defer s.Close()
	fmt.Printf("Stopping %s (game servers are stopped cleanly first)...\n", r.Service)
	_ = stopAndWait(s, 3*time.Minute)
	if err := s.Delete(); err != nil {
		return err
	}
	fmt.Printf("Removed the %s service.\n", r.Service)
	return nil
}

func controlService(r role, action string, quiet bool) error {
	m, err := connectManager()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(r.Service)
	if err != nil {
		if quiet {
			return nil
		}
		return fmt.Errorf("the %s service is not installed (gsagent service install --role %s)", r.Service, r.Name)
	}
	defer s.Close()
	switch action {
	case "status":
		st, err := s.Query()
		if err != nil {
			return err
		}
		names := map[svc.State]string{svc.Stopped: "stopped", svc.StartPending: "starting", svc.StopPending: "stopping", svc.Running: "running"}
		state := names[st.State]
		if state == "" {
			state = fmt.Sprint(st.State)
		}
		fmt.Printf("%s: %s\n", r.Service, state)
		return nil
	case "start":
		if err := s.Start(); err != nil {
			return err
		}
		return waitState(s, svc.Running, 30*time.Second)
	case "stop":
		return stopAndWait(s, 3*time.Minute)
	case "restart":
		if err := stopAndWait(s, 3*time.Minute); err != nil {
			return err
		}
		if err := s.Start(); err != nil {
			return err
		}
		return waitState(s, svc.Running, 30*time.Second)
	}
	return nil
}

// restartRunningServices restarts the installed services that are running,
// after an update replaced the program.
func restartRunningServices() {
	m, err := mgr.Connect()
	if err != nil {
		return
	}
	defer m.Disconnect()
	for _, r := range roles {
		s, err := m.OpenService(r.Service)
		if err != nil {
			continue
		}
		st, err := s.Query()
		if err == nil && st.State == svc.Running {
			fmt.Printf("Restarting %s...\n", r.Service)
			if err := controlService(r, "restart", false); err != nil {
				fmt.Println("warning:", err)
			}
		}
		s.Close()
	}
}

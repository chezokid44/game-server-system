//go:build e2e

// End-to-end tests against the real game downloads. They need internet
// access and take a few minutes: go test -tags e2e -run E2E -v ./internal/servers/
package servers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chezokid44/game-server-system/internal/templates"
)

func e2eManager(t *testing.T) *Manager {
	reg, err := templates.NewRegistry("")
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(t.TempDir(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Shutdown(t.Context()) })
	return m
}

func waitStateTimeout(t *testing.T, s *Server, want State, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st := s.Status()
		if st.State == want {
			return
		}
		if want == StateStopped && st.State == StateNotInstalled {
			break // install failed
		}
		time.Sleep(500 * time.Millisecond)
	}
	dumpLogs(t, s)
	t.Fatalf("state = %s (%s), want %s", s.Status().State, s.Status().LastError, want)
}

func logHas(s *Server, substr string) bool {
	for _, l := range s.Logs(0, 0) {
		if strings.Contains(l.Text, substr) {
			return true
		}
	}
	return false
}

func dumpLogs(t *testing.T, s *Server) {
	for _, l := range s.Logs(150, 0) {
		t.Logf("%s | %s", l.Stream, l.Text)
	}
}

func TestE2EMinecraft(t *testing.T) {
	m := e2eManager(t)
	s, err := m.Create(CreateRequest{Name: "mc", Template: "minecraft-java", Install: true,
		Settings: map[string]string{"accept_eula": "true", "memory_mb": "1024"}})
	if err != nil {
		t.Fatal(err)
	}
	waitStateTimeout(t, s, StateStopped, 5*time.Minute)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	waitStateTimeout(t, s, StateRunning, 5*time.Minute)
	if err := s.SendCommand("list"); err != nil {
		t.Fatal(err)
	}
	info, err := s.Backup("e2e")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("backup %s is %d bytes", info.ID, info.SizeBytes)
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	if code := s.Status().LastExitCode; code == nil || *code != 0 {
		dumpLogs(t, s)
		t.Fatalf("exit code %v", code)
	}
	if err := s.Restore(info.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.filesDir(), "world", "level.dat")); err != nil {
		t.Fatal("world missing after restore")
	}
	dumpLogs(t, s)
}

func TestE2EOpenTTD(t *testing.T) {
	m := e2eManager(t)
	s, err := m.Create(CreateRequest{Name: "ttd", Template: "openttd", Install: true})
	if err != nil {
		t.Fatal(err)
	}
	waitStateTimeout(t, s, StateStopped, 5*time.Minute)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	waitStateTimeout(t, s, StateRunning, time.Minute)
	time.Sleep(15 * time.Second)
	if err := s.SendCommand("getdate"); err != nil {
		dumpLogs(t, s)
		t.Fatalf("console command: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !logHas(s, "Date:") {
		if time.Now().After(deadline) {
			dumpLogs(t, s)
			t.Fatal("no reply to getdate")
		}
		time.Sleep(200 * time.Millisecond)
	}
	if st := s.Status(); st.State != StateRunning {
		dumpLogs(t, s)
		t.Fatalf("not running after 15s: %s %s", st.State, st.LastError)
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	dumpLogs(t, s)
	saves, _ := os.ReadDir(filepath.Join(s.filesDir(), "save"))
	var names []string
	for _, e := range saves {
		names = append(names, e.Name())
	}
	t.Logf("save folder after stop: %s", strings.Join(names, ", "))
	if code := s.Status().LastExitCode; code == nil || *code != 0 {
		t.Fatalf("exit code %v (stop command did not work)", code)
	}
}

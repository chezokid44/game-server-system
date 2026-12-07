package servers

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestOpenTTDJoinPassword(t *testing.T) {
	m, _ := testManager(t, "http://invalid.invalid", "fake")
	tpl, ok := m.Templates().Get("openttd")
	if !ok || !tpl.SupportsPlatform() {
		t.Skip("OpenTTD template not available on this platform")
	}
	const pw = "s3cret pass#1"
	s, err := m.Create(CreateRequest{Name: "ttd", Template: "openttd", Settings: map[string]string{"server_password": pw}})
	if err != nil {
		t.Fatal(err)
	}

	// Status and the JSON the API sends never carry the password.
	st := s.Status()
	if st.Settings["server_password"] != "" || len(st.SecretsSet) != 1 || st.SecretsSet[0] != "server_password" {
		t.Fatalf("status: settings %v, secrets_set %v", st.Settings, st.SecretsSet)
	}
	if b, _ := json.Marshal(st); strings.Contains(string(b), pw) {
		t.Fatalf("status JSON holds the password: %s", b)
	}
	if v, err := s.SecretSetting("server_password"); err != nil || v != pw {
		t.Fatalf("SecretSetting = %q, %v", v, err)
	}
	if _, err := s.SecretSetting("server_name"); !errors.Is(err, ErrNotSecret) {
		t.Fatalf("SecretSetting(server_name) err = %v", err)
	}
	if _, err := s.SecretSetting("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SecretSetting(nope) err = %v", err)
	}

	// It reaches secrets.cfg, which only the agent's user can read.
	if err := s.applyFiles(tpl, s.renderCtx()); err != nil {
		t.Fatal(err)
	}
	secrets := filepath.Join(s.filesDir(), "secrets.cfg")
	cfg := readINI(secrets)
	if cfg["network.server_password"] != pw || cfg["network.admin_password"] == "" {
		t.Fatalf("secrets.cfg: %v", cfg)
	}
	if b, _ := os.ReadFile(filepath.Join(s.filesDir(), "openttd.cfg")); strings.Contains(string(b), pw) {
		t.Fatal("openttd.cfg holds the join password")
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{secrets, filepath.Join(s.dir, "server.json")} {
			if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
				t.Fatalf("%s mode %v, %v", p, fi.Mode().Perm(), err)
			}
		}
	}

	// Removing it clears the value in secrets.cfg.
	empty := ""
	if _, err := m.Update(s.ID(), UpdateRequest{Settings: map[string]*string{"server_password": &empty}}); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(); len(st.SecretsSet) != 0 {
		t.Fatalf("secrets_set after removing: %v", st.SecretsSet)
	}
	if err := s.applyFiles(tpl, s.renderCtx()); err != nil {
		t.Fatal(err)
	}
	if v, ok := readINI(secrets)["network.server_password"]; !ok || v != "" {
		t.Fatalf("server_password after removing = %q (present %v)", v, ok)
	}

	// Line breaks would let a value spill into other config keys.
	bad := "a\nserver_name = x"
	if _, err := m.Update(s.ID(), UpdateRequest{Settings: map[string]*string{"server_password": &bad}}); err == nil {
		t.Fatal("password with a line break accepted")
	}

	// Nothing about it reaches the server log.
	for _, l := range s.logs.tail(100000, 0) {
		if strings.Contains(l.Text, pw) {
			t.Fatalf("log line holds the password: %q", l.Text)
		}
	}
}

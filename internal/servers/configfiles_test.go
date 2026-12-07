package servers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMergeProperties(t *testing.T) {
	p := filepath.Join(t.TempDir(), "server.properties")
	os.WriteFile(p, []byte("#comment\nserver-port=1\nview-distance=10\n"), 0o644)
	if err := mergeProperties(p, map[string]string{"server-port": "25566", "motd": "Hi"}, false); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	want := "#comment\nserver-port=25566\nview-distance=10\nmotd=Hi\n"
	if string(got) != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestMergeINI(t *testing.T) {
	p := filepath.Join(t.TempDir(), "openttd.cfg")
	os.WriteFile(p, []byte("[misc]\nfoo = 1\n\n[network]\nserver_port = 1\nother = x\n\n[gui]\nzoom = 2\n"), 0o644)
	err := mergeINI(p, map[string]string{
		"network.server_port":  "3980",
		"network.server_name":  "Test",
		"gui.autosave_on_exit": "true",
		"newsec.key":           "v",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	s := string(got)
	for _, want := range []string{"server_port = 3980", "server_name = Test", "[newsec]\nkey = v", "autosave_on_exit = true", "other = x", "foo = 1"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in:\n%s", want, s)
		}
	}
	// server_name must land in [network], before [gui].
	if strings.Index(s, "server_name") > strings.Index(s, "[gui]") {
		t.Fatalf("key added to wrong section:\n%s", s)
	}
	// Empty file.
	p2 := filepath.Join(t.TempDir(), "new.cfg")
	if err := mergeINI(p2, map[string]string{"network.a": "1"}, false); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(p2)
	if string(got) != "[network]\na = 1\n" {
		t.Fatalf("got %q", got)
	}
}

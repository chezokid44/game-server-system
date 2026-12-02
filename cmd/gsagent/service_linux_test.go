package main

import (
	"strings"
	"testing"
)

func TestSystemdUnit(t *testing.T) {
	r, _ := findRole("agent")
	unit := systemdUnit(r, "/usr/local/bin/gsagent", serviceOptions{Role: r, DataDir: "/var/lib/game data", Listen: "0.0.0.0:8650", User: "gsagent"})
	for _, want := range []string{
		"User=gsagent\n",
		`ExecStart=/usr/local/bin/gsagent serve --data "/var/lib/game data" --listen 0.0.0.0:8650` + "\n",
		"KillMode=mixed\n",
		"WantedBy=multi-user.target\n",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit lacks %q:\n%s", want, unit)
		}
	}
	r, _ = findRole("relay")
	unit = systemdUnit(r, "/usr/bin/gsagent", serviceOptions{Role: r, DataDir: "/var/lib/gsagent", User: "root"})
	if strings.Contains(unit, "User=") || !strings.Contains(unit, "CAP_NET_BIND_SERVICE") || !strings.Contains(unit, "ExecStart=/usr/bin/gsagent relay --data /var/lib/gsagent\n") {
		t.Errorf("relay unit:\n%s", unit)
	}
}

package servers

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"text/template"
)

// renderContext is the data available to template strings.
type renderContext struct {
	ID        string
	Name      string
	ServerDir string
	DataDir   string
	OS        string
	Arch      string
	Exe       string
	Settings  map[string]string
	Ports     map[string]int
	Vars      map[string]string
	Secret    string
}

// renderCtx builds the render context, taking the server lock.
func (s *Server) renderCtx() renderContext {
	s.mu.Lock()
	defer s.mu.Unlock()
	return newRenderContext(s)
}

// newRenderContext builds the render context. The caller holds s.mu.
func newRenderContext(s *Server) renderContext {
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	vars := map[string]string{}
	for k, v := range s.cfg.Vars {
		vars[k] = v
	}
	settings := map[string]string{}
	for k, v := range s.settings {
		settings[k] = v
	}
	ports := map[string]int{}
	for k, v := range s.cfg.Ports {
		ports[k] = v
	}
	return renderContext{
		ID:        s.cfg.ID,
		Name:      s.cfg.Name,
		ServerDir: s.filesDir(),
		DataDir:   s.dir,
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		Exe:       exe,
		Settings:  settings,
		Ports:     ports,
		Vars:      vars,
		Secret:    s.cfg.Secret,
	}
}

func render(text string, ctx renderContext) (string, error) {
	if !strings.Contains(text, "{{") {
		return text, nil
	}
	t, err := template.New("t").Option("missingkey=zero").Parse(text)
	if err != nil {
		return "", fmt.Errorf("template %q: %w", text, err)
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, ctx); err != nil {
		return "", fmt.Errorf("template %q: %w", text, err)
	}
	return buf.String(), nil
}

// renderWhen evaluates a "when" condition; empty means always.
func renderWhen(when string, ctx renderContext) (bool, error) {
	if strings.TrimSpace(when) == "" {
		return true, nil
	}
	v, err := render(when, ctx)
	if err != nil {
		return false, err
	}
	v = strings.TrimSpace(v)
	return v != "" && v != "false" && v != "<no value>", nil
}

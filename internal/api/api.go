// Package api exposes the agent over HTTP/JSON for the web panel and scripts.
// Every endpoint except /api/v1/health needs a bearer token.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/chezokid44/game-server-system/internal/config"
	"github.com/chezokid44/game-server-system/internal/network"
	"github.com/chezokid44/game-server-system/internal/privnet"
	"github.com/chezokid44/game-server-system/internal/servers"
)

// API serves the agent's HTTP endpoints.
type API struct {
	m       *servers.Manager
	cfg     *config.Store
	net     *network.Service
	version string
	started time.Time
}

// New builds the HTTP handler. netsvc may be nil, which turns off the
// network endpoints.
func New(m *servers.Manager, cfg *config.Store, netsvc *network.Service, version string) http.Handler {
	a := &API{m: m, cfg: cfg, net: netsvc, version: version, started: time.Now()}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", a.health)

	auth := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, a.requireToken(h)) }
	auth("GET /api/v1/system", a.system)
	auth("GET /api/v1/templates", a.listTemplates)
	auth("GET /api/v1/templates/{id}", a.getTemplate)
	auth("POST /api/v1/templates/reload", a.reloadTemplates)

	auth("GET /api/v1/browse", a.browse)
	auth("POST /api/v1/detect", a.detect)

	auth("GET /api/v1/servers", a.listServers)
	auth("POST /api/v1/servers", a.createServer)
	auth("GET /api/v1/servers/{id}", a.getServer)
	auth("PATCH /api/v1/servers/{id}", a.updateServer)
	auth("DELETE /api/v1/servers/{id}", a.deleteServer)
	auth("GET /api/v1/servers/{id}/secrets/{key}", a.getSecret)
	auth("POST /api/v1/servers/{id}/install", a.action(func(s *servers.Server) error { return s.Install() }))
	auth("POST /api/v1/servers/{id}/cancel", a.action(func(s *servers.Server) error { return s.Cancel() }))
	auth("POST /api/v1/servers/{id}/start", a.action(func(s *servers.Server) error { return s.Start() }))
	auth("POST /api/v1/servers/{id}/stop", a.stopServer)
	auth("POST /api/v1/servers/{id}/restart", a.restartServer)
	auth("POST /api/v1/servers/{id}/kill", a.action(func(s *servers.Server) error { return s.Kill() }))
	auth("POST /api/v1/servers/{id}/command", a.sendCommand)
	auth("GET /api/v1/servers/{id}/logs", a.getLogs)
	auth("GET /api/v1/servers/{id}/logs/stream", a.streamLogs)

	auth("GET /api/v1/servers/{id}/saves", a.listSaves)
	auth("POST /api/v1/servers/{id}/saves", a.uploadSave)
	auth("POST /api/v1/servers/{id}/saves/backup", a.backupSave)
	auth("GET /api/v1/servers/{id}/saves/{save}", a.getSave)
	auth("GET /api/v1/servers/{id}/saves/{save}/download", a.downloadSave)
	auth("POST /api/v1/servers/{id}/saves/{save}/restore", a.restoreSave)
	auth("DELETE /api/v1/servers/{id}/saves/{save}", a.deleteSave)

	auth("GET /api/v1/network", a.getNetwork)
	auth("PUT /api/v1/network", a.putNetwork)
	auth("POST /api/v1/network/{provider}/up", a.networkUp)
	auth("POST /api/v1/network/{provider}/down", a.networkDown)

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
	return a.cors(logRequests(mux))
}

// ---- middleware ----

func (a *API) requireToken(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := ""
		if v := r.Header.Get("Authorization"); strings.HasPrefix(v, "Bearer ") {
			token = strings.TrimSpace(strings.TrimPrefix(v, "Bearer "))
		} else if r.Method == http.MethodGet && (strings.HasSuffix(r.URL.Path, "/stream") || strings.HasSuffix(r.URL.Path, "/download")) {
			// Browsers cannot set headers on EventSource or plain download
			// links, so these two read-only endpoints also accept a query token.
			token = r.URL.Query().Get("access_token")
		}
		if _, ok := a.cfg.Authenticate(token); !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="gsagent"`)
			writeError(w, http.StatusUnauthorized, "missing or invalid API token")
			return
		}
		h.ServeHTTP(w, r)
	})
}

func (a *API) cors(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			allowed := false
			for _, o := range a.cfg.Get().AllowedOrigins {
				if o == "*" || strings.EqualFold(o, origin) {
					allowed = true
				}
			}
			if allowed {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Vary", "Origin")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Max-Age", "600")
			}
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func logRequests(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		h.ServeHTTP(rec, r)
		if r.URL.Path != "/api/v1/health" {
			log.Printf("%s %s %d %s", r.Method, r.URL.Path, rec.status, time.Since(start).Round(time.Millisecond))
		}
	})
}

// ---- helpers ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, servers.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, servers.ErrBusy), errors.Is(err, servers.ErrRunning),
		errors.Is(err, servers.ErrNotRunning), errors.Is(err, servers.ErrNotInstalled),
		errors.Is(err, servers.ErrExistingInstall):
		writeError(w, http.StatusConflict, err.Error())
	default:
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "upload is too large")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
	}
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func (a *API) server(w http.ResponseWriter, r *http.Request) (*servers.Server, bool) {
	s, err := a.m.Get(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return nil, false
	}
	return s, true
}

// ---- system and templates ----

func (a *API) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": a.version})
}

func (a *API) system(w http.ResponseWriter, r *http.Request) {
	host, _ := os.Hostname()
	writeJSON(w, http.StatusOK, map[string]any{
		"version":        a.version,
		"hostname":       host,
		"os":             runtime.GOOS,
		"arch":           runtime.GOARCH,
		"cpus":           runtime.NumCPU(),
		"data_dir":       a.m.DataDir(),
		"uptime_seconds": int64(time.Since(a.started).Seconds()),
		"servers":        len(a.m.List()),
	})
}

func (a *API) listTemplates(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.m.Templates().List())
}

func (a *API) getTemplate(w http.ResponseWriter, r *http.Request) {
	t, ok := a.m.Templates().Get(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "unknown template")
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (a *API) reloadTemplates(w http.ResponseWriter, r *http.Request) {
	if err := a.m.Templates().Reload(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": len(a.m.Templates().List())})
}

// ---- existing installs ----

func (a *API) browse(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, servers.Browse(r.URL.Query().Get("path")))
}

func (a *API) detect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	d, err := a.m.Detect(req.Path)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// ---- servers ----

// serverStatus is a server's status plus the addresses players connect to.
type serverStatus struct {
	servers.Status
	Addresses []network.ConnectAddress `json:"addresses"`
}

func (a *API) status(r *http.Request, s *servers.Server) serverStatus {
	st := serverStatus{Status: s.Status(), Addresses: []network.ConnectAddress{}}
	if a.net != nil {
		st.Addresses = a.net.ServerAddresses(r.Context(), st.Status)
	}
	return st
}

func (a *API) listServers(w http.ResponseWriter, r *http.Request) {
	out := []serverStatus{}
	for _, s := range a.m.List() {
		out = append(out, a.status(r, s))
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) createServer(w http.ResponseWriter, r *http.Request) {
	var req servers.CreateRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	s, err := a.m.Create(req)
	if err != nil && s == nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, a.status(r, s))
}

func (a *API) getServer(w http.ResponseWriter, r *http.Request) {
	if s, ok := a.server(w, r); ok {
		writeJSON(w, http.StatusOK, a.status(r, s))
	}
}

func (a *API) updateServer(w http.ResponseWriter, r *http.Request) {
	var req servers.UpdateRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	s, err := a.m.Update(r.PathValue("id"), req)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.status(r, s))
}

// getSecret returns one password setting, which server status leaves out.
func (a *API) getSecret(w http.ResponseWriter, r *http.Request) {
	s, ok := a.server(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	v, err := s.SecretSetting(key)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"key": key, "value": v})
}

func (a *API) deleteServer(w http.ResponseWriter, r *http.Request) {
	if err := a.m.Delete(r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) action(fn func(*servers.Server) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s, ok := a.server(w, r)
		if !ok {
			return
		}
		if err := fn(s); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, a.status(r, s))
	}
}

// stopServer stops in the background by default and returns 202 with state
// "stopping". Pass ?wait=true to block until the server has stopped.
func (a *API) stopServer(w http.ResponseWriter, r *http.Request) {
	s, ok := a.server(w, r)
	if !ok {
		return
	}
	st := s.Status().State
	if st != servers.StateStarting && st != servers.StateRunning && st != servers.StateStopping && st != servers.StateCrashed {
		writeErr(w, servers.ErrNotRunning)
		return
	}
	if r.URL.Query().Get("wait") == "true" {
		if err := s.Stop(); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, a.status(r, s))
		return
	}
	go func() {
		if err := s.Stop(); err != nil && !errors.Is(err, servers.ErrNotRunning) {
			log.Printf("stop %s: %v", s.ID(), err)
		}
	}()
	time.Sleep(50 * time.Millisecond) // let the state change land in the reply
	writeJSON(w, http.StatusAccepted, a.status(r, s))
}

func (a *API) restartServer(w http.ResponseWriter, r *http.Request) {
	s, ok := a.server(w, r)
	if !ok {
		return
	}
	st := s.Status().State
	if st == servers.StateStarting || st == servers.StateRunning {
		if err := s.Stop(); err != nil {
			writeErr(w, err)
			return
		}
	}
	if err := s.Start(); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, a.status(r, s))
}

func (a *API) sendCommand(w http.ResponseWriter, r *http.Request) {
	s, ok := a.server(w, r)
	if !ok {
		return
	}
	var req struct {
		Command string `json:"command"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(req.Command) == "" {
		writeError(w, http.StatusBadRequest, "command is required")
		return
	}
	if err := s.SendCommand(req.Command); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "sent"})
}

func (a *API) getLogs(w http.ResponseWriter, r *http.Request) {
	s, ok := a.server(w, r)
	if !ok {
		return
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	if n <= 0 {
		n = 200
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	writeJSON(w, http.StatusOK, s.Logs(n, after))
}

// streamLogs sends console lines as Server-Sent Events. It first replays the
// last ?lines= lines (default 100).
func (a *API) streamLogs(w http.ResponseWriter, r *http.Request) {
	s, ok := a.server(w, r)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}
	ch, unsubscribe := s.Subscribe()
	defer unsubscribe()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	n, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	if n <= 0 {
		n = 100
	}
	var last int64
	send := func(l servers.LogLine) {
		if l.Seq <= last {
			return
		}
		last = l.Seq
		data, _ := json.Marshal(l)
		fmt.Fprintf(w, "id: %d\nevent: log\ndata: %s\n\n", l.Seq, data)
	}
	for _, l := range s.Logs(n, 0) {
		send(l)
	}
	flusher.Flush()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case l := <-ch:
			send(l)
			flusher.Flush()
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// ---- saves ----

func (a *API) listSaves(w http.ResponseWriter, r *http.Request) {
	s, ok := a.server(w, r)
	if !ok {
		return
	}
	saves, err := s.ListSaves()
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saves)
}

// uploadSave accepts multipart/form-data with a "file" part (and optional
// "name" part before it), or a raw body with ?filename= and optional ?name=.
func (a *API) uploadSave(w http.ResponseWriter, r *http.Request) {
	s, ok := a.server(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, int64(a.cfg.Get().MaxUploadMB)<<20)
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct != "multipart/form-data" {
		filename := r.URL.Query().Get("filename")
		if filename == "" {
			writeError(w, http.StatusBadRequest, "send multipart/form-data with a file field, or a raw body with ?filename=")
			return
		}
		info, err := s.UploadSave(r.URL.Query().Get("name"), filename, r.Body)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, info)
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeErr(w, err)
		return
	}
	name := ""
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		switch part.FormName() {
		case "name":
			b, _ := io.ReadAll(io.LimitReader(part, 200))
			name = strings.TrimSpace(string(b))
		case "file":
			info, err := s.UploadSave(name, part.FileName(), part)
			if err != nil {
				writeErr(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, info)
			return
		}
	}
	writeError(w, http.StatusBadRequest, "no file field in upload")
}

func (a *API) backupSave(w http.ResponseWriter, r *http.Request) {
	s, ok := a.server(w, r)
	if !ok {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if r.ContentLength > 0 {
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
	}
	info, err := s.Backup(req.Name)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, info)
}

func (a *API) getSave(w http.ResponseWriter, r *http.Request) {
	s, ok := a.server(w, r)
	if !ok {
		return
	}
	info, err := s.GetSave(r.PathValue("save"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (a *API) downloadSave(w http.ResponseWriter, r *http.Request) {
	s, ok := a.server(w, r)
	if !ok {
		return
	}
	p, info, err := s.SaveFile(r.PathValue("save"))
	if err != nil {
		writeErr(w, err)
		return
	}
	f, err := os.Open(p)
	if err != nil {
		writeErr(w, err)
		return
	}
	defer f.Close()
	st, _ := f.Stat()
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": info.Filename}))
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, info.Filename, st.ModTime(), f)
}

func (a *API) restoreSave(w http.ResponseWriter, r *http.Request) {
	s, ok := a.server(w, r)
	if !ok {
		return
	}
	if err := s.Restore(r.PathValue("save")); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.status(r, s))
}

func (a *API) deleteSave(w http.ResponseWriter, r *http.Request) {
	s, ok := a.server(w, r)
	if !ok {
		return
	}
	if err := s.DeleteSave(r.PathValue("save")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- network ----

func (a *API) needNet(w http.ResponseWriter) bool {
	if a.net == nil {
		writeError(w, http.StatusNotImplemented, "networking is not available on this agent")
		return false
	}
	return true
}

func (a *API) getNetwork(w http.ResponseWriter, r *http.Request) {
	if a.needNet(w) {
		writeJSON(w, http.StatusOK, a.net.Status(r.Context()))
	}
}

func (a *API) putNetwork(w http.ResponseWriter, r *http.Request) {
	if !a.needNet(w) {
		return
	}
	var u network.Update
	if err := decode(r, &u); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.net.Update(u); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, a.net.Status(r.Context()))
}

func (a *API) networkUp(w http.ResponseWriter, r *http.Request) {
	if !a.needNet(w) {
		return
	}
	var o privnet.UpOptions
	if r.ContentLength != 0 {
		if err := decode(r, &o); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	res, err := a.net.Up(r.Context(), r.PathValue("provider"), o)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "output": res.Output})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *API) networkDown(w http.ResponseWriter, r *http.Request) {
	if !a.needNet(w) {
		return
	}
	if err := a.net.Down(r.Context(), r.PathValue("provider")); err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Package panel is the admin web panel. It serves a browser UI and a small
// JSON API for signing in and managing hosts, and forwards server requests to
// one or more gsagent APIs. Agent tokens stay on the panel and never reach
// the browser.
//
// The panel runs inside "gsagent serve" (managing that agent, plus any others
// added) or on its own with "gsagent panel" (for a cloud VM or another
// machine on the network).
package panel

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"
)

//go:embed web
var webFS embed.FS

const (
	sessionCookie = "gs_panel_session"
	// csrfHeader must be on every state-changing request. Browsers only let a
	// page on another site set custom headers after a CORS preflight, which
	// the panel never approves.
	csrfHeader = "X-Panel-Request"
)

// Options configures a Panel.
type Options struct {
	Store   *Store
	Version string
	// Local, when set, is the agent API handler of the gsagent process the
	// panel runs in, and LocalToken a token it accepts. It appears as the
	// host "This machine".
	Local      http.Handler
	LocalToken string
	LocalName  string
	// SetupCode, when there are no users yet, must be entered to create the
	// first one. Empty disables browser setup.
	SetupCode string
}

// Panel is the web panel's HTTP handler.
type Panel struct {
	opt   Options
	store *Store
	mux   *http.ServeMux

	mu       sync.Mutex
	sessions map[string]*session
	failures map[string]*failure
	proxies  map[string]*cachedProxy
}

type session struct {
	user    string
	expires time.Time
}

type failure struct {
	count int
	last  time.Time
}

type cachedProxy struct {
	key    string
	proxy  *httputil.ReverseProxy
	client *http.Client
}

// New builds the panel handler.
func New(opt Options) *Panel {
	p := &Panel{
		opt:      opt,
		store:    opt.Store,
		mux:      http.NewServeMux(),
		sessions: map[string]*session{},
		failures: map[string]*failure{},
		proxies:  map[string]*cachedProxy{},
	}
	m := p.mux
	m.HandleFunc("GET /panel/api/session", p.getSession)
	m.HandleFunc("POST /panel/api/setup", p.setup)
	m.HandleFunc("POST /panel/api/login", p.login)
	m.HandleFunc("POST /panel/api/logout", p.logout)

	auth := func(pattern string, h http.HandlerFunc) { m.Handle(pattern, p.requireUser(h)) }
	auth("POST /panel/api/account/password", p.changePassword)
	auth("GET /panel/api/users", p.listUsers)
	auth("POST /panel/api/users", p.addUser)
	auth("DELETE /panel/api/users/{name}", p.removeUser)
	auth("GET /panel/api/agents", p.listAgents)
	auth("POST /panel/api/agents", p.addAgent)
	auth("PATCH /panel/api/agents/{agent}", p.updateAgent)
	auth("DELETE /panel/api/agents/{agent}", p.removeAgent)
	auth("/panel/api/agents/{agent}/api/v1/{rest...}", p.proxyAgent)
	m.HandleFunc("/panel/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})

	static, _ := fs.Sub(webFS, "web")
	files := http.FileServer(http.FS(static))
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w)
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if r.URL.Path != "/" && !strings.HasPrefix(r.URL.Path, "/assets/") {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
	go p.sweep()
	return p
}

func (p *Panel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mux.ServeHTTP(w, r)
}

func setSecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
}

// sweep drops expired sessions and old login failures.
func (p *Panel) sweep() {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for range t.C {
		now := time.Now()
		p.mu.Lock()
		for k, s := range p.sessions {
			if now.After(s.expires) {
				delete(p.sessions, k)
			}
		}
		for k, f := range p.failures {
			if now.Sub(f.last) > lockout {
				delete(p.failures, k)
			}
		}
		p.mu.Unlock()
	}
}

// ---- helpers ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// ---- sessions ----

func (p *Panel) sessionTTL() time.Duration {
	h := p.store.Get().SessionHours
	if h <= 0 {
		h = 7 * 24
	}
	return time.Duration(h) * time.Hour
}

func (p *Panel) startSession(w http.ResponseWriter, r *http.Request, user string) {
	token := randomToken(32)
	ttl := p.sessionTTL()
	p.mu.Lock()
	p.sessions[token] = &session{user: user, expires: time.Now().Add(ttl)}
	p.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: isHTTPS(r), MaxAge: int(ttl.Seconds()),
	})
}

// currentUser returns the signed-in user and refreshes the session's expiry.
func (p *Panel) currentUser(r *http.Request) (string, string, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return "", "", false
	}
	p.mu.Lock()
	s, ok := p.sessions[c.Value]
	if ok && time.Now().After(s.expires) {
		delete(p.sessions, c.Value)
		ok = false
	}
	p.mu.Unlock()
	if !ok {
		return "", "", false
	}
	if !p.store.HasUser(s.user) { // removed by another admin or the CLI
		p.endSessionsFor(s.user, "")
		return "", "", false
	}
	p.mu.Lock()
	s.expires = time.Now().Add(p.sessionTTL())
	p.mu.Unlock()
	return s.user, c.Value, true
}

// endSessionsFor signs a user out everywhere except the session keep.
func (p *Panel) endSessionsFor(user, keep string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, s := range p.sessions {
		if strings.EqualFold(s.user, user) && k != keep {
			delete(p.sessions, k)
		}
	}
}

type ctxKey struct{}

func userFrom(r *http.Request) string {
	u, _ := r.Context().Value(ctxKey{}).(string)
	return u
}

func sessionFrom(r *http.Request) string {
	c, _ := r.Cookie(sessionCookie)
	if c == nil {
		return ""
	}
	return c.Value
}

func (p *Panel) requireUser(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, _, ok := p.currentUser(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "please sign in")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get(csrfHeader) == "" {
			writeError(w, http.StatusForbidden, "missing "+csrfHeader+" header")
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, user)))
	})
}

// requireCSRF guards the pre-login endpoints that change state.
func requireCSRF(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get(csrfHeader) == "" {
		writeError(w, http.StatusForbidden, "missing "+csrfHeader+" header")
		return false
	}
	return true
}

// ---- sign-in ----

const (
	maxFailures = 5
	lockout     = 5 * time.Minute
)

func (p *Panel) getSession(w http.ResponseWriter, r *http.Request) {
	user, _, ok := p.currentUser(r)
	out := map[string]any{
		"version":       p.opt.Version,
		"setup_needed":  len(p.store.Get().Users) == 0,
		"setup_allowed": p.opt.SetupCode != "",
		"signed_in":     ok,
	}
	if ok {
		out["user"] = user
	}
	writeJSON(w, http.StatusOK, out)
}

func (p *Panel) setup(w http.ResponseWriter, r *http.Request) {
	if !requireCSRF(w, r) {
		return
	}
	var req struct {
		Code     string `json:"code"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(p.store.Get().Users) > 0 {
		writeError(w, http.StatusConflict, "the panel is already set up; sign in instead")
		return
	}
	if !p.allowAttempt(w, r) {
		return
	}
	if p.opt.SetupCode == "" || normalizeCode(req.Code) != normalizeCode(p.opt.SetupCode) {
		p.recordFailure(r)
		writeError(w, http.StatusUnauthorized, "wrong setup code; it is printed in the console where gsagent is running")
		return
	}
	if err := p.store.AddUser(req.Username, req.Password); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	p.clearFailures(r)
	log.Printf("panel: first user %q created", req.Username)
	user, _ := p.store.CheckPassword(req.Username, req.Password)
	p.startSession(w, r, user)
	writeJSON(w, http.StatusOK, map[string]any{"user": user})
}

func (p *Panel) allowAttempt(w http.ResponseWriter, r *http.Request) bool {
	p.mu.Lock()
	f := p.failures[clientIP(r)]
	blocked := f != nil && f.count >= maxFailures && time.Since(f.last) < lockout
	p.mu.Unlock()
	if blocked {
		writeError(w, http.StatusTooManyRequests, "too many failed attempts; try again in a few minutes")
	}
	return !blocked
}

func (p *Panel) recordFailure(r *http.Request) {
	ip := clientIP(r)
	p.mu.Lock()
	defer p.mu.Unlock()
	f := p.failures[ip]
	if f == nil || time.Since(f.last) > lockout {
		f = &failure{}
		p.failures[ip] = f
	}
	f.count++
	f.last = time.Now()
}

func (p *Panel) clearFailures(r *http.Request) {
	p.mu.Lock()
	delete(p.failures, clientIP(r))
	p.mu.Unlock()
}

func (p *Panel) login(w http.ResponseWriter, r *http.Request) {
	if !requireCSRF(w, r) {
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !p.allowAttempt(w, r) {
		return
	}
	user, ok := p.store.CheckPassword(req.Username, req.Password)
	if !ok {
		p.recordFailure(r)
		log.Printf("panel: failed sign-in for %q from %s", req.Username, clientIP(r))
		writeError(w, http.StatusUnauthorized, "wrong username or password")
		return
	}
	p.clearFailures(r)
	p.startSession(w, r, user)
	writeJSON(w, http.StatusOK, map[string]any{"user": user})
}

func (p *Panel) logout(w http.ResponseWriter, r *http.Request) {
	if !requireCSRF(w, r) {
		return
	}
	if tok := sessionFrom(r); tok != "" {
		p.mu.Lock()
		delete(p.sessions, tok)
		p.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: isHTTPS(r), MaxAge: -1})
	w.WriteHeader(http.StatusNoContent)
}

// ---- users ----

func (p *Panel) changePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	user := userFrom(r)
	if _, ok := p.store.CheckPassword(user, req.Current); !ok {
		writeError(w, http.StatusBadRequest, "current password is wrong")
		return
	}
	if err := p.store.SetPassword(user, req.New); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	p.endSessionsFor(user, sessionFrom(r))
	w.WriteHeader(http.StatusNoContent)
}

func (p *Panel) listUsers(w http.ResponseWriter, r *http.Request) {
	type out struct {
		Username  string    `json:"username"`
		CreatedAt time.Time `json:"created_at"`
	}
	list := []out{}
	for _, u := range p.store.Get().Users {
		list = append(list, out{u.Username, u.CreatedAt})
	}
	writeJSON(w, http.StatusOK, list)
}

func (p *Panel) addUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := p.store.AddUser(req.Username, req.Password); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrUserExists) {
			status = http.StatusConflict
		}
		writeError(w, status, err.Error())
		return
	}
	log.Printf("panel: %s added user %q", userFrom(r), req.Username)
	writeJSON(w, http.StatusCreated, map[string]string{"username": strings.TrimSpace(req.Username)})
}

func (p *Panel) removeUser(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := p.store.RemoveUser(name); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrNoUser) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	p.endSessionsFor(name, "")
	log.Printf("panel: %s removed user %q", userFrom(r), name)
	w.WriteHeader(http.StatusNoContent)
}

// ---- agents ----

// agentView is an agent as the browser sees it: no token.
type agentView struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	URL         string          `json:"url,omitempty"`
	Local       bool            `json:"local"`
	InsecureTLS bool            `json:"insecure_tls,omitempty"`
	Online      bool            `json:"online"`
	Error       string          `json:"error,omitempty"`
	System      json.RawMessage `json:"system,omitempty"`
}

// agents returns all agents, the local one first.
func (p *Panel) agents() []Agent {
	var list []Agent
	if p.opt.Local != nil {
		name := p.opt.LocalName
		if name == "" {
			name = "This machine"
		}
		list = append(list, Agent{ID: LocalAgentID, Name: name, Token: p.opt.LocalToken})
	}
	return append(list, p.store.Get().Agents...)
}

func (p *Panel) agent(id string) (Agent, bool) {
	for _, a := range p.agents() {
		if a.ID == id {
			return a, true
		}
	}
	return Agent{}, false
}

// conn returns the cached reverse proxy and client for an agent.
func (p *Panel) conn(a Agent) *cachedProxy {
	key := a.URL + "\x00" + a.Token + fmt.Sprint(a.InsecureTLS)
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.proxies[a.ID]; ok && c.key == key {
		return c
	}
	var transport http.RoundTripper
	target := &url.URL{Scheme: "http", Host: "agent.local"}
	if a.ID == LocalAgentID && p.opt.Local != nil {
		transport = handlerTransport{h: p.opt.Local}
	} else {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.ResponseHeaderTimeout = 2 * time.Minute
		if a.InsecureTLS {
			t.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // the admin asked for it (self-signed agent certificate)
		}
		transport = t
		if u, err := url.Parse(a.URL); err == nil {
			target = u
		}
	}
	token := a.Token
	rp := &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = target.Scheme
			pr.Out.URL.Host = target.Host
			pr.Out.Host = target.Host
			pr.Out.URL.Path = path.Join("/", target.Path, "api/v1", pr.In.PathValue("rest"))
			pr.Out.URL.RawPath = ""
			q := pr.Out.URL.Query()
			q.Del("access_token")
			pr.Out.URL.RawQuery = q.Encode()
			for _, h := range []string{"Cookie", "Origin", "Referer", csrfHeader, "Authorization"} {
				pr.Out.Header.Del(h)
			}
			pr.Out.Header.Set("Authorization", "Bearer "+token)
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Set-Cookie")
			resp.Header.Del("Access-Control-Allow-Origin")
			if resp.StatusCode == http.StatusUnauthorized {
				// The agent rejected the panel's stored token. Don't pass a 401
				// on, or the browser would think the admin was signed out.
				resp.StatusCode = http.StatusBadGateway
				resp.Status = "502 Bad Gateway"
				body := `{"error":"this host rejected the panel's API token; update it on the Hosts page"}`
				resp.Body.Close()
				resp.Body = io.NopCloser(strings.NewReader(body))
				resp.ContentLength = int64(len(body))
				resp.Header.Set("Content-Length", fmt.Sprint(len(body)))
				resp.Header.Set("Content-Type", "application/json")
				resp.Header.Del("WWW-Authenticate")
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				return
			}
			writeError(w, http.StatusBadGateway, "cannot reach host "+a.Name+": "+err.Error())
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
	c := &cachedProxy{key: key, proxy: rp, client: &http.Client{Transport: transport, Timeout: 6 * time.Second}}
	p.proxies[a.ID] = c
	return c
}

func (p *Panel) proxyAgent(w http.ResponseWriter, r *http.Request) {
	a, ok := p.agent(r.PathValue("agent"))
	if !ok {
		writeError(w, http.StatusNotFound, "unknown host")
		return
	}
	for _, seg := range strings.Split(r.PathValue("rest"), "/") {
		if seg == ".." || seg == "." {
			writeError(w, http.StatusBadRequest, "bad path")
			return
		}
	}
	p.conn(a).proxy.ServeHTTP(w, r)
}

// probe calls an agent's /api/v1/system.
func (p *Panel) probe(ctx context.Context, a Agent) (json.RawMessage, error) {
	c := p.conn(a)
	base := strings.TrimRight(a.URL, "/")
	if a.ID == LocalAgentID {
		base = "http://agent.local"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/system", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.Token)
	resp, err := c.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("cannot connect: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, errors.New("the API token was rejected")
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("unexpected reply %s (is this a gsagent address?)", resp.Status)
	}
	var check map[string]any
	if json.Unmarshal(body, &check) != nil || check["version"] == nil {
		return nil, errors.New("the reply was not from gsagent")
	}
	return body, nil
}

func (p *Panel) view(ctx context.Context, a Agent) agentView {
	v := agentView{ID: a.ID, Name: a.Name, URL: a.URL, Local: a.ID == LocalAgentID, InsecureTLS: a.InsecureTLS}
	sys, err := p.probe(ctx, a)
	if err != nil {
		v.Error = err.Error()
	} else {
		v.Online, v.System = true, sys
	}
	return v
}

func (p *Panel) listAgents(w http.ResponseWriter, r *http.Request) {
	list := p.agents()
	out := make([]agentView, len(list))
	var wg sync.WaitGroup
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	for i, a := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = p.view(ctx, a)
		}()
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, out)
}

func (p *Panel) addAgent(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name        string `json:"name"`
		URL         string `json:"url"`
		Token       string `json:"token"`
		InsecureTLS bool   `json:"insecure_tls"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	u, err := NormalizeAgentURL(req.URL)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.Token) == "" {
		writeError(w, http.StatusBadRequest, "name, address and API token are required")
		return
	}
	a := Agent{ID: "new-" + randomToken(6), Name: req.Name, URL: u, Token: strings.TrimSpace(req.Token), InsecureTLS: req.InsecureTLS}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	_, err = p.probe(ctx, a)
	p.mu.Lock()
	delete(p.proxies, a.ID)
	p.mu.Unlock()
	if err != nil {
		writeError(w, http.StatusBadRequest, "could not add host: "+err.Error())
		return
	}
	saved, err := p.store.AddAgent(a)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	log.Printf("panel: %s added host %q (%s)", userFrom(r), saved.Name, saved.URL)
	writeJSON(w, http.StatusCreated, p.view(r.Context(), saved))
}

func (p *Panel) updateAgent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("agent")
	if id == LocalAgentID {
		writeError(w, http.StatusBadRequest, "this machine's host can't be edited")
		return
	}
	var req struct {
		Name        *string `json:"name"`
		URL         *string `json:"url"`
		Token       *string `json:"token"`
		InsecureTLS *bool   `json:"insecure_tls"`
	}
	if err := decode(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a, err := p.store.UpdateAgent(id, req.Name, req.URL, req.Token, req.InsecureTLS)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrNoAgent) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, p.view(r.Context(), a))
}

func (p *Panel) removeAgent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("agent")
	if id == LocalAgentID {
		writeError(w, http.StatusBadRequest, "this machine's host can't be removed")
		return
	}
	if err := p.store.RemoveAgent(id); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	p.mu.Lock()
	delete(p.proxies, id)
	p.mu.Unlock()
	log.Printf("panel: %s removed host %q", userFrom(r), id)
	w.WriteHeader(http.StatusNoContent)
}

// NewSetupCode returns a short random code for first-run setup, like
// "K7QM-3XPA".
func NewSetupCode() string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	out := make([]byte, 0, 9)
	for i, c := range b {
		if i == 4 {
			out = append(out, '-')
		}
		out = append(out, alphabet[int(c)%len(alphabet)])
	}
	return string(out)
}

func normalizeCode(c string) string {
	return strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(c)))
}

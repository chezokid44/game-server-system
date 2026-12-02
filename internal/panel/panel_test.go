package panel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chezokid44/game-server-system/internal/api"
	"github.com/chezokid44/game-server-system/internal/config"
	"github.com/chezokid44/game-server-system/internal/servers"
	"github.com/chezokid44/game-server-system/internal/templates"
)

func TestMain(m *testing.M) {
	pbkdf2Iterations = 1000 // keep tests fast
	os.Exit(m.Run())
}

// newAgent starts an agent API with one test template and returns its
// handler, config store and an API token.
func newAgent(t *testing.T) (http.Handler, *config.Store, string) {
	t.Helper()
	data := t.TempDir()
	store, err := config.Load(data)
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateToken("test")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(data, "templates"), 0o755)
	os.WriteFile(filepath.Join(data, "templates", "t.json"), []byte(`{"id":"t","name":"Test Game",
	  "settings":[{"key":"motd","default":"x"}],
	  "ports":[{"name":"game","default":42000}],
	  "start":{"command":"does-not-matter"},
	  "saves":{"dir":"world","file_extensions":[".sav"]}}`), 0o644)
	reg, err := templates.NewRegistry(filepath.Join(data, "templates"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := servers.NewManager(data, reg)
	if err != nil {
		t.Fatal(err)
	}
	return api.New(m, store, nil, "test"), store, token
}

type client struct {
	t    *testing.T
	base string
	c    *http.Client
}

func newClient(t *testing.T, base string) *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: t, base: base, c: &http.Client{Jar: jar}}
}

func (c *client) do(method, path string, body any, csrf bool) (*http.Response, []byte) {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if csrf {
		req.Header.Set(csrfHeader, "1")
	}
	resp, err := c.c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp, out
}

func expect(t *testing.T, resp *http.Response, body []byte, want int) {
	t.Helper()
	if resp.StatusCode != want {
		t.Fatalf("%s %s: got %d want %d: %s", resp.Request.Method, resp.Request.URL.Path, resp.StatusCode, want, body)
	}
}

// setupPanel runs a panel inside a "gsagent serve"-like mux.
func setupPanel(t *testing.T) (*httptest.Server, *Store) {
	t.Helper()
	agentH, agentStore, _ := newAgent(t)
	localToken, err := agentStore.EphemeralToken("web panel")
	if err != nil {
		t.Fatal(err)
	}
	ps, err := LoadStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := New(Options{Store: ps, Version: "test", Local: agentH, LocalToken: localToken, SetupCode: "ABCD-2345"})
	mux := http.NewServeMux()
	mux.Handle("/api/", agentH)
	mux.Handle("/", p)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, ps
}

func signedIn(t *testing.T) (*httptest.Server, *client, *Store) {
	srv, ps := setupPanel(t)
	if err := ps.AddUser("admin", "correct horse"); err != nil {
		t.Fatal(err)
	}
	c := newClient(t, srv.URL)
	resp, body := c.do("POST", "/panel/api/login", map[string]string{"username": "Admin", "password": "correct horse"}, true)
	expect(t, resp, body, 200)
	return srv, c, ps
}

func TestSetupFlow(t *testing.T) {
	srv, ps := setupPanel(t)
	c := newClient(t, srv.URL)
	resp, body := c.do("GET", "/panel/api/session", nil, false)
	expect(t, resp, body, 200)
	if !strings.Contains(string(body), `"setup_needed":true`) {
		t.Fatalf("session: %s", body)
	}
	// No CSRF header.
	resp, body = c.do("POST", "/panel/api/setup", map[string]string{"code": "ABCD-2345", "username": "admin", "password": "longenough"}, false)
	expect(t, resp, body, 403)
	resp, body = c.do("POST", "/panel/api/setup", map[string]string{"code": "WRONG", "username": "admin", "password": "longenough"}, true)
	expect(t, resp, body, 401)
	resp, body = c.do("POST", "/panel/api/setup", map[string]string{"code": "abcd2345", "username": "admin", "password": "short"}, true)
	expect(t, resp, body, 400)
	resp, body = c.do("POST", "/panel/api/setup", map[string]string{"code": "abcd 2345", "username": "admin", "password": "longenough"}, true)
	expect(t, resp, body, 200)
	resp, body = c.do("GET", "/panel/api/session", nil, false)
	if !strings.Contains(string(body), `"user":"admin"`) {
		t.Fatalf("not signed in after setup: %s", body)
	}
	resp, body = c.do("POST", "/panel/api/setup", map[string]string{"code": "ABCD-2345", "username": "evil", "password": "longenough"}, true)
	expect(t, resp, body, 409)
	if len(ps.Get().Users) != 1 {
		t.Fatal("setup created a second user")
	}
}

func TestLoginAndLockout(t *testing.T) {
	srv, ps := setupPanel(t)
	ps.AddUser("admin", "correct horse")
	c := newClient(t, srv.URL)
	resp, body := c.do("GET", "/panel/api/agents", nil, false)
	expect(t, resp, body, 401)
	for i := 0; i < maxFailures; i++ {
		resp, body = c.do("POST", "/panel/api/login", map[string]string{"username": "admin", "password": "nope"}, true)
		expect(t, resp, body, 401)
	}
	resp, body = c.do("POST", "/panel/api/login", map[string]string{"username": "admin", "password": "correct horse"}, true)
	expect(t, resp, body, 429)
}

func TestSessionAndCSRF(t *testing.T) {
	_, c, ps := signedIn(t)
	resp, body := c.do("GET", "/panel/api/users", nil, false)
	expect(t, resp, body, 200)
	// State-changing calls need the CSRF header, even when signed in.
	resp, body = c.do("POST", "/panel/api/users", map[string]string{"username": "bob", "password": "bobs password"}, false)
	expect(t, resp, body, 403)
	resp, body = c.do("POST", "/panel/api/users", map[string]string{"username": "bob", "password": "bobs password"}, true)
	expect(t, resp, body, 201)
	resp, body = c.do("POST", "/panel/api/users", map[string]string{"username": "BOB", "password": "bobs password"}, true)
	expect(t, resp, body, 409)

	// Removing the signed-in user ends their session.
	bob := newClient(t, c.base)
	resp, body = bob.do("POST", "/panel/api/login", map[string]string{"username": "bob", "password": "bobs password"}, true)
	expect(t, resp, body, 200)
	resp, body = c.do("DELETE", "/panel/api/users/bob", nil, true)
	expect(t, resp, body, 204)
	resp, body = bob.do("GET", "/panel/api/agents", nil, false)
	expect(t, resp, body, 401)

	// Last user can't be removed.
	resp, body = c.do("DELETE", "/panel/api/users/admin", nil, true)
	expect(t, resp, body, 400)

	// Password change signs out other sessions.
	other := newClient(t, c.base)
	other.do("POST", "/panel/api/login", map[string]string{"username": "admin", "password": "correct horse"}, true)
	resp, body = c.do("POST", "/panel/api/account/password", map[string]string{"current": "wrong", "new": "new password"}, true)
	expect(t, resp, body, 400)
	resp, body = c.do("POST", "/panel/api/account/password", map[string]string{"current": "correct horse", "new": "new password"}, true)
	expect(t, resp, body, 204)
	resp, body = other.do("GET", "/panel/api/agents", nil, false)
	expect(t, resp, body, 401)
	resp, body = c.do("GET", "/panel/api/agents", nil, false)
	expect(t, resp, body, 200)
	if _, ok := ps.CheckPassword("admin", "new password"); !ok {
		t.Fatal("new password not saved")
	}

	resp, body = c.do("POST", "/panel/api/logout", nil, true)
	expect(t, resp, body, 204)
	resp, body = c.do("GET", "/panel/api/agents", nil, false)
	expect(t, resp, body, 401)
}

func TestLocalAgentProxy(t *testing.T) {
	_, c, _ := signedIn(t)
	resp, body := c.do("GET", "/panel/api/agents", nil, false)
	expect(t, resp, body, 200)
	var agents []agentView
	json.Unmarshal(body, &agents)
	if len(agents) != 1 || agents[0].ID != LocalAgentID || !agents[0].Online {
		t.Fatalf("agents: %s", body)
	}
	resp, body = c.do("POST", "/panel/api/agents/local/api/v1/servers", map[string]any{"name": "My World", "template": "t"}, true)
	expect(t, resp, body, 201)
	var st servers.Status
	json.Unmarshal(body, &st)
	resp, body = c.do("GET", "/panel/api/agents/local/api/v1/servers/"+st.ID, nil, false)
	expect(t, resp, body, 200)
	// Proxied writes need the CSRF header too.
	resp, body = c.do("DELETE", "/panel/api/agents/local/api/v1/servers/"+st.ID, nil, false)
	expect(t, resp, body, 403)
	resp, body = c.do("GET", "/panel/api/agents/nope/api/v1/servers", nil, false)
	expect(t, resp, body, 404)

	// Live logs stream through the in-process transport.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", c.base+"/panel/api/agents/local/api/v1/servers/"+st.ID+"/logs/stream", nil)
	sresp, err := c.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if sresp.StatusCode != 200 || !strings.HasPrefix(sresp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("stream: %d %s", sresp.StatusCode, sresp.Header.Get("Content-Type"))
	}
	sresp.Body.Close()

	// Upload and download a save through the proxy.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("name", "First")
	fw, _ := mw.CreateFormFile("file", "game.sav")
	fw.Write([]byte("save data"))
	mw.Close()
	ureq, _ := http.NewRequest("POST", c.base+"/panel/api/agents/local/api/v1/servers/"+st.ID+"/saves", &buf)
	ureq.Header.Set("Content-Type", mw.FormDataContentType())
	ureq.Header.Set(csrfHeader, "1")
	uresp, err := c.c.Do(ureq)
	if err != nil {
		t.Fatal(err)
	}
	ub, _ := io.ReadAll(uresp.Body)
	uresp.Body.Close()
	expect(t, uresp, ub, 201)
	var save servers.SaveInfo
	json.Unmarshal(ub, &save)
	resp, body = c.do("GET", "/panel/api/agents/local/api/v1/servers/"+st.ID+"/saves/"+save.ID+"/download", nil, false)
	expect(t, resp, body, 200)
	if string(body) != "save data" {
		t.Fatalf("download: %q", body)
	}
}

func TestRemoteAgent(t *testing.T) {
	_, c, ps := signedIn(t)
	agentH, agentStore, token := newAgent(t)
	remote := httptest.NewServer(agentH)
	defer remote.Close()

	resp, body := c.do("POST", "/panel/api/agents", map[string]any{"name": "Home PC", "url": remote.URL + "/api/v1/", "token": "gsa_wrong"}, true)
	expect(t, resp, body, 400)
	if !strings.Contains(string(body), "token was rejected") {
		t.Fatalf("bad token message: %s", body)
	}
	resp, body = c.do("POST", "/panel/api/agents", map[string]any{"name": "Nowhere", "url": "http://127.0.0.1:1", "token": token}, true)
	expect(t, resp, body, 400)
	resp, body = c.do("POST", "/panel/api/agents", map[string]any{"name": "Home PC", "url": remote.URL + "/api/v1/", "token": token}, true)
	expect(t, resp, body, 201)
	var v agentView
	json.Unmarshal(body, &v)
	if v.ID != "home-pc" || !v.Online || v.URL != remote.URL {
		t.Fatalf("added: %s", body)
	}
	if strings.Contains(string(body), token) {
		t.Fatal("agent token leaked to the browser")
	}
	resp, body = c.do("GET", "/panel/api/agents/home-pc/api/v1/templates", nil, false)
	expect(t, resp, body, 200)
	if !strings.Contains(string(body), "Test Game") {
		t.Fatalf("templates: %s", body)
	}
	resp, body = c.do("GET", "/panel/api/agents", nil, false)
	if strings.Contains(string(body), token) {
		t.Fatal("agent token leaked in list")
	}

	// A revoked token shows up as 502, not 401 (which would sign the admin out).
	agentStore.RevokeToken("test")
	resp, body = c.do("GET", "/panel/api/agents/home-pc/api/v1/servers", nil, false)
	expect(t, resp, body, 502)

	newTok, _ := agentStore.CreateToken("panel")
	name := "Home"
	resp, body = c.do("PATCH", "/panel/api/agents/home-pc", map[string]any{"name": name, "token": newTok}, true)
	expect(t, resp, body, 200)
	resp, body = c.do("GET", "/panel/api/agents/home-pc/api/v1/servers", nil, false)
	expect(t, resp, body, 200)

	resp, body = c.do("DELETE", "/panel/api/agents/local", nil, true)
	expect(t, resp, body, 400)
	resp, body = c.do("DELETE", "/panel/api/agents/home-pc", nil, true)
	expect(t, resp, body, 204)
	if len(ps.Get().Agents) != 0 {
		t.Fatal("agent not removed")
	}
	remote.Close()
}

func TestStaticAndUnknown(t *testing.T) {
	srv, _ := setupPanel(t)
	c := newClient(t, srv.URL)
	resp, body := c.do("GET", "/", nil, false)
	expect(t, resp, body, 200)
	if !strings.Contains(string(body), "Game Server Panel") || resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("index: %s", resp.Header)
	}
	resp, body = c.do("GET", "/assets/app.js", nil, false)
	expect(t, resp, body, 200)
	resp, body = c.do("GET", "/panel/api/nothing", nil, false)
	expect(t, resp, body, 404)
	resp, body = c.do("GET", "/etc/passwd", nil, false)
	expect(t, resp, body, 404)
	// The agent API still works next to the panel.
	resp, body = c.do("GET", "/api/v1/health", nil, false)
	expect(t, resp, body, 200)
}

func TestStorePicksUpOtherProcess(t *testing.T) {
	dir := t.TempDir()
	a, err := LoadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond) // distinct mtime on coarse filesystems
	if err := b.AddUser("cli-user", "from the cli"); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.CheckPassword("cli-user", "from the cli"); !ok {
		t.Fatal("user added by another process not seen")
	}
	if _, ok := a.CheckPassword("cli-user", "wrong password"); ok {
		t.Fatal("wrong password accepted")
	}
	st, _ := os.Stat(filepath.Join(dir, "panel.json"))
	if st.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatalf("panel.json is readable by others: %v", st.Mode())
	}
}

func TestNormalizeAgentURL(t *testing.T) {
	cases := map[string]string{
		"192.168.1.5:8650":                "http://192.168.1.5:8650",
		"http://host:8650/":               "http://host:8650",
		"https://host/gs/api/v1/":         "https://host/gs",
		" http://user:pw@host:1/?x=1#y  ": "http://host:1",
	}
	for in, want := range cases {
		got, err := NormalizeAgentURL(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "ftp://x", "http://"} {
		if _, err := NormalizeAgentURL(bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func TestInProcessStreaming(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		w.Write([]byte("first\n"))
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://x/", nil)
	resp, err := handlerTransport{h}.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || line != "first\n" {
		t.Fatalf("got %q, %v", line, err)
	}
	cancel()
	resp.Body.Close()
}

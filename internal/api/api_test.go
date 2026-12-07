package api

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chezokid44/game-server-system/internal/config"
	"github.com/chezokid44/game-server-system/internal/network"
	"github.com/chezokid44/game-server-system/internal/servers"
	"github.com/chezokid44/game-server-system/internal/templates"
)

func setup(t *testing.T) (*httptest.Server, string, *config.Store) {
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
	os.WriteFile(filepath.Join(data, "templates", "t.json"), []byte(`{"id":"t","name":"T",
	  "settings":[{"key":"motd","default":"x"},{"key":"pw","type":"password"}],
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
	ns := network.New(store, m, "test")
	srv := httptest.NewServer(New(m, store, ns, "test"))
	t.Cleanup(srv.Close)
	t.Cleanup(ns.Stop)
	return srv, token, store
}

func do(t *testing.T, method, url, token string, body io.Reader, ct string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, url, body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func TestAuth(t *testing.T) {
	srv, token, store := setup(t)
	if r, _ := do(t, "GET", srv.URL+"/api/v1/health", "", nil, ""); r.StatusCode != 200 {
		t.Fatalf("health %d", r.StatusCode)
	}
	if r, _ := do(t, "GET", srv.URL+"/api/v1/servers", "", nil, ""); r.StatusCode != 401 {
		t.Fatalf("no token: %d", r.StatusCode)
	}
	if r, _ := do(t, "GET", srv.URL+"/api/v1/servers", "wrong", nil, ""); r.StatusCode != 401 {
		t.Fatalf("bad token: %d", r.StatusCode)
	}
	if r, _ := do(t, "GET", srv.URL+"/api/v1/servers", token, nil, ""); r.StatusCode != 200 {
		t.Fatalf("good token: %d", r.StatusCode)
	}
	// Query tokens only work on stream/download endpoints.
	if r, _ := do(t, "GET", srv.URL+"/api/v1/servers?access_token="+token, "", nil, ""); r.StatusCode != 401 {
		t.Fatalf("query token on list: %d", r.StatusCode)
	}
	// Revoked tokens stop working.
	if err := store.RevokeToken("test"); err != nil {
		t.Fatal(err)
	}
	if r, _ := do(t, "GET", srv.URL+"/api/v1/servers", token, nil, ""); r.StatusCode != 401 {
		t.Fatalf("revoked token: %d", r.StatusCode)
	}
}

func TestTokenCreatedByCLIWorksWithoutRestart(t *testing.T) {
	srv, _, store := setup(t)
	// A second store on the same file stands in for "gsagent token create".
	cli, err := config.Load(filepath.Dir(store.Path()))
	if err != nil {
		t.Fatal(err)
	}
	tok, err := cli.CreateToken("cli")
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := do(t, "GET", srv.URL+"/api/v1/servers", tok, nil, ""); r.StatusCode != 200 {
		t.Fatalf("cli token: %d", r.StatusCode)
	}
}

func TestServerCRUDAndSaves(t *testing.T) {
	srv, token, _ := setup(t)
	base := srv.URL + "/api/v1"
	r, b := do(t, "POST", base+"/servers", token, strings.NewReader(`{"name":"Test","template":"t","settings":{"motd":"hi"}}`), "application/json")
	if r.StatusCode != 201 {
		t.Fatalf("create %d %s", r.StatusCode, b)
	}
	var st servers.Status
	json.Unmarshal(b, &st)
	if st.ID == "" || st.State != servers.StateNotInstalled || st.Settings["motd"] != "hi" || st.Ports[0].Port < 42000 {
		t.Fatalf("status %+v", st)
	}
	id := st.ID
	var withAddrs struct {
		Addresses []map[string]any `json:"addresses"`
	}
	if err := json.Unmarshal(b, &withAddrs); err != nil || withAddrs.Addresses == nil {
		t.Fatalf("status has no addresses list: %s", b)
	}

	r, b = do(t, "POST", base+"/servers/"+id+"/start", token, nil, "")
	if r.StatusCode != 409 {
		t.Fatalf("start uninstalled: %d %s", r.StatusCode, b)
	}
	r, b = do(t, "PATCH", base+"/servers/"+id, token, strings.NewReader(`{"settings":{"motd":null},"auto_start":true}`), "application/json")
	if r.StatusCode != 200 {
		t.Fatalf("patch %d %s", r.StatusCode, b)
	}
	json.Unmarshal(b, &st)
	if st.Settings["motd"] != "x" || !st.AutoStart {
		t.Fatalf("patched %+v", st)
	}
	if r, _ := do(t, "PATCH", base+"/servers/"+id, token, strings.NewReader(`{"bogus":1}`), "application/json"); r.StatusCode != 400 {
		t.Fatalf("unknown field: %d", r.StatusCode)
	}

	// Multipart upload of a .sav file.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("name", "My save")
	fw, _ := mw.CreateFormFile("file", "game.sav")
	fw.Write([]byte("SAVE"))
	mw.Close()
	r, b = do(t, "POST", base+"/servers/"+id+"/saves", token, &body, mw.FormDataContentType())
	if r.StatusCode != 201 {
		t.Fatalf("upload %d %s", r.StatusCode, b)
	}
	var save servers.SaveInfo
	json.Unmarshal(b, &save)
	if save.Name != "My save" || save.Format != "file" {
		t.Fatalf("save %+v", save)
	}
	// Raw upload with a disallowed extension.
	if r, _ := do(t, "POST", base+"/servers/"+id+"/saves?filename=x.exe", token, strings.NewReader("MZ"), "application/octet-stream"); r.StatusCode != 400 {
		t.Fatalf("bad upload: %d", r.StatusCode)
	}
	// Download with a query token (as a browser link would).
	r, b = do(t, "GET", base+"/servers/"+id+"/saves/"+save.ID+"/download?access_token="+token, "", nil, "")
	if r.StatusCode != 200 || string(b) != "SAVE" || !strings.Contains(r.Header.Get("Content-Disposition"), "game.sav") {
		t.Fatalf("download %d %q %s", r.StatusCode, b, r.Header.Get("Content-Disposition"))
	}
	if r, _ := do(t, "GET", base+"/servers/"+id+"/saves/..%2f..%2fagent.json/download", token, nil, ""); r.StatusCode != 404 {
		t.Fatalf("traversal: %d", r.StatusCode)
	}
	if r, _ := do(t, "DELETE", base+"/servers/"+id+"/saves/"+save.ID, token, nil, ""); r.StatusCode != 204 {
		t.Fatalf("delete save: %d", r.StatusCode)
	}
	if r, _ := do(t, "DELETE", base+"/servers/"+id, token, nil, ""); r.StatusCode != 204 {
		t.Fatalf("delete: %d", r.StatusCode)
	}
	if r, _ := do(t, "GET", base+"/servers/"+id, token, nil, ""); r.StatusCode != 404 {
		t.Fatalf("get deleted: %d", r.StatusCode)
	}
}

func TestCORS(t *testing.T) {
	srv, _, _ := setup(t)
	req, _ := http.NewRequest("OPTIONS", srv.URL+"/api/v1/servers", nil)
	req.Header.Set("Origin", "https://panel.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("origin allowed without config")
	}
}

func TestNetworkSettings(t *testing.T) {
	srv, token, store := setup(t)
	put := func(body string) (*http.Response, []byte) {
		return do(t, "PUT", srv.URL+"/api/v1/network", token, strings.NewReader(body), "application/json")
	}
	if r, _ := put(`{"mode":"zerotier"}`); r.StatusCode != 400 {
		t.Fatalf("bad mode: %d", r.StatusCode)
	}
	if r, b := put(`{"mode":"relay","relay":{"address":"relay.example.com"}}`); r.StatusCode != 400 || !strings.Contains(string(b), "token") {
		t.Fatalf("missing token: %d %s", r.StatusCode, b)
	}
	if r, b := put(`{"mode":"relay","relay":{"address":"relay.example.com","token":"gsr_x","fingerprint":"abc"}}`); r.StatusCode != 400 || !strings.Contains(string(b), "fingerprint") {
		t.Fatalf("short fingerprint: %d %s", r.StatusCode, b)
	}
	fp := strings.Repeat("AB:", 31) + "AB"
	r, b := put(`{"mode":"relay","relay":{"address":"127.0.0.1:1","token":"gsr_secret","fingerprint":"` + fp + `","panel_port":8443}}`)
	if r.StatusCode != 200 {
		t.Fatalf("save relay: %d %s", r.StatusCode, b)
	}
	if strings.Contains(string(b), "gsr_secret") {
		t.Fatal("the relay token must not be returned")
	}
	var st network.Status
	json.Unmarshal(b, &st)
	if st.Mode != "relay" || !st.Relay.TokenSet || st.Relay.Fingerprint != strings.Repeat("ab", 32) || st.Relay.State == "stopped" {
		t.Fatalf("status %+v", st)
	}
	n := store.Get().Network
	if n.Relay.Token != "gsr_secret" || n.Relay.PanelPort != 8443 {
		t.Fatalf("saved %+v", n)
	}
	// An empty token keeps the saved one; switching mode stops the relay.
	if r, b := put(`{"mode":"tailscale","relay":{"address":"127.0.0.1:1","token":"","fingerprint":"` + fp + `"}}`); r.StatusCode != 200 {
		t.Fatalf("switch: %d %s", r.StatusCode, b)
	}
	if store.Get().Network.Relay.Token != "gsr_secret" {
		t.Fatal("token lost")
	}
	r, b = do(t, "GET", srv.URL+"/api/v1/network", token, nil, "")
	json.Unmarshal(b, &st)
	if r.StatusCode != 200 || st.Mode != "tailscale" || st.Relay.State != "stopped" {
		t.Fatalf("get: %d %s", r.StatusCode, b)
	}
	if r, _ := do(t, "POST", srv.URL+"/api/v1/network/zerotier/up", token, nil, ""); r.StatusCode != 502 {
		t.Fatalf("unknown provider: %d", r.StatusCode)
	}
}

func TestExistingInstallEndpoints(t *testing.T) {
	srv, token, _ := setup(t)
	game := t.TempDir()
	os.MkdirAll(filepath.Join(game, "saves"), 0o755)
	os.WriteFile(filepath.Join(game, "start.sh"), []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(filepath.Join(game, "start.bat"), []byte("@echo off\n"), 0o644)

	r, b := do(t, "GET", srv.URL+"/api/v1/browse?path="+url.QueryEscape(filepath.Dir(game)), token, nil, "")
	if r.StatusCode != 200 || !strings.Contains(string(b), filepath.Base(game)) {
		t.Fatalf("browse %d %s", r.StatusCode, b)
	}
	body, _ := json.Marshal(map[string]string{"path": game})
	r, b = do(t, "POST", srv.URL+"/api/v1/detect", token, bytes.NewReader(body), "application/json")
	var d servers.Detection
	json.Unmarshal(b, &d)
	if r.StatusCode != 200 || d.Template != "custom" || d.Settings["save_dir"] != "saves" || !strings.HasPrefix(d.Settings["command"], "start.") {
		t.Fatalf("detect %d %s", r.StatusCode, b)
	}
	r, b = do(t, "POST", srv.URL+"/api/v1/detect", token, strings.NewReader(`{"path":"not/absolute"}`), "application/json")
	if r.StatusCode != 400 {
		t.Fatalf("detect relative path %d %s", r.StatusCode, b)
	}

	body, _ = json.Marshal(map[string]any{"name": d.Name, "template": d.Template, "settings": d.Settings, "install_dir": game})
	r, b = do(t, "POST", srv.URL+"/api/v1/servers", token, bytes.NewReader(body), "application/json")
	var st struct {
		ID         string `json:"id"`
		State      string `json:"state"`
		InstallDir string `json:"install_dir"`
	}
	json.Unmarshal(b, &st)
	if r.StatusCode != 201 || st.State != "stopped" || st.InstallDir != game {
		t.Fatalf("create %d %s", r.StatusCode, b)
	}
	if r, b := do(t, "POST", srv.URL+"/api/v1/servers/"+st.ID+"/install", token, nil, ""); r.StatusCode != 409 {
		t.Fatalf("install over existing %d %s", r.StatusCode, b)
	}
	if r, _ := do(t, "DELETE", srv.URL+"/api/v1/servers/"+st.ID, token, nil, ""); r.StatusCode != 204 {
		t.Fatalf("delete %d", r.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(game, "start.sh")); err != nil {
		t.Fatal("delete removed the game folder")
	}
}

func TestSecretSettings(t *testing.T) {
	srv, token, _ := setup(t)
	body := `{"name":"s","template":"t","settings":{"pw":"hunter2"}}`
	r, b := do(t, "POST", srv.URL+"/api/v1/servers", token, strings.NewReader(body), "application/json")
	if r.StatusCode != 201 || strings.Contains(string(b), "hunter2") || !strings.Contains(string(b), `"secrets_set"`) {
		t.Fatalf("create %d %s", r.StatusCode, b)
	}
	var st struct{ ID string }
	json.Unmarshal(b, &st)
	if _, b := do(t, "GET", srv.URL+"/api/v1/servers", token, nil, ""); strings.Contains(string(b), "hunter2") {
		t.Fatalf("server list holds the password: %s", b)
	}
	r, b = do(t, "GET", srv.URL+"/api/v1/servers/"+st.ID+"/secrets/pw", token, nil, "")
	if r.StatusCode != 200 || string(b) == "" || !strings.Contains(string(b), `"hunter2"`) || r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("secret %d %s", r.StatusCode, b)
	}
	if r, _ := do(t, "GET", srv.URL+"/api/v1/servers/"+st.ID+"/secrets/pw", "", nil, ""); r.StatusCode != 401 {
		t.Fatalf("secret without token %d", r.StatusCode)
	}
	if r, b := do(t, "GET", srv.URL+"/api/v1/servers/"+st.ID+"/secrets/motd", token, nil, ""); r.StatusCode != 400 {
		t.Fatalf("non-secret setting %d %s", r.StatusCode, b)
	}
	if r, b := do(t, "GET", srv.URL+"/api/v1/servers/"+st.ID+"/secrets/nope", token, nil, ""); r.StatusCode != 404 {
		t.Fatalf("unknown setting %d %s", r.StatusCode, b)
	}
	r, b = do(t, "PATCH", srv.URL+"/api/v1/servers/"+st.ID, token, strings.NewReader(`{"settings":{"pw":""}}`), "application/json")
	if r.StatusCode != 200 || strings.Contains(string(b), "secrets_set") {
		t.Fatalf("clear %d %s", r.StatusCode, b)
	}
}

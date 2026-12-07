# Agent API (v1)

The agent serves a JSON API, by default on `http://127.0.0.1:8650`. The web panel ([PANEL.md](PANEL.md)) and any scripts use it.

## Authentication

Every endpoint except `GET /api/v1/health` needs an API token:

```
Authorization: Bearer gsa_...
```

- The first `gsagent serve` creates a token named `admin` and prints it once.
- Manage tokens with `gsagent token create NAME`, `gsagent token list` and `gsagent token revoke NAME`. Changes apply to a running agent straight away.
- Only a SHA-256 hash of each token is stored (in `agent.json`).
- Browsers cannot add headers to `EventSource` streams or plain download links, so `GET .../logs/stream` and `GET .../saves/{save}/download` also accept `?access_token=`. No other endpoint does.

## Reaching the API from another machine

The API listens on `127.0.0.1` until you change `listen` in `agent.json` (or pass `--listen 0.0.0.0:8650`). Plain HTTP is fine over a private network such as Tailscale or NetBird. On any other network set `tls_cert` and `tls_key` to serve HTTPS. To call the API from a browser page on another origin, add that origin to `allowed_origins`.

## Errors

Errors return a JSON body `{"error": "message"}` with these status codes:

| Code | Meaning |
|------|---------|
| 400 | Invalid request (bad JSON, unknown setting, bad upload) |
| 401 | Missing or invalid token |
| 404 | Unknown server, save or template |
| 409 | Not allowed in the server's current state (e.g. restore while running) |
| 413 | Upload larger than `max_upload_mb` |

## Server states

`not_installed` → `installing` → `stopped` → `starting` → `running` → `stopping` → `stopped`

Also `crashed` (exited on its own; the agent restarts it up to 3 times in 10 minutes when `restart_on_crash` is on) and `restoring` (a save is being restored). `starting` lasts until the console prints the template's ready line (Minecraft's `Done (...)!`).

## Endpoints

### System and templates

| Method and path | Description |
|---|---|
| `GET /api/v1/health` | `{"status":"ok","version":"..."}`. No token needed. |
| `GET /api/v1/system` | Host name, OS, architecture, CPUs, version, uptime. |
| `GET /api/v1/templates` | Game templates available on this host, including their settings and ports (use these to build forms). |
| `GET /api/v1/templates/{id}` | One template. |
| `POST /api/v1/templates/reload` | Re-read custom templates from the `templates` folder. |

### Games that are already installed

A server can run a game that is already installed on the host instead of installing a new copy. Find the folder, ask the agent what it is, then create the server with `install_dir`.

| Method and path | Description |
|---|---|
| `GET /api/v1/browse?path=DIR` | Sub-folders of `DIR`: `{"path", "parent", "dirs": [{"name", "path"}], "error"}`. Without `path` it lists the home folder and the drives (Windows) or `/`. Hidden folders are left out. |
| `POST /api/v1/detect` | Body `{"path": "D:\\Games\\Valheim"}`. Returns a suggestion: `template`, `game`, `name`, `settings`, `ports`, `programs` (possible server programs, best first, for the `custom` template) and `notes` to show the admin. 400 if the folder does not exist, is not a full path, is a whole drive or is inside the agent's data folder. |

Detection recognises Minecraft Java servers (vanilla, Paper, Spigot, Fabric: reads `server.properties` and `eula.txt`; Forge and NeoForge `run.sh`/`run.bat` servers become `custom`) and OpenTTD (reads `openttd.cfg`, and the join password from `secrets.cfg`). Anything else gets the built-in `custom` template with the most likely program filled in.

Then `POST /api/v1/servers` with the suggestion and `"install_dir"`:

```json
{
  "name": "Valheim",
  "template": "custom",
  "install_dir": "D:\\Games\\Valheim",
  "settings": {"command": "valheim_server.exe", "args": "-nographics -batchmode -port {{.Ports.game}} -name \"My server\" -world Dedicated -password secret", "save_dir": "saves"},
  "ports": {"game": 2456}
}
```

Such a server starts out `stopped` (no install needed) and its status has `install_dir`. The agent runs the game in that folder and writes config files and restored saves there, so the account the agent runs as needs write access to it. `POST .../install` returns 409 for these servers: update the game where it is installed. Deleting the server removes only the agent's record, saves and backups; the game folder is never deleted or moved.

### Servers

| Method and path | Description |
|---|---|
| `GET /api/v1/servers` | List servers with their status. |
| `POST /api/v1/servers` | Create a server. Body below. Returns 201 and the status. |
| `GET /api/v1/servers/{id}` | Status of one server. |
| `PATCH /api/v1/servers/{id}` | Change `name`, `settings`, `ports`, `auto_start`, `restart_on_crash`. A setting set to `null` goes back to the template default. Changes apply on the next start; reinstall after changing a version setting. |
| `GET /api/v1/servers/{id}/secrets/{key}` | The value of a `password` setting (such as OpenTTD's join password): `{"key": "server_password", "value": "..."}`. Server status shows these settings as `""` and lists the ones that have a value in `secrets_set`. 400 for a setting that is not a password, 404 for an unknown one. To change one, `PATCH` it like any setting; `""` removes it. |
| `DELETE /api/v1/servers/{id}` | Delete a stopped server and all its files and saves. For a server added from an existing install, the game folder is left alone. |
| `POST /api/v1/servers/{id}/install` | Install, or update/repair an existing install. Runs in the background (state `installing`). |
| `POST /api/v1/servers/{id}/cancel` | Cancel a running install. |
| `POST /api/v1/servers/{id}/start` | Start. |
| `POST /api/v1/servers/{id}/stop` | Graceful stop in the background (returns 202, state `stopping`). Add `?wait=true` to block until stopped. Also clears a `crashed` state. |
| `POST /api/v1/servers/{id}/restart` | Stop (waits) then start. |
| `POST /api/v1/servers/{id}/kill` | Kill the process immediately. |
| `POST /api/v1/servers/{id}/command` | Send a console command: `{"command": "say hello"}`. |
| `GET /api/v1/servers/{id}/logs?lines=200&after=SEQ` | Recent console and agent lines. Each line has `seq`, `time`, `stream` (`stdout`, `stderr`, `stdin` or `agent`) and `text`. |
| `GET /api/v1/servers/{id}/logs/stream?lines=100` | Live console as Server-Sent Events (`event: log`, JSON `data`). |

Server status fields worth knowing (besides `id`, `name`, `state`, `ports`, `settings`, ...):

- `addresses`: where players connect, one entry per player-facing port and route, best first. Each has `kind` (`tailscale`, `netbird` or `relay` for the option chosen on the Network page, `lan` for this machine's own address on its local network), `label`, `port_name`, `protocol`, `address` (`host:port`), `ok`, and `error` when that route is not usable yet (for example "Tailscale is not connected"; `address` is then empty). Private ports such as OpenTTD's admin port are never listed. The local address is detected from the network adapters (virtual adapters such as Docker, WSL and VPN interfaces are skipped); inside a Docker container without host networking it is the container's address.
- `players`: only while the server is `running`. `supported` is false when the game's template has no query method, and the count is then unknown. Otherwise `online` (null until the first answer), `max`, `names` (when the game reports them; Minecraft lists at most 12), `checked_at` and `error` from the last failed check. The agent asks the game at most every 10 seconds, and only while someone reads the status, so the first read after a start may show `online: null`.

```json
"addresses": [
  {"kind": "relay", "label": "VPS relay", "port_name": "game", "protocol": "tcp", "address": "203.0.113.10:25565", "ok": true},
  {"kind": "lan", "label": "Local network", "port_name": "game", "protocol": "tcp", "address": "192.168.1.20:25565", "ok": true}
],
"players": {"supported": true, "online": 2, "max": 10, "names": ["Alex", "Steve"], "checked_at": "2026-12-07T20:32:54Z"}
```

Create body:

```json
{
  "name": "Survival",
  "template": "minecraft-java",
  "settings": {"accept_eula": "true", "memory_mb": "4096"},
  "ports": {"game": 25565},
  "auto_start": true,
  "restart_on_crash": true,
  "install": true
}
```

All fields except `name` and `template` are optional. Add `"install_dir"` to use a game that is already installed (see above); `install` is then ignored. Ports you leave out are picked from the template default, skipping ports used by other servers or other programs. Setting values are always strings.

### Saves

Each server has its own save library. A save is either a **zip** (restoring replaces the game's save folder, such as Minecraft's `world`) or a **single file** for games that use save files (OpenTTD `.sav`). Before every restore the agent backs up the current save folder as an `auto` save, so a restore can be undone. The newest 5 auto saves are kept.

| Method and path | Description |
|---|---|
| `GET /api/v1/servers/{id}/saves` | List saves, newest first: `id`, `name`, `kind` (`upload`, `backup`, `auto`), `format` (`zip`, `file`), `filename`, `size_bytes`, `created_at`. |
| `POST /api/v1/servers/{id}/saves` | Upload. `multipart/form-data` with an optional `name` field followed by a `file` field, or a raw body with `?filename=...&name=...`. |
| `POST /api/v1/servers/{id}/saves/backup` | Back up the current save folder. Optional body `{"name": "..."}`. Works while running (Minecraft is told to `save-all flush` first). |
| `GET /api/v1/servers/{id}/saves/{save}` | One save's details. |
| `GET /api/v1/servers/{id}/saves/{save}/download` | Download the save file. |
| `POST /api/v1/servers/{id}/saves/{save}/restore` | Restore. The server must be stopped. |
| `DELETE /api/v1/servers/{id}/saves/{save}` | Delete a save. |

Zip uploads can contain the save folder itself or its contents. For Minecraft the agent finds the world by looking for `level.dat`, so a zip of a single-player world folder works as is.

### Network

Private networking settings for this machine (see [NETWORKING.md](NETWORKING.md)).

| Method and path | Description |
|---|---|
| `GET /api/v1/network` | Current `mode` (`""`, `tailscale`, `netbird` or `relay`), relay settings and connection state with each forwarded port, Tailscale and NetBird status (`installed`, `connected`, `ips`, `dns_name`, `login_url`, ...), the `host` players use, `panel_url`, and `addresses`: one entry per player-facing server port with its `address`. The relay token is never returned (`token_set` says whether one is saved). |
| `PUT /api/v1/network` | `{"mode": "relay", "relay": {"address": "relay.example.com:7835", "token": "gsr_...", "fingerprint": "...", "panel_port": 8443}}`. An empty `token` keeps the saved one. `panel_port` 0 does not publish the panel. Applies straight away and returns the new status. |
| `POST /api/v1/network/{tailscale\|netbird}/up` | Connect the installed client: `{"auth_key": "...", "hostname": "...", "control_url": "..."}`, all optional. Without a key the result has a `login_url` to open. Returns `done`, `login_url` and `output`; 502 with `error` if the client failed. |
| `POST /api/v1/network/{tailscale\|netbird}/down` | Disconnect the client. |

## Example with curl

```sh
TOKEN=gsa_...
API=http://127.0.0.1:8650/api/v1
curl -H "Authorization: Bearer $TOKEN" -X POST $API/servers \
  -d '{"name":"Survival","template":"minecraft-java","settings":{"accept_eula":"true"},"install":true}'
curl -H "Authorization: Bearer $TOKEN" $API/servers
curl -H "Authorization: Bearer $TOKEN" -X POST $API/servers/survival-1a2b3c/start
curl -H "Authorization: Bearer $TOKEN" -F name="My world" -F file=@MyWorld.zip $API/servers/survival-1a2b3c/saves
```

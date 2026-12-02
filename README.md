# Game Server System

A self-hosted manager for running multiple dedicated game servers from one machine, with a web panel for admins and private networking so nothing has to be exposed to the internet.

> **Status:** step 1 of 4 (core agent) is built. The web panel, private networking and installers come in later releases.

## Goals

- **Multiple games:** Minecraft, OpenTTD, and any game that ships a dedicated server, added through game templates.
- **Cross-platform hosts:** runs on both Windows and Linux.
- **Web panel for admins:** start/stop servers, view logs, upload and restore game saves. Reachable on the local network or from the cloud.
- **No open ports:** host from a home network without port forwarding, DDNS or a static public IP. The admin picks one of:
  - **Tailscale**
  - **NetBird**
  - **VPS relay proxy:** a small external VPS that hides the home server's IP and forwards player traffic over a private tunnel.
- **UI language:** English.

## Plan

1. **Core server agent** ✅ (v0.1.0): cross-platform service that manages game server processes from game templates (install, start/stop, ports, config), with save upload and restore, and an authenticated API.
2. **Web panel:** admin UI on top of the agent: server control, logs, save management, authentication.
3. **Private networking:** pluggable Tailscale, NetBird and VPS relay options, selectable by the admin.
4. **Packaging and docs:** installers and services for Windows and Linux, Docker images, and setup guides.

## The agent (`gsagent`)

`gsagent` is a single program with no dependencies. It runs on Windows and Linux (x64 and ARM64) and:

- installs game servers from **templates**, downloading what each game needs (for Minecraft that includes the right Java version)
- starts, stops, restarts and kills servers, waiting for a clean shutdown before forcing one
- watches each server: state, uptime, memory, exit codes, and restarts crashed servers (up to 3 times in 10 minutes)
- keeps console logs, lets you send console commands, and streams output live
- stores **saves** per server: upload a world or save file, back up the current one, download, and restore (the current save is backed up first, so a restore can be undone)
- gives each server its own ports, avoiding clashes between servers
- serves a token-protected JSON API for the web panel

Built-in games: **Minecraft: Java Edition** (vanilla) and **OpenTTD**. Others can be added with a JSON template, including any Steam dedicated server through SteamCMD. See [docs/TEMPLATES.md](docs/TEMPLATES.md).

### Quick start

1. Download the archive for your system from [Releases](../../releases) and unpack it.
2. Run the agent:
   ```sh
   ./gsagent serve            # Linux
   gsagent.exe serve          # Windows
   ```
   On first run it prints an API token. Copy it; it is shown only once (`gsagent token create NAME` makes more).
3. Create, install and start a server through the API:
   ```sh
   TOKEN=gsa_...
   API=http://127.0.0.1:8650/api/v1
   curl -H "Authorization: Bearer $TOKEN" -X POST $API/servers \
     -d '{"name":"Survival","template":"minecraft-java","settings":{"accept_eula":"true"},"install":true}'
   curl -H "Authorization: Bearer $TOKEN" $API/servers          # wait for "state": "stopped"
   curl -H "Authorization: Bearer $TOKEN" -X POST $API/servers/<id>/start
   ```
   Until the web panel arrives in step 2, the API is the way to drive the agent. See [docs/API.md](docs/API.md).

Stopping the agent (Ctrl+C) stops all game servers cleanly first.

### Data folder

Everything lives in one folder, by default `C:\ProgramData\GameServerAgent` on Windows, `/var/lib/gsagent` when run as root on Linux, and `~/.local/share/gsagent` otherwise. Change it with `--data DIR` or `GSAGENT_DATA`.

```
agent.json            settings: listen address, TLS, allowed origins, token hashes
templates/            your own game templates (*.json)
servers/<id>/
  server.json         the server's settings and ports
  files/              the game server itself
  saves/              uploaded saves and backups
  logs/               console.log and install.log (previous run kept as .1)
cache/                downloads shared between servers
```

### Configuration (`agent.json`)

| Key | Default | Meaning |
|---|---|---|
| `listen` | `127.0.0.1:8650` | API address. Use `0.0.0.0:8650` to let the web panel reach it from another machine. |
| `tls_cert`, `tls_key` | empty | Paths to a certificate and key to serve HTTPS. |
| `allowed_origins` | empty | Browser origins allowed to call the API (for a web panel on another address). |
| `max_upload_mb` | `4096` | Largest save upload. |

Keep the API on `127.0.0.1` or a private network (Tailscale or NetBird, step 3) rather than exposing it to the internet.

### Requirements and notes

- **Minecraft:** set `accept_eula` to `true` to accept the [Minecraft EULA](https://aka.ms/MinecraftEULA). Java is downloaded automatically (Eclipse Temurin); set `java_path` to use your own. Default memory is 2 GB (`memory_mb`).
- **OpenTTD:** Linux x64 and Windows. The free OpenGFX graphics are installed automatically. Upload a `.sav` and restore it to load that game; players need the same OpenTTD version as the server (`version` setting).
- The agent runs in the foreground for now. Running it as a Windows service or systemd unit comes with step 4.

## Building from source

Needs Go 1.24 or newer.

```sh
go test ./...
go build ./cmd/gsagent
scripts/build.sh v0.1.0      # cross-compiles release archives into dist/
```

`go test -tags e2e -run E2E ./internal/servers/` installs and runs the real Minecraft and OpenTTD servers (needs internet; CI runs it on Linux and Windows).

## Releasing

Releases are automatic. `VERSION` holds the current version. When a change to `VERSION` reaches `main`, the Release workflow tests and builds the agent, then publishes release `v<VERSION>` with the Windows and Linux archives attached. Notes come from `release-notes/v<VERSION>.md`.

## Licence

To be decided. See [LICENSE](LICENSE).

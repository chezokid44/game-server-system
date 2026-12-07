# Game Server System

A self-hosted manager for running multiple dedicated game servers from one machine, with a web panel for admins and private networking so nothing has to be exposed to the internet.

> **Status:** v1.0: all four planned steps are done. **New here? Start with the [setup guide](docs/INSTALL.md).**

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
2. **Web panel** ✅ (v0.2.0): admin UI on top of the agent: server control, live console, save management, sign-in, several hosts from one panel.
3. **Private networking** ✅ (v0.3.0): Tailscale, NetBird and a VPS relay (TCP and UDP), chosen per host in the web panel.
4. **Packaging and docs** ✅ (v1.0.0): installers, Windows service and systemd services for every role, `.deb` packages, Docker image, `gsagent update`, and a [setup guide](docs/INSTALL.md).

## The agent (`gsagent`)

`gsagent` is a single program with no dependencies. It runs on Windows and Linux (x64 and ARM64) and:

- installs game servers from **templates**, downloading what each game needs (for Minecraft that includes the right Java version)
- or **adopts a game that is already installed**: point it at the folder and it recognises Minecraft and OpenTTD, or runs any other server program you pick, without moving or downloading anything (`gsagent detect FOLDER` shows what it finds)
- starts, stops, restarts and kills servers, waiting for a clean shutdown before forcing one
- watches each server: state, uptime, memory, exit codes, and restarts crashed servers (up to 3 times in 10 minutes)
- keeps console logs, lets you send console commands, and streams output live
- stores **saves** per server: upload a world or save file, back up the current one, download, and restore (the current save is backed up first, so a restore can be undone)
- gives each server its own ports, avoiding clashes between servers
- serves a token-protected JSON API
- serves the **web panel** for admins (see below)
- makes servers reachable from outside without open ports, over **Tailscale**, **NetBird** or its own **VPS relay** (see below)

Built-in games: **Minecraft: Java Edition** (vanilla) and **OpenTTD**, plus **Other game (existing install)** for any dedicated server already on the machine. Others can be added with a JSON template, including any Steam dedicated server through SteamCMD. See [docs/TEMPLATES.md](docs/TEMPLATES.md).

### Install

Full walk-through, including a VPS relay or Tailscale/NetBird end to end: **[docs/INSTALL.md](docs/INSTALL.md)**.

Download the file for your system from [Releases](../../releases), unpack it, then:

- **Windows:** double-click `install.cmd` and choose "Game server machine".
- **Linux:** `sudo ./install.sh` and choose "Game server machine". (Or install the `.deb`, then `sudo gsagent service install`.)
- **Docker:** `docker compose -f packaging/docker/compose.agent.yml up -d`.

The installer runs gsagent as a background service that starts at boot (a Windows service, or a systemd unit under its own `gsagent` user), prints the web panel sign-in, and on Windows opens the panel at `http://127.0.0.1:8650/`. On the VPS, choose "VPS relay" instead (`sudo ./install.sh --role relay`).

| Role | Service | What it runs |
|---|---|---|
| Game server machine | `gsagent` | game servers, API and web panel |
| VPS relay | `gsagent-relay` | the relay players connect to |
| Panel only | `gsagent-panel` | the web panel for agents on other machines |

Manage them with `gsagent service status|start|stop|restart [--role ...]`, and update with `gsagent update` (checks the SHA-256 checksum, replaces the program and restarts the running services).

### Running it by hand

`./gsagent serve` (or `gsagent.exe serve`) runs the agent in the foreground. On first run it prints an API token and a web panel setup code; open `http://127.0.0.1:8650/`, enter the code and create your admin account. Ctrl+C stops all game servers cleanly first.

You can also drive the agent through its API with the token:
```sh
TOKEN=gsa_...
API=http://127.0.0.1:8650/api/v1
curl -H "Authorization: Bearer $TOKEN" -X POST $API/servers \
  -d '{"name":"Survival","template":"minecraft-java","settings":{"accept_eula":"true"},"install":true}'
curl -H "Authorization: Bearer $TOKEN" $API/servers          # wait for "state": "stopped"
curl -H "Authorization: Bearer $TOKEN" -X POST $API/servers/<id>/start
```
See [docs/API.md](docs/API.md).

### Web panel

The panel is built into `gsagent`:

- **On the game server machine:** `gsagent serve` serves it next to the API, at `http://127.0.0.1:8650/`. Use `--listen 0.0.0.0:8650` to open it from other machines on your network.
- **On another machine or a cloud VM:** `gsagent panel` runs only the panel (default `127.0.0.1:8660`).

One panel can manage several machines: on the **Hosts** page add each machine's agent address and an API token (`gsagent token create panel` on that machine). Panel users are managed in the panel or with `gsagent user add|list|reset-password|remove`. See [docs/PANEL.md](docs/PANEL.md).

### Playing from outside your home network

No port forwarding, DDNS or static IP needed. In the panel open **Network** and pick one per host:

- **Tailscale** or **NetBird**: the machine joins your private network; players and admins join it too. The panel can connect the client and shows each server's address.
- **VPS relay**: run `gsagent relay` on a cheap Linux VPS. The home machine dials out to it, and it forwards game ports (TCP and UDP) and optionally the panel. Players connect to the VPS and never see your home IP.

See [docs/NETWORKING.md](docs/NETWORKING.md) for step-by-step setup.

### Data folder

Everything lives in one folder, by default `C:\ProgramData\GameServerAgent` on Windows, `/var/lib/gsagent` when run as root on Linux, and `~/.local/share/gsagent` otherwise. Change it with `--data DIR` or `GSAGENT_DATA`.

```
agent.json            settings: listen address, TLS, allowed origins, token hashes
panel.json            web panel users, hosts and settings
relay.json            VPS relay settings and tokens (only where gsagent relay runs)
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
| `disable_panel` | `false` | Don't serve the web panel (same as `--no-panel`). |
| `network` | local | Network mode and VPS relay settings, set on the panel's Network page. See [docs/NETWORKING.md](docs/NETWORKING.md). |

Keep the API and panel on `127.0.0.1` or a private network (Tailscale or NetBird) rather than exposing them to the internet. To reach the panel from anywhere, publish it over HTTPS through the VPS relay.

### Requirements and notes

- **Minecraft:** set `accept_eula` to `true` to accept the [Minecraft EULA](https://aka.ms/MinecraftEULA). Java is downloaded automatically (Eclipse Temurin); set `java_path` to use your own. Default memory is 2 GB (`memory_mb`).
- **OpenTTD:** Linux x64 and Windows. The free OpenGFX graphics are installed automatically. Upload a `.sav` and restore it to load that game; players need the same OpenTTD version as the server (`version` setting). Set **Join password** to make players type a password to join; an invite code alone lets anyone who has it in.
- Installed as a service, the agent runs as `LocalSystem` on Windows and as the `gsagent` user on Linux. On Linux, `sudo gsagent ...` commands switch to the data folder's owner automatically, so files stay readable by the service.

## Building from source

Needs Go 1.24 or newer.

```sh
go test ./...
go build ./cmd/gsagent
scripts/build.sh v1.0.0      # cross-compiles release archives and .deb packages into dist/
docker build -t gsagent .    # the Docker image
```

`go test -tags e2e -run E2E ./internal/servers/` installs and runs the real Minecraft and OpenTTD servers (needs internet; CI runs it on Linux, Windows and inside the Docker image). CI also installs gsagent as a service with `install.sh`, the `.deb` and `install.ps1` on fresh Linux and Windows machines.

## Releasing

Releases are automatic. `VERSION` holds the current version. When a change to `VERSION` reaches `main`, the Release workflow tests and builds the agent, then publishes release `v<VERSION>` with the Windows and Linux archives and `.deb` packages attached, and pushes the Docker image `ghcr.io/chezokid44/gsagent:<version>` and `:latest`. Notes come from `release-notes/v<VERSION>.md`.

## Licence

To be decided. See [LICENSE](LICENSE).

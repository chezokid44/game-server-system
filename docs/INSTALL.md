# Installing and setting up

This guide takes you from nothing to friends playing on a game server in your home, without opening ports on your router. It covers Windows and Linux, and the three ways to reach the server from outside: a **VPS relay**, **Tailscale** or **NetBird**.

- [1. Pick your setup](#1-pick-your-setup)
- [2. Install on the game server machine](#2-install-on-the-game-server-machine)
- [3. Sign in and create a game server](#3-sign-in-and-create-a-game-server)
- [4. Let players in from outside](#4-let-players-in-from-outside)
  - [A. VPS relay](#a-vps-relay)
  - [B. Tailscale](#b-tailscale)
  - [C. NetBird](#c-netbird)
- [5. Day-to-day](#5-day-to-day): services, logs, updates, backups
- [Other ways to install](#other-ways-to-install): .deb package, Docker, panel on another machine
- [Troubleshooting](#troubleshooting)

## 1. Pick your setup

You need one **game server machine**: a home PC or small server, Windows 10/11, Windows Server 2019+, or any Linux with systemd (Ubuntu, Debian, Fedora, Raspberry Pi OS 64-bit...). It runs the game servers and the admin web panel. Minecraft wants about 2 GB of free memory per server.

Then choose how players reach it:

| If you want... | Use | You also need |
|---|---|---|
| Anyone to join with just an address, like a normal public server | **VPS relay** | A small Linux VPS (1 vCPU, 512 MB, a few dollars a month) |
| Only friends you invite, nothing public | **Tailscale** | A free Tailscale account; players install Tailscale |
| The same, with open-source or self-hosted software | **NetBird** | A free NetBird account or your own NetBird server; players install NetBird |

All three hide your home IP and need no port forwarding, DDNS or static IP. You can change your mind later in the panel. More detail in [NETWORKING.md](NETWORKING.md).

## 2. Install on the game server machine

Download the file for your system from the [Releases page](https://github.com/chezokid44/game-server-system/releases/latest):

| System | File |
|---|---|
| Windows (most PCs) | `gsagent-vX.Y.Z-windows-amd64.zip` |
| Windows on ARM | `gsagent-vX.Y.Z-windows-arm64.zip` |
| Linux x86-64 | `gsagent-vX.Y.Z-linux-amd64.tar.gz` (or the `.deb` for Debian/Ubuntu) |
| Linux ARM64 (Raspberry Pi 4/5 with 64-bit OS) | `gsagent-vX.Y.Z-linux-arm64.tar.gz` |

### Windows

1. Right-click the zip, choose **Extract All**, and open the extracted folder.
2. Double-click **install.cmd**. Windows asks for administrator permission; say yes.
   If Windows SmartScreen says it protected your PC, choose **More info > Run anyway** (the program is not code-signed).
3. When asked what the machine is for, press **1** (game server machine).

The installer:

- copies the program to `C:\Program Files\GameServerAgent` and adds `gsagent` to the PATH
- installs the **Game Server Agent** Windows service, which starts with Windows and restarts itself if it crashes
- allows game ports through Windows Firewall for Tailscale/NetBird peers only (add `-AllowLan` to also allow your local network)
- prints your **web panel sign-in** (user `admin` and a password) and opens the panel

Copy the password now; it is shown only once. Data (servers, saves, settings, logs) lives in `C:\ProgramData\GameServerAgent`.

To open the panel from other computers in your house, install with `install.cmd -Listen 0.0.0.0:8650 -AllowLan` and open `http://<this PC's IP>:8650/`.

### Linux

```sh
tar -xzf gsagent-vX.Y.Z-linux-amd64.tar.gz
cd gsagent-vX.Y.Z-linux-amd64
sudo ./install.sh
```

Press **1** (game server machine) when asked. The script:

- copies the program to `/usr/local/bin/gsagent`
- creates a `gsagent` system user, so game servers never run as root
- installs and starts the `gsagent` systemd service, enabled at boot
- prints your **web panel sign-in** (user `admin` and a password)

Data lives in `/var/lib/gsagent`. The panel is at `http://127.0.0.1:8650/` on the machine. On a headless server, either install with `sudo ./install.sh --role agent --listen 0.0.0.0:8650` and open `http://<server IP>:8650/` from your PC, or use an SSH tunnel: `ssh -L 8650:127.0.0.1:8650 you@server`, then open `http://127.0.0.1:8650/` locally.

Options: `--role agent|relay|panel`, `--listen ADDR`, `--user root` (run as root instead of the `gsagent` user), `--uninstall`. Run `./install.sh --help` for all of them.

## 3. Sign in and create a game server

1. Open the panel (`http://127.0.0.1:8650/`) and sign in as `admin` with the printed password. Change the password under the account menu.
2. Press **New server**, pick a game (Minecraft: Java Edition, OpenTTD, or your own template), give it a name and fill in the settings. For Minecraft tick **Accept the Minecraft EULA**.
3. Press **Install**. The panel downloads everything the game needs (Minecraft brings its own Java), which takes a minute or two.
4. Press **Start** and watch the console.
5. Optional: under **Saves**, upload an existing world (a zip of the world folder) or an OpenTTD `.sav`, stop the server and **Restore** it.

**Already have a game server installed?** Press **New server**, choose **Use a game that is already installed**, and type or browse to its folder. The agent recognises Minecraft and OpenTTD servers and fills in their settings; for any other game it lists the programs it found so you can pick the server program and add its arguments. Nothing is downloaded, and deleting the server in the panel never deletes the game folder. On Linux the agent runs as the `gsagent` user, so give it access first, for example `sudo chown -R gsagent: /opt/mygame`. In Docker, only folders you mount into the container can be used.

On your home network players can already join at `<this machine's IP>:<port>` (the port is shown on the server card), if your firewall allows it. For players outside, continue below.

## 4. Let players in from outside

### A. VPS relay

Players connect to the VPS's address like any public server. Your home IP stays hidden and no ports are opened at home.

```
players ──► VPS (public IP) ◄── outgoing tunnel ── home machine (gsagent)
```

**On the VPS** (any Linux VPS with a public IPv4 address):

```sh
# copy the Linux release to the VPS, or download it there, then:
tar -xzf gsagent-vX.Y.Z-linux-amd64.tar.gz
cd gsagent-vX.Y.Z-linux-amd64
sudo ./install.sh --role relay
```

It installs the `gsagent-relay` service and prints three things. Copy them:

```
  In the web panel open Network, choose "VPS relay" and enter:
    Relay address:  <this server's public IP or name>:7835
    Token:          gsr_...
    Fingerprint:    1c21 2196 ...
```

Open the VPS firewall for the tunnel and the game ports. With `ufw` the script opens 7835 for you; add the game ports:

```sh
sudo ufw allow 25565/tcp           # Minecraft
sudo ufw allow 3979/tcp; sudo ufw allow 3979/udp   # OpenTTD
```

Many VPS providers also have a firewall in their web console (security groups, cloud firewall); open the same ports there.

**In the panel at home:** open **Network**, choose **VPS relay**, enter the relay address (`<VPS IP>:7835`), token and fingerprint, and **Save**. Within a few seconds the relay card shows **Connected** and each game port as **Open**. The **Addresses** card shows what players use, for example `203.0.113.10:25565`.

Tips:

- Give the VPS a domain name (an A record such as `play.example.com`) and set `"public_host": "play.example.com"` in `/var/lib/gsagent/relay.json` on the VPS, then `sudo systemctl restart gsagent-relay`. Players then use `play.example.com:25565`.
- To manage servers from anywhere, set **Publish the web panel on port** (for example `8443`) on the Network page and open that port on the VPS. See [NETWORKING.md](NETWORKING.md#3-publishing-the-panel-through-the-relay-optional) for a proper HTTPS certificate with Caddy.
- Several home machines can share one relay. Create a token for each with `sudo gsagent relay token create NAME` on the VPS.

### B. Tailscale

1. Install Tailscale on the game server machine (<https://tailscale.com/download>) and sign in. On Linux the install script already allowed the `gsagent` user to control Tailscale; if you installed Tailscale afterwards run `sudo tailscale set --operator=gsagent`.
2. In the panel open **Network**, choose **Tailscale**, and **Save**. If the card says it is not connected, press **Connect**.
3. Invite players: in the Tailscale admin console open **Machines**, find the game server machine, and **Share** it with each player's email. They install Tailscale and accept.
4. Players connect to the address on the **Addresses** card, for example `homepc.tail1234.ts.net:25565`.

To use the panel from your laptop over Tailscale, install the agent with `--listen 0.0.0.0:8650` (Linux) or `-Listen 0.0.0.0:8650` (Windows) and open `http://homepc.tail1234.ts.net:8650/`.

### C. NetBird

1. Install NetBird on the game server machine (<https://docs.netbird.io/how-to/getting-started#installation>) and connect it (`netbird up`, or the tray app on Windows).
2. In the panel open **Network**, choose **NetBird**, and **Save**.
3. Add players to your NetBird network (dashboard > **Setup Keys** or **Users**) and use an access control policy so they reach only the game server machine.
4. Players connect to the address on the **Addresses** card, for example `homepc.netbird.cloud:3979`.

On Linux, if the panel can't connect NetBird for you, run `sudo netbird up` once yourself; the panel picks up the status either way.

## 5. Day-to-day

### Services

| Role | Service name | Runs |
|---|---|---|
| Game server machine | `gsagent` | `gsagent serve`: game servers, API and web panel (port 8650) |
| VPS relay | `gsagent-relay` | `gsagent relay`: tunnel on 7835 plus forwarded game ports |
| Panel only | `gsagent-panel` | `gsagent panel`: web panel managing other machines (port 8660) |

The same commands work on Windows (in an Administrator terminal) and Linux (with `sudo`):

```sh
gsagent service status --all
gsagent service restart                 # the agent; add --role relay / --role panel for the others
gsagent service stop
gsagent service start
```

Stopping or restarting the agent first stops every game server cleanly (Minecraft saves the world). Servers with auto-start on come back up when the agent starts.

Logs:

- Linux: `sudo journalctl -u gsagent -f` (or `-u gsagent-relay`)
- Windows: `C:\ProgramData\GameServerAgent\logs\gsagent.log`
- Each game server's console log is in the panel, and under `servers/<id>/logs/` in the data folder.

Command-line tools such as `sudo gsagent user reset-password admin` or `sudo gsagent token create NAME` work on the running install. On Linux they automatically run as the `gsagent` user so file ownership stays right.

### Updating

```sh
sudo gsagent update --check    # is there a newer release?
sudo gsagent update            # download, verify, replace the program, restart the services
```

On Windows run the same in an Administrator terminal, without `sudo`. The update checks the release's SHA-256 checksum before installing, and restarts whichever services are running (game servers stop cleanly and auto-start ones come back). To go back to an earlier version: `gsagent update --to v1.0.0`.

While the GitHub repository is private, the updater needs a GitHub token that can read it: create a fine-grained token with read access to this repository's contents and run `sudo GSAGENT_GITHUB_TOKEN=github_pat_... gsagent update`, or pass `--token`.

You can also update by downloading the new release and running the installer again (`install.cmd` or `sudo ./install.sh`): it keeps all servers, saves and settings. With the `.deb`, install the new `.deb`; with Docker, pull the new image.

### Backups

Everything is in the data folder (`C:\ProgramData\GameServerAgent` or `/var/lib/gsagent`). Stop the service and copy that folder to back up the whole machine. For individual worlds, use **Saves > Back up now** in the panel and download the backup.

### Uninstalling

- Windows: run `install.cmd -Uninstall` from the install folder (`C:\Program Files\GameServerAgent`) or the original download.
- Linux: `sudo ./install.sh --uninstall`, or `sudo apt remove gsagent` for the `.deb`.

Both keep the data folder; delete it yourself to remove all servers and saves.

## Other ways to install

### Debian and Ubuntu package

```sh
sudo apt install ./gsagent_X.Y.Z_amd64.deb
sudo gsagent service install                 # game server machine
# or: sudo gsagent service install --role relay
```

`gsagent service install` creates the `gsagent` user, sets up the systemd service and prints the sign-in. Installing a newer `.deb` restarts the running services.

### Docker

One image runs every role: `ghcr.io/chezokid44/gsagent` (x86-64 and ARM64). While the repository is private, log in first with `docker login ghcr.io` using a GitHub token with `read:packages`. Ready-made compose files are in [packaging/docker](../packaging/docker):

```sh
docker compose -f compose.agent.yml up -d     # game server machine
docker compose -f compose.agent.yml logs      # shows the panel setup code on first start
docker compose -f compose.relay.yml up -d     # VPS relay; logs show token and fingerprint
```

The agent and relay use host networking, because game servers and relay ports are opened at runtime. Data is kept in a named volume mounted at `/data`. Run commands inside with `docker compose exec gsagent gsagent user add NAME`. To update: `docker compose pull && docker compose up -d`. The container runs as a non-root user, so a relay inside Docker can only publish ports 1024 and up; to publish the panel on 443 add `user: root` to the service.

Tailscale and NetBird need their client on the Docker host; the panel then shows their status but can't connect them from inside the container. Run `tailscale up` or `netbird up` on the host.

### Panel on another machine

To manage several game server machines from one place (for example a cloud VM), install the **panel only** role there (`install.sh --role panel`, `install.cmd -Role panel`, or `compose.panel.yml`). On each game server machine create a token with `sudo gsagent token create panel`, make sure the panel can reach the agent (Tailscale, NetBird, or `--listen` on your LAN), and add it under **Hosts** in the panel. See [PANEL.md](PANEL.md).

## Troubleshooting

**The panel doesn't open.** Check the service is running (`gsagent service status`). The panel listens on `127.0.0.1` unless you installed with `--listen`; from another computer use the machine's IP and make sure the firewall allows the port.

**I lost the admin password.** `sudo gsagent user reset-password admin` (Linux) or the same in an Administrator terminal on Windows prints a new one.

**The relay card says "not connected".** Check the relay address and that TCP 7835 is open on the VPS (and its provider's firewall). `sudo journalctl -u gsagent-relay -f` on the VPS shows connection attempts. A wrong fingerprint or token is reported on the Network page.

**Players can connect over the relay but the game times out.** Open the game ports (TCP and UDP where the game uses it) on the VPS firewall.

**Tailscale "Connect" fails on Linux.** Run `sudo tailscale set --operator=gsagent` once, or `sudo tailscale up` yourself.

**A game server won't start.** Open its console in the panel; the install log and console log show the reason (for Minecraft usually the EULA or not enough memory).

**Windows: the service won't start.** Read `C:\ProgramData\GameServerAgent\logs\gsagent.log`. A port already in use is the most common cause; install with `-Listen 127.0.0.1:8651` to move the panel.

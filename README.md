# Game Server System

A self-hosted manager for running multiple dedicated game servers from one machine, with a web panel for admins and private networking so nothing has to be exposed to the internet.

> **Status:** planning. The plan below is a draft under review. No code yet.

## Goals

- **Multiple games:** Minecraft, OpenTTD, and any game that ships a dedicated server, added through game templates.
- **Cross-platform hosts:** runs on both Windows and Linux.
- **Web panel for admins:** start/stop servers, view logs, upload and restore game saves. Reachable on the local network or from the cloud.
- **No open ports:** host from a home network without port forwarding, DDNS or a static public IP. The admin picks one of:
  - **Tailscale**
  - **NetBird**
  - **VPS relay proxy:** a small external VPS that hides the home server's IP and forwards player traffic over a private tunnel.
- **UI language:** English.

## Draft plan

1. **Core server agent:** cross-platform service that manages game server processes, driven by game templates (install, start/stop, ports, config), with save upload and restore.
2. **Web panel:** admin UI on top of the agent: server control, logs, save management, authentication.
3. **Private networking:** pluggable Tailscale, NetBird and VPS relay options, selectable by the admin.
4. **Packaging and docs:** installers for Windows and Linux, Docker images, and setup guides.

## Licence

To be decided. See [LICENSE](LICENSE).

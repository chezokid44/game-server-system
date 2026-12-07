# Web panel

The web panel is the admin UI for one or more agents. It is built into `gsagent`, so there is nothing extra to install.

From the panel admins can:

- see every server on every host, with state, ports, uptime and memory
- create servers from game templates (forms come from the template's settings and ports)
- install, start, stop, restart and kill servers, and reinstall to update
- watch the live console and send console commands
- upload saves (a zip of the save folder, or a single save file for games such as OpenTTD), back up, download, restore and delete them
- change a server's settings, ports and options, or delete it
- add, edit and remove hosts, and manage panel users
- see each server's address and how many players are online on the server list, and on a server's **Details** tab every address players can use (private network or VPS relay, and the local network) with copy buttons, plus the names of the players online
- choose each host's network option (Tailscale, NetBird or VPS relay) and see the addresses players use, under **Network** (see [NETWORKING.md](NETWORKING.md))

## Where to run it

**On the game server machine (simplest).** `gsagent serve` serves the panel on the same address as the API. Open `http://127.0.0.1:8650/` on that machine. To open it from other machines, listen on all addresses with `gsagent serve --listen 0.0.0.0:8650` (or `"listen"` in `agent.json`) and open `http://<machine address>:8650/`.

**On another machine or a cloud VM.** `gsagent panel` runs only the panel, without game servers. By default it listens on `127.0.0.1:8660`; change it with `--listen` or `"listen"` in `panel.json`. Then add each game server machine as a host (below).

Either way the panel can manage several hosts. The built-in panel of `gsagent serve` always includes its own machine as "This machine".

Turn the built-in panel off with `gsagent serve --no-panel` or `"disable_panel": true` in `agent.json`.

## First sign-in

The first time the panel starts without any users, the console prints a setup code:

```
  Web panel first run: open the panel in a browser and enter this setup code
  to create the first admin account:

      K7QM-3XPA
```

Open the panel, enter the code, and choose a username and password. The code changes on every restart and stops working once a user exists.

You can also create users on the command line. These print a random password, which can then be changed in the panel under the account menu:

```sh
gsagent user add NAME
gsagent user list
gsagent user reset-password NAME
gsagent user remove NAME
```

Add `--data DIR` if the agent uses a non-default data folder. Changes apply to a running panel straight away.

All users are admins with full access. After 5 wrong passwords from one address, sign-in from it is blocked for 5 minutes.

## Adding hosts

On the game server machine:

1. Let the API accept connections from the panel: `gsagent serve --listen 0.0.0.0:8650` (or set `"listen"` in `agent.json`).
2. Create a token for the panel: `gsagent token create panel`.

In the panel open **Hosts**, and add the host with its address (for example `http://192.168.1.20:8650` or a Tailscale/NetBird address) and the token. The panel checks the connection before saving.

The panel talks to agents from the server side, so browsers never see agent tokens and agents need no `allowed_origins` setting. Agent tokens are stored in `panel.json`, which is written readable by its owner only.

## Security

- Sessions use an HTTP-only, SameSite=Strict cookie and last 7 days from the last activity (`"session_hours"` in `panel.json`). Changing a password signs out the user's other sessions.
- Passwords are stored as PBKDF2-SHA256 hashes.
- Plain HTTP is fine on `127.0.0.1` and over a private network such as Tailscale or NetBird (see [NETWORKING.md](NETWORKING.md)). Anywhere else, use HTTPS: set `tls_cert` and `tls_key` (in `agent.json` for `gsagent serve`, in `panel.json` for `gsagent panel`), or put the panel behind an HTTPS reverse proxy that sets `X-Forwarded-Proto: https`.
- Agents reached over HTTPS with a self-signed certificate can be added with "Skip HTTPS certificate check".

## `panel.json`

Lives in the data folder next to `agent.json`.

| Key | Default | Meaning |
|---|---|---|
| `listen` | `127.0.0.1:8660` | Address for `gsagent panel`. Not used by `gsagent serve`, where the panel shares the API address. |
| `tls_cert`, `tls_key` | empty | Certificate and key for HTTPS with `gsagent panel`. |
| `session_hours` | `168` | How long a sign-in lasts without activity. |
| `users` | | Panel users (managed in the panel or with `gsagent user`). |
| `agents` | | Hosts added in the panel, with their API tokens. |

## Panel API

The browser UI uses these endpoints. Requests that change something must send the header `X-Panel-Request: 1`.

| Method and path | Description |
|---|---|
| `GET /panel/api/session` | Signed-in user, version, and whether first-run setup is needed. |
| `POST /panel/api/setup` | `{"code","username","password"}`: create the first user. |
| `POST /panel/api/login` | `{"username","password"}`: sign in (sets the session cookie). |
| `POST /panel/api/logout` | Sign out. |
| `POST /panel/api/account/password` | `{"current","new"}`. |
| `GET/POST /panel/api/users`, `DELETE /panel/api/users/{name}` | Manage users. |
| `GET/POST /panel/api/agents`, `PATCH/DELETE /panel/api/agents/{host}` | Manage hosts. `GET` includes each host's online state and system info. |
| `/panel/api/agents/{host}/api/v1/...` | Any [agent API](API.md) call, forwarded to that host with its token. The built-in host's ID is `local`. |

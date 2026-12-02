# Private networking

A game server at home normally needs ports opened on the router, plus DDNS or a static IP, and players see your home IP. gsagent offers three ways around that. Pick one per host in the web panel under **Network**.

| | Tailscale | NetBird | VPS relay |
|---|---|---|---|
| Open ports at home | None | None | None |
| Static IP or DDNS | Not needed | Not needed | Not needed |
| Home IP hidden from players | Yes (private network only) | Yes (private network only) | Yes, players see only the VPS |
| What players install | Tailscale, and you share the machine with them | NetBird, and they join your network | Nothing, they connect to the VPS like any public server |
| Extra cost | Free plan is enough for most groups | Free cloud plan, or self-host | A small Linux VPS (1 vCPU, 512 MB is plenty) |
| Good for | Friends and admins you trust | Same, or if you prefer open source and self-hosting | Public or larger communities |

You can combine them: for example the panel only over Tailscale for admins, while players use the VPS relay. Or run the relay tunnel itself over Tailscale/NetBird so the VPS needs only the game ports open (see below).

## Tailscale

1. Install Tailscale on the game server machine from <https://tailscale.com/download> (Windows or Linux).
2. In the panel open **Network**, choose **Tailscale** and save.
3. Under the Tailscale card press **Connect**. Either paste an auth key (create one in the Tailscale admin console under Settings > Keys), or leave it empty and open the sign-in link that appears.
4. The **Addresses** card lists what players connect to, for example `homepc.tail1234.ts.net:25565`.

Players install Tailscale and either join your tailnet or, better, you share just this machine with them (Tailscale admin console > Machines > Share). The admin panel is reachable on the tailnet if the agent listens on all addresses (`gsagent serve --listen 0.0.0.0:8650`), at the URL shown on the Network page.

Self-hosted [Headscale](https://headscale.net) works too: put its URL in **Login server**.

On Linux, connecting from the panel needs the agent to run as root, or a one-time `sudo tailscale set --operator=gsagent` for the user that runs gsagent (the install script does this when Tailscale is already installed). You can always run `tailscale up` yourself instead; the panel picks up the status either way.

## NetBird

1. Install NetBird on the game server machine: <https://docs.netbird.io/how-to/getting-started#installation>.
2. In the panel open **Network**, choose **NetBird** and save.
3. Press **Connect** with a setup key (NetBird dashboard > Setup Keys), or without one to get a sign-in link. For a self-hosted NetBird put its address in **Management URL**.
4. Players join the same NetBird network and connect to the address shown, for example `homepc.netbird.cloud:3979`. Use NetBird access control policies to limit what they can reach.

## VPS relay

The relay is part of `gsagent`, so the same download runs on the VPS. The game server machine makes an **outgoing** connection to the relay and keeps it open; the relay listens on the game ports and sends players' traffic down that connection. Nothing at home is opened, and players only ever see the VPS's IP.

```
 players ──► VPS relay  :25565 tcp, :3979 tcp+udp, :8443 panel
                ▲
                │ outgoing TLS tunnel (port 7835), started from home
                │
             home PC running gsagent serve
```

- TCP and UDP are both forwarded (OpenTTD and many Steam games use UDP).
- All tunnel traffic is TLS. The agent checks the relay's certificate fingerprint, so nobody can pretend to be your relay.
- Agents authenticate with a relay token. Several agents (homes) can share one relay, as long as they use different ports.
- The relay forwards every server's player ports automatically, and picks up new servers and port changes within a few seconds. Ports a template marks `"private": true` (such as OpenTTD's admin port) are never forwarded.

### 1. Set up the VPS

Any small Linux VPS works (x64 or ARM64). On it:

```sh
# download and unpack the Linux release for your VPS from the Releases page, then:
sudo ./install.sh --role relay
```

This installs the `gsagent-relay` service, which starts at boot. (To try it out in the foreground instead, run `sudo ./gsagent relay`.)

It prints what to enter in the panel:

```
  Game Server Relay v0.3.0

  In the web panel open Network, choose "VPS relay" and enter:

      Relay address:  <this server's IP or name>:7835
      Token:          gsr_k3J...
      Fingerprint:    00c3 0177 6df2 095a 92d7 4779 e81c b2c0 1f77 f307 abc9 82f7 6108 56bd 107b ba47
```

Copy the token now; it is shown only once. You can create more with `gsagent relay token create NAME` (one per home machine), list them with `gsagent relay token list` and revoke them with `gsagent relay token revoke NAME`. `gsagent relay info` shows the fingerprint again.

Open the VPS firewall (and the provider's cloud firewall) for:

- the tunnel port, **7835/tcp** (not needed if you run the tunnel over Tailscale or NetBird, below)
- each game port, TCP and/or UDP as the game needs (for example `25565/tcp` for Minecraft, `3979/tcp` and `3979/udp` for OpenTTD)
- the panel port if you publish the panel (for example `8443/tcp`)

With ufw: `sudo ufw allow 7835/tcp && sudo ufw allow 25565/tcp && sudo ufw allow 3979`.

Relay logs: `sudo journalctl -u gsagent-relay -f`. After editing `relay.json`, restart it with `sudo gsagent service restart --role relay`. Step-by-step setup for the whole system is in [INSTALL.md](INSTALL.md).

### 2. Connect the game server machine

In the panel open **Network**, choose **VPS relay**, fill in the relay address, token and fingerprint, and save. Within a few seconds the VPS relay card shows **Connected** and each forwarded port as **Open**. The **Addresses** card lists what players use, for example `203.0.113.10:25565`.

If the VPS has a domain name, set `"public_host": "play.example.com"` in the relay's `relay.json` so the panel shows that name instead of the IP.

### 3. Publishing the panel through the relay (optional)

Set **Publish the web panel on port**, for example `8443`. The panel and API are then at `https://<vps>:8443/`. By default the relay uses its own self-signed certificate, so browsers show a warning the first time. For a proper certificate either:

- set `"tls_cert"` and `"tls_key"` in `relay.json` to a certificate for your domain (for example from certbot) and restart the relay, or
- put Caddy on the VPS in front of it: set `"panel_tls": "off"` in `relay.json` (the relay then listens on that port on `127.0.0.1` only, in plain HTTP), and in the Caddyfile:

  ```
  panel.example.com {
      reverse_proxy 127.0.0.1:8443
  }
  ```

The panel still needs a sign-in, and repeated wrong passwords are blocked per visitor IP (the relay passes the real IP to the agent). If only admins need the panel, reaching it over Tailscale/NetBird instead keeps it off the internet entirely.

### Running the tunnel over Tailscale or NetBird

To keep even the tunnel port closed on the VPS, install Tailscale or NetBird on both the VPS and the game server machine, and use the VPS's private IP as the relay address (for example `100.64.0.5:7835`). Then bind the tunnel to it in `relay.json` (`"listen": "100.64.0.5:7835"`) and set `"public_host"` to the VPS's public IP or name so player addresses stay right. Only the game ports remain open on the VPS.

### relay.json

Lives in the relay's data folder (`/var/lib/gsagent` as root, `~/.local/share/gsagent` otherwise, or `--data DIR`).

| Key | Default | Meaning |
|---|---|---|
| `listen` | `:7835` | Tunnel address agents connect to. `--listen` changes and saves it. |
| `public_bind` | all addresses | Address the forwarded game ports listen on. |
| `public_host` | the address the agent dialled | Name or IP shown to players in the panel. |
| `allow_ports` | `1024-65535` | Ports agents may open, e.g. `25565,3979,27000-27100`. |
| `panel_tls` | empty | Empty: HTTPS with `tls_cert`/`tls_key` if set, otherwise the relay's self-signed certificate. `off`: plain HTTP on 127.0.0.1 for a reverse proxy. |
| `tls_cert`, `tls_key` | empty | Certificate for the published panel. |
| `tokens` | | Agent tokens (hashes only). |

The tunnel certificate is `relay-cert.pem`/`relay-key.pem` next to `relay.json`. Keep them: a new certificate has a new fingerprint and every agent would need it entered again.

### Things to know

- Game servers see every player as coming from `127.0.0.1`, so IP bans inside the game don't work through the relay. Use the game's player-name or account bans instead.
- UDP is carried inside the TCP tunnel. That is fine for most games, but on a lossy home connection fast action games can feel less smooth than a direct connection.
- Each relay port can belong to one agent at a time. If two homes use the same game port, change one server's port in the panel.
- The agent reconnects automatically if the VPS or home connection drops, waiting a little longer after each failed try (up to a minute).

## Troubleshooting

| Problem | What to check |
|---|---|
| Relay shows "the relay did not accept this token" | Token mistyped or revoked. Create a new one with `gsagent relay token create NAME` and enter it. |
| "fingerprint does not match" | The fingerprint is wrong, the relay's certificate files were deleted, or something is intercepting the connection. Compare with `gsagent relay info`. |
| Relay stuck on "Connecting" | Tunnel port blocked by the VPS firewall or provider firewall, or wrong address. Test with `nc -vz <vps> 7835` from home. |
| A port shows "Failed: address already in use" | Something else on the VPS uses that port, or another agent claimed it. |
| A port shows "not allowed by the relay" | Widen `allow_ports` in `relay.json` and restart the relay. |
| Players can't connect but the port is Open | The VPS firewall is blocking the game port, or UDP isn't allowed for a game that needs it. |
| Tailscale/NetBird shows "Not installed" | Install it. On Windows the agent also looks in `C:\Program Files\Tailscale` and `C:\Program Files\Netbird`. |
| Connect fails with a permissions error | See the Linux note under Tailscale; on Windows run gsagent as an administrator. |

# Game templates

A template is a JSON file that tells the agent how to install, configure, start and stop one game's dedicated server. Minecraft (Java) and OpenTTD are built in. To add a game, write a template and drop it into the `templates` folder in the agent's data directory, then restart the agent or call `POST /api/v1/templates/reload`. A file with the same `id` as a built-in template replaces it. `gsagent templates` lists what is loaded.

The built-in templates are good examples: [minecraft-java.json](../internal/templates/builtin/minecraft-java.json) and [openttd.json](../internal/templates/builtin/openttd.json).

## Template variables

Most strings are [Go templates](https://pkg.go.dev/text/template) and can use:

| Variable | Value |
|---|---|
| `{{.Settings.key}}` | A setting's value (always a string) |
| `{{.Ports.name}}` | An allocated port number |
| `{{.Vars.key}}` | Values recorded by install steps (e.g. `java_major`) |
| `{{.ServerDir}}` | Absolute path of the server's files folder |
| `{{.OS}}`, `{{.Arch}}` | `linux` or `windows`; `amd64` or `arm64` |
| `{{.Exe}}` | `.exe` on Windows, empty on Linux |
| `{{.ID}}`, `{{.Name}}` | Server id and name |

Example: `"{{if eq .OS \"windows\"}}win64{{else}}linux{{end}}"`.

## Fields

```jsonc
{
  "id": "mygame",                 // lowercase letters, digits, - and _
  "name": "My Game",
  "description": "...",
  "website": "https://...",
  "platforms": ["linux", "windows/amd64"],   // optional; OS or OS/arch

  "settings": [                   // shown to admins; values are strings
    {"key": "max_players", "label": "Max players", "type": "int", "default": "16"},
    {"key": "mode", "type": "select", "options": ["a", "b"], "default": "a"},
    {"key": "pvp", "type": "bool", "default": "true"},
    {"key": "join_password", "label": "Join password", "type": "password"}  // masked, see below
  ],
  "ports": [                      // allocated per server, avoiding clashes
    {"name": "game", "default": 2456, "protocol": "udp"},  // tcp, udp or both
    {"name": "rcon", "default": 25575, "private": true}     // private: never forwarded through the VPS relay
  ],
  "requires": [                   // checked before every start
    {"setting": "accept_eula", "equals": "true", "message": "Accept the EULA first"}
  ],

  "install": [ /* steps, below */ ],
  "files":   [ /* config files written before every start, below */ ],

  "start": {
    "command": "bin/server{{.Exe}}",            // relative to the server folder, absolute, or a name on PATH
    "args": ["-port", "{{.Ports.game}}", "{{if eq .Settings.pvp \"true\"}}-pvp{{end}}"],  // empty args are dropped
    "args_line": "{{.Settings.extra_args}}",   // optional: rendered, then split like a shell command line and added after args
    "env": {"SERVER_NAME": "{{.Name}}"},
    "workdir": ""                                // optional, relative to the server folder
  },
  "stop": {"command": "quit", "timeout_seconds": 30},   // console command (Go template); killed after the timeout
  "console": {"type": "openttd-admin", "port": "admin", "os": "windows"},  // optional, see below
  "ready_pattern": "Server started",                    // regex on console output; optional
  "query": {"type": "a2s", "port": "game"},             // optional: how to count players, see below

  "saves": {
    "dir": "saves",                    // folder backed up and replaced on restore
    "marker": "world.db",              // optional: finds the save root inside uploaded zips
    "file_extensions": [".sav"],       // optional: allow single-file uploads
    "file_extensions_setting": "exts", // optional: a setting with more extensions, separated by spaces
    "load_setting": "load_save",       // optional: set to the restored file's path
    "pre_backup_command": "save",      // optional: sent before backing up a running server
    "pre_backup_wait_seconds": 5,
    "exclude": ["session.lock"]        // optional: file names left out of backups
  }
}
```

A `start.command` without a slash is looked for in the server folder first, then on `PATH`.

If `stop.command` is empty (after rendering) the agent sends SIGTERM on Linux and ends the process on Windows.

Settings of type `password` hold secrets such as a join password. The panel shows them masked with a **View** button, the server status leaves their values out (it lists which ones are set in `secrets_set`), `gsagent detect` prints them as hidden, and the value is only handed out by `GET /api/v1/servers/{id}/secrets/{key}`. Put such a value in a config file marked `"private": true` (see below), so only the agent's user can read it. Values cannot contain line breaks.

Console commands (and the stop command) go to the server's stdin unless `console` says otherwise. `"type": "openttd-admin"` sends them over OpenTTD's admin port instead, logging in with `{{.Secret}}`, a random password the agent keeps per server. OpenTTD needs this on Windows, where its dedicated server does not read stdin.

## Games that are already installed

Admins can add a game that is already on the machine (New server, **Use a game that is already installed** in the panel, or `install_dir` in the API). The server folder is then the game's own folder: every path in the template is relative to it, and install steps never run. Templates do not need anything special for this, but settings that say where things are (like the built-in Minecraft template's `jar` and `level_name`, or OpenTTD's `program_dir`) let the same template fit installs that were not made by the agent.

The built-in `custom` template covers any other game. Its settings are the program to run, its arguments (`args_line`, where `{{.Ports.game}}` also works), the stop command, the save folder and extra save file types. It has one `game` port (TCP and UDP) and no install steps. The panel only offers it for existing installs.

## Player counts

`query` tells the agent how to ask a running server how many players are online. The panel shows the count on the server list and the player names on the server's Details tab. The agent connects to the named port on `127.0.0.1`.

| Type | Games | How |
|---|---|---|
| `minecraft` | Minecraft Java (vanilla, Paper, Fabric, Forge...) | Server list ping on the game port. Gives online, max and up to 12 names. |
| `openttd-admin` | OpenTTD | Runs `clients` over the admin port with `{{.Secret}}` as password, so the template must set `network.admin_password` to `{{.Secret}}`. |
| `a2s` | Steam/Source query: Valheim, Rust, ARK, CS2, Garry's Mod, Project Zomboid, 7 Days to Die and many more | A2S_INFO over UDP, plus A2S_PLAYER for names when the game answers it. Point `port` at the game's query port (often the game port, or the game port + 1 for Valheim). |

Without `query` (or with `"type": "none"`) the player count shows as unknown.

## Install steps

Every step can have `"os": "linux"` or `"os": "windows"` to run on one OS only, and `"when": "{{...}}"` to run only when the condition renders to something other than empty or `false`. Paths are relative to the server folder and cannot escape it.

| Type | Fields | What it does |
|---|---|---|
| `download` | `url`, `dest`, `extract`, `strip_top_level`, `clean`, `sha256` | Downloads a file (cached in the data folder). With `extract`, unpacks zip, tar, tar.gz or tar.xz into `dest`; `strip_top_level` drops a single wrapping folder; `clean` empties `dest` first. |
| `mojang-server` | `version`, `dest` | Downloads the official Minecraft server jar (`latest`, `snapshot` or an exact version) and records `.Vars.mc_version` and `.Vars.java_major`. |
| `steamcmd` | `app_id`, `dest`, `beta`, `platform` | Installs or updates a Steam dedicated server with SteamCMD (downloaded once and shared). `platform` forces `windows` or `linux` depots. On Linux SteamCMD needs 32-bit libraries (`lib32gcc-s1` on Debian/Ubuntu). |
| `run` | `command`, `args` | Runs a command in the server folder, e.g. a mod loader installer. |
| `write` | `path`, `content` | Writes a file. |
| `mkdir` | `path` | Creates a folder. |

## Config files

`files` are written before every start, so settings changes apply on the next start:

| Format | Fields | Behaviour |
|---|---|---|
| `text` (default) | `content`, `overwrite` | Writes `content`. Without `overwrite` the file is only created if missing, so admins can edit it afterwards. |
| `properties` | `values` | Sets `key=value` lines in a Java-style properties file and keeps every other line. |
| `ini` | `values` with `section.key` names | Sets keys in an INI file, adding sections as needed, and keeps everything else. |

Add `"private": true` to a file that holds a password: it is written readable by the agent's user only (mode 0600 on Linux and macOS; on Windows the folder's permissions apply). The agent's own `server.json` for each server is always private.

## Example: a SteamCMD game

An untested sketch for a Valheim dedicated server:

```json
{
  "id": "valheim",
  "name": "Valheim",
  "settings": [
    {"key": "world", "default": "Dedicated"},
    {"key": "password", "label": "Server password (5+ characters)", "type": "password", "default": "changeme"}
  ],
  "ports": [
    {"name": "game", "default": 2456, "protocol": "udp"},
    {"name": "query", "default": 2457, "protocol": "udp", "description": "Steam query port (game port + 1)"}
  ],
  "install": [{"type": "steamcmd", "app_id": "896660", "dest": "game"}],
  "start": {
    "command": "game/valheim_server{{if eq .OS \"windows\"}}.exe{{else}}.x86_64{{end}}",
    "args": ["-nographics", "-batchmode", "-name", "{{.Name}}", "-port", "{{.Ports.game}}",
             "-world", "{{.Settings.world}}", "-password", "{{.Settings.password}}",
             "-savedir", "{{.ServerDir}}/saves"]
  },
  "ready_pattern": "Game server connected",
  "query": {"type": "a2s", "port": "query"},
  "saves": {"dir": "saves"}
}
```

Valheim uses the port and the two above it, so leave a gap when you run more than one. Valheim answers Steam queries on the game port + 1, so keep the `query` port one above `game`.

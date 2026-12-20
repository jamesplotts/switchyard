# Switchyard — Git Mod Manager for Railroader

[![License: MITNC-1.0](https://img.shields.io/badge/License-MITNC--1.0-red.svg)](https://github.com/the-shop/mitnc/blob/main/LICENSE)

**Switchyard** is a lightweight, single-binary desktop mod manager for **Railroader 0.6+ (Maintenance of Way)** that tracks mod **Git repositories** directly.

Register any GitHub, GitLab, Codeberg/Gitea, or generic Git repository, search GitHub for open-source Railroader mods, check for new releases with one click, and install or update mods straight into your Railroader `Mods/` folder — with staged enable/disable toggling, automatic version backups & rollback, full dependency/conflict/pin tracking, and cross-platform Windows, Linux/Steam Deck, and macOS support.

![Switchyard web UI showing registered Railroader mods](docs/switchyard.png)

## Install

### Windows (One-Line PowerShell Installer — Creates Start Menu & Desktop Icon)
Open PowerShell and run:
```powershell
irm https://raw.githubusercontent.com/jamesplotts/switchyard/main/install.ps1 | iex
```
Or download `switchyard-<version>-windows-amd64.exe` directly from [GitHub Releases](https://github.com/jamesplotts/switchyard/releases/latest), double-click it to launch, and click **Install App Menu & Desktop Icon** under **Settings**.

### Linux / Steam Deck / macOS (One-Line Installer — Creates App Menu & Desktop Icon)
```bash
curl -fsSL https://raw.githubusercontent.com/jamesplotts/switchyard/main/install.sh | bash
```
Or download the `.tar.gz` for your platform from [GitHub Releases](https://github.com/jamesplotts/switchyard/releases/latest), extract it, and run:
```bash
./switchyard-* --install-app
```

## Features

- **Discover Railroader Mods on GitHub**: Built-in **Discover** tab searches GitHub's public Search API for open-source Railroader mods (by keyword, Railroader 0.6/MoW, or `railroader-mod` topic) with 1-click **Register** or **Install**.
- **Register Any Git Repository**: Supports GitHub (`https://github.com/owner/repo` or `owner/repo`), GitLab (including nested groups & self-hosted), Codeberg / Gitea / Forgejo, and generic Git URLs (HTTPS or SSH).
- **Smart Release & Fallback Detection**: Tracks GitHub/GitLab/Gitea Release `.zip` assets (with optional filename filter & pre-release or branch channels), and automatically falls back to git tags or the default branch archive for data mods that don't publish release zips.
- **Full Dependency, Conflict & Version-Pin Tracking**: Checks `required`, `optional`, and `incompatible` entries from `Info.json`, warns before disabling/uninstalling a mod required by others or updating past a version pin (e.g. `==0.2.16`), skips pinned mods during **Update All**, and offers 1-click **Enable / Install / Update / Find on GitHub** buttons right on missing dependencies.
- **Railroader-Aware Archive Installer**: Automatically locates `Info.json` regardless of whether a zip is flat, nested (`Conductor/Info.json`), wrapped (`Mods/Conductor/Info.json`), or a GitHub source archive — and warns cleanly if a C# DLL mod only has a source zip without compiled `.dll` files.
- **Staged Enable / Disable & Rollback**: Toggle mods on/off cleanly without deleting them (moves between Railroader's `Mods/` folder and Switchyard staging). Every update automatically saves a versioned backup for one-click Rollback and preserves untracked user-added files (like custom textures or configs).
- **Mods Folder Scanner**: Inspects all mods currently in `Documents/Railroader/Mods` and offers 1-click **Track Git Repo** for any unmanaged mod whose `Info.json` includes a GitHub/GitLab/Codeberg `url`.
- **Mod Download Watch Folder**: Point Switchyard at a downloads folder (great for manual `.zip` downloads from Nexus Mods or elsewhere) and it watches for new Railroader 0.6+ mod zips, checks `Info.json` before extracting (skipping non-mod zips and legacy pre-0.6 manifests), refuses silent downgrades, holds DLL updates while Railroader is running, and can optionally **auto-install** new zips and **delete the `.zip` after install**.
- **Built-in Self-Update**: Automatically checks GitHub for newer Switchyard releases, shows an in-app update banner (plus a **Switchyard Updates** card in **Settings**), and downloads, verifies, and swaps the binary with 1-click **Update & Restart** on Windows, Linux/Steam Deck, and macOS.
- **Multi-Platform Auto-Detection (Every OS Railroader Runs On)**:
  - **Windows (`amd64` & `arm64`)**: Auto-detects `Documents\Railroader\Mods` (including OneDrive & redirected Documents via the Windows Registry).
  - **Linux & Steam Deck / SteamOS (`amd64` & `arm64`)**: Auto-detects Steam Proton across `~/.local/share/Steam`, `~/.steam`, Flatpak Steam, Snap Steam, SD cards / extra libraries via `libraryfolders.vdf` (AppID `1683150`), and Bottles/Wine prefixes.
  - **macOS (`arm64` Apple Silicon & `amd64` Intel)**: Auto-detects CrossOver, Whisky, and Heroic/Wine bottles containing `Railroader/Mods` (plus native `~/Documents/Railroader/Mods`).
- **Localhost-Only Security**: Binds strictly to `127.0.0.1` (never exposed to LAN/network), enforces loopback `Host` validation (DNS-rebinding protection), requires a custom `X-Switchyard-Request` header + `Origin`/`Sec-Fetch-Site` validation on all mutating routes, and sets strict CSP/framing headers.
- **New Mods on railroadermods.com**: Every check also reads the [railroadermods.com](https://railroadermods.com/) mod list and compares it with the last one. New mods get a desktop notification and a banner with a 1-click **Install** for each (they stay listed until you dismiss them, install them, or a week passes). `--check` prints them too.
- **Downloads from railroadermods.com**: For a mod listed on railroadermods.com, Switchyard downloads the site's copy of the release (the one the site has virus-scanned and reviewed) when the site has the same version, and falls back to the repository's own release asset if the site can't serve it. The site counts each download per mod per day and notes that it came from Switchyard; it also counts roughly how many Switchyard installs check in each day, without storing IP addresses (see the site's [privacy policy](https://railroadermods.com/privacy)). Your GitHub/GitLab/Gitea tokens are only ever sent to those services, never to the site.
- **Bulk Import & Shareable Packs**: Import multiple repo URLs at once (or paste a `railroader-mods` `mods.json`), or export a `switchyard-mods-pack.json` to share with friends / multiplayer groups.


## In-game updates (Switchyard Link)

The **[Switchyard Link](https://github.com/jamesplotts/switchyardlink)** mod shows available updates and new railroadermods.com mods inside Railroader, and lets you queue them to install. Settings has a one-click install for it. The mod never goes online itself; it only talks to Switchyard on your computer. Railroader keeps mod files open while it runs, so Switchyard installs the queued updates as soon as the game closes (and can start it again through Steam).

While running, Switchyard writes its port to `Documents/Railroader/switchyard.json` (next to the `Mods` folder) so the mod can find it. The mod uses these local endpoints, which need the `X-Switchyard-Request: 1` header like every other mutating call:

| Endpoint | Purpose |
|---|---|
| `GET /api/game/status` | Available updates, the current queue, and new mods on railroadermods.com (`site`) |
| `POST /api/game/check` | Check every tracked mod, then return the status |
| `POST /api/game/queue` | `{"ids": [...], "all": false, "relaunch": false}` sets the queue (empty clears it) |
| `POST /api/game/queue-new` | `{"slug": "...", "queue": true, "relaunch": false}` adds a new railroadermods.com mod and queues it to install (`queue: false` takes it off) |
| `POST /api/game/queue-watch` | `{"fileName": "...", "all": false, "queue": true, "relaunch": false}` queues (or unqueues) pending watch-folder mod zip(s) to install when Railroader closes |
| `POST /api/game/open-mod` | `{"slug": "..."}` opens Switchyard's Discover tab in your browser showing a brief description and link to that mod (empty slug shows all new mods) |
| `POST /api/game/open-ui` | `{"view": "settings"}` opens Switchyard in your browser to the given tab (`mods`, `discover`, `detected`, `link`, `logs`, `settings`) |
| `POST /api/site/dismiss` | Clears the new-mods list |
| `POST /api/game/heartbeat` | Sent every 10 s while the game runs |
| `POST /api/game/exit` | Sent when the game quits; the queue installs a few seconds later |

If the heartbeats stop without an exit notice (a crash), the queue installs after 45 seconds.

## Useful CLI Flags

```bash
# Install binary + App Menu & Desktop shortcut
switchyard --install-app

# Remove App Menu & Desktop shortcuts
switchyard --uninstall-app

# Run on a custom port without opening a browser tab
switchyard --port 18080 --no-browser

# Override Railroader Mods folder
switchyard --mods-dir "/path/to/Railroader/Mods"

# Headless CLI: register a repo and install immediately
switchyard --add jamesplotts/conductor --install

# Headless CLI: check all registered mods for updates
switchyard --check

# Headless CLI: check and install all available updates
switchyard --update-all
```

## Building from Source

Requires Go 1.24+ (zero external module dependencies):

```bash
# Run tests
go test -race ./...

# Build for current OS
go build -o switchyard .

# Cross-compile & package for Windows, Linux, and macOS into dist/
./scripts/build.sh 0.1.0
```

## License

[MIT + NO CLAUDE (MITNC-1.0)](LICENSE)

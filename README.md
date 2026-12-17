# res-watch

See what each **app or process** on a machine is using, live: CPU (including **per core**), GPU, memory and disk I/O, in 2D and 3D charts. It is a single Go binary with the web UI built in (ECharts charts, styled with Tailwind CSS v4), and it runs on your laptop or on a VPS: Linux, macOS or Windows.

<picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/overview-dark.png"><img alt="Overview: two processes and the python app selected" src="docs/screenshots/overview.png"></picture>

- **Apps / Processes / Tree** sidebar. Processes are grouped into apps, for example all 23 Chrome processes become one `chrome` app. You can chart a whole app, a single process, or a mix of both. **Group by** can also group by executable or by user.
- **Filters:** mine/all/system users, hide kernel threads and system services, GPU users only, minimum CPU %, and process status. They are remembered in the browser.
- **Charts start with history:** the server keeps the last minute for every process, so a newly selected item shows it straight away, and your selection comes back after a page reload.
- **Everything you select is shown together:** tick several apps and/or processes and each one gets its own colour in every chart and its own section in Details.
- **CPU per core:** bars stacked by selection over whole-system usage, one core × time heatmap per selection, and a rotatable 3D view stacked by selection (it keeps your camera angle; hidden on phones narrower than 480px). Per-process per-core usage is Linux only, see [Notes](#notes).
- **GPU:** every GPU in the machine, **integrated ones included** (Intel, AMD APUs, Apple silicon), each marked integrated or discrete: utilisation, memory, temperature, power, and the engines (SM / memory controller / encoder / decoder on NVIDIA; 3D, video encode and video decode on others), plus GPU use per process. A sleeping laptop dGPU shows as "asleep". Nothing extra to install: see [Notes](#notes) for where each figure comes from.
- **Details:** for an app, CPU per member process and a memory treemap; for a process, its command line, user, threads and open files.
- **Built-in login** for remote servers. It is off on localhost.

## Screenshots

These come from the running app on Linux machines with no GPU. On GitHub they follow your theme: light (4 cores) or dark (16 cores). The app itself does the same, or you can pick a theme with the **Theme** button.

| CPU per core, stacked by selection | One app in detail |
|---|---|
| <picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/cpu-per-core-dark.png"><img alt="CPU per core" src="docs/screenshots/cpu-per-core.png"></picture> | <picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/app-details-dark.png"><img alt="App details" src="docs/screenshots/app-details.png"></picture> |
| **3D view (core × time × usage)** | **Filters and "Group by"** |
| <picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/cpu-3d-dark.png"><img alt="3D view" src="docs/screenshots/cpu-3d.png"></picture> | <picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/filters-dark.png"><img alt="Filters" src="docs/screenshots/filters.png"></picture> |

## Install

Download the file for your system from the [latest release](https://github.com/AbrarDW/res-watch/releases/latest), install it, then open http://localhost:8000. No Go or other tools are needed.

| System | File | Start it |
|---|---|---|
| Windows 10/11 | `…_windows_x64_setup.exe` (ARM: `arm64`) | Start menu → **Start res-watch**, or tick "Start … when I sign in" in the installer |
| macOS | `…_macos_universal.pkg` (Apple silicon and Intel) | `reswatch` in a terminal |
| Debian, Ubuntu | `…_linux_amd64.deb` (ARM: `arm64`): `sudo apt install ./reswatch_….deb` | `systemctl --user enable --now reswatch` |
| Fedora, RHEL, openSUSE | `…_linux_amd64.rpm` (ARM: `arm64`): `sudo dnf install ./reswatch_….rpm` | `systemctl --user enable --now reswatch` |

- **Security warnings:** the installers are not code-signed. On Windows, choose **More info → Run anyway**. On macOS, open the file once, then allow it under **System Settings → Privacy & Security → Open Anyway**. `SHA256SUMS.txt` in the release lets you check the download.
- **Setup wizard:** `reswatch setup` works from an installed copy too (port, start at login, VPS and proxy files). Only its Docker options need a checkout of this repository, because they build the image from source.
- **Uninstall:** Windows Settings → Apps; `sudo apt remove reswatch` / `sudo dnf remove reswatch`; on macOS `sudo rm /usr/local/bin/reswatch && sudo pkgutil --forget dev.reswatch.pkg`. Your settings folder is kept.
- The `.zip` and `.tar.gz` files contain just the program.

## Quick start from source

```bash
git clone <this repo> res-watch && cd res-watch
./setup.sh
```

On Windows (PowerShell):

```powershell
powershell -ExecutionPolicy Bypass -File setup.ps1
```

You need [Go](https://go.dev/dl/) 1.26 or newer to build it (an older Go downloads the right version by itself). The setup script builds `bin/reswatch` (`bin\reswatch.exe` on Windows), and then asks:

1. **Where will you run it?** Local machine only / VPS or remote server / both.
2. **Local:** which OS, and how it should start: manually, at login (systemd user service, LaunchAgent or Task Scheduler), or with Docker.
3. **VPS:** how it runs (systemd, `docker run`, Docker Compose or tmux), what sits in front (SSH tunnel, Caddy, nginx, Traefik, Apache, Cloudflare Tunnel/Access or other), whether HTTPS and a domain are already set up, and whether to use the built-in login or your proxy's SSO.

The script shows numbered steps (`[1/5] Checking Go` … `[5/5] Running the setup wizard`). In a terminal, the slow steps show a spinner; with `--yes`, piped output, or `CI` set, the output is plain text so logs stay clean. The wizard shows `Question X of Y`, where Y updates as your answers open or skip follow-up questions. It lists each file as `[i/N] wrote …`.

It generates **only** the files that match your answers and prints the next steps. Re-run it any time; your previous answers become the defaults, and it shows a diff before it changes a file.

Every question has a flag, so setup can also run without prompts:

```bash
./setup.sh --yes --where vps --run compose --proxy caddy --domain mon.example.com --https docs --auth builtin
```

Run `bin/reswatch setup --help` to see all options.

## Running locally

```bash
bin/reswatch            # Windows: bin\reswatch.exe
```

Then open http://localhost:8000. The binary is self-contained: copy it anywhere and run it. To build it yourself: `go build -o bin/reswatch ./cmd/reswatch`. By default it listens on `127.0.0.1:8000` only, with no login.

| Option | Env var | Default | |
|---|---|---|---|
| `--host` | `RESWATCH_HOST` | `127.0.0.1` | bind address |
| `--port` | `RESWATCH_PORT` | `8000` | |
| `--interval` | `RESWATCH_INTERVAL` | `1` | seconds between samples |
| `--base-path` | `RESWATCH_BASE_PATH` | *(root)* | serve under a sub-path such as `/reswatch` |
| `--auth on/off/auto` | `RESWATCH_AUTH` | `auto` | `auto` turns the login on for non-localhost binds |
| `--no-auth` | | | same as `--auth off` |
| `--trusted-proxy` | `RESWATCH_TRUSTED_PROXY` | off | trust `X-Forwarded-For` / `X-Forwarded-Proto` |
| `--session-hours` | `RESWATCH_SESSION_HOURS` | `12` | login session lifetime |
| `--config-dir` | `RESWATCH_CONFIG_DIR` | `~/.config/reswatch` (`%APPDATA%\reswatch` on Windows) | |

Settings are applied in this order, with later ones winning: defaults, then `config.toml` (written by setup), then env vars, then CLI flags.

**Start at login** (setup writes these files for you):

- Linux: `~/.config/systemd/user/reswatch.service`, enabled with `systemctl --user enable --now reswatch`.
- macOS: `~/Library/LaunchAgents/dev.reswatch.plist`, loaded with `launchctl load -w …`.
- Windows: a Task Scheduler task created with `schtasks /Create /TN res-watch /SC ONLOGON …`. It starts the binary through `conhost.exe --headless`, so no console window opens. The setup output shows the full command.

**Docker on your own machine:** setup writes a `Dockerfile` and prints the `docker run` command. The command includes `--pid=host`, which the container needs to see your processes, and `-p 127.0.0.1:8000:8000` so the port is not exposed.

## Running on a VPS

Never expose port 8000 directly. Keep res-watch on `127.0.0.1` and use one of these:

- **SSH tunnel** (no proxy, no domain needed):

  ```bash
  ssh -N -L 8000:127.0.0.1:8000 you@server
  ```

  Then open http://localhost:8000.
- **Reverse proxy with HTTPS:** setup writes `deploy/Caddyfile`, `deploy/nginx.conf`, `deploy/apache.conf`, `deploy/traefik-dynamic.yml` (or Traefik labels in the compose file), or `deploy/cloudflared.yml`. Each one handles HTTPS, the WebSocket upgrade for `/ws`, the forwarded headers and an optional sub-path, and has its install steps at the top of the file. If you answer that HTTPS still needs setting up, setup also prints the DNS and certificate steps (Caddy's automatic HTTPS, certbot for nginx/Apache, or Traefik ACME).

How it runs on the server:

- **systemd:** `deploy/reswatch.service` runs as your user with a hardened unit:

  ```bash
  sudo cp deploy/reswatch.service /etc/systemd/system/
  sudo systemctl daemon-reload
  sudo systemctl enable --now reswatch
  ```

- **Docker / Compose:** `Dockerfile` (it compiles the binary and copies it into a ~50 MB distroless image), plus `docker-compose.yml` if you chose Compose. Both use `pid: host` / `--pid=host` to see the host's processes, publish only on `127.0.0.1`, and run with a read-only filesystem and all capabilities dropped. GPU metrics need the [NVIDIA Container Toolkit](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/) (`--gpus all`; the GPU lines are added automatically when a GPU is detected).
- **tmux:** setup prints the command to run.

**Login** (single admin user):

```bash
bin/reswatch set-password
```

This prompts for the password without echoing it and writes `~/.config/reswatch/auth.json` with mode 0600. The file stores only a salted scrypt hash.

To configure the login with env vars instead, run:

```bash
bin/reswatch hash-password
```

Put its output in `RESWATCH_USERNAME`, `RESWATCH_PASSWORD_HASH` and `RESWATCH_SECRET_KEY`.

- If the server is started on a non-localhost address with no password configured, it **refuses to start**. If your proxy or SSO already authenticates users (for example Cloudflare Access or oauth2-proxy), start it with `--no-auth`; it prints a warning.
- Sessions use a signed cookie (HttpOnly, SameSite=Strict, and Secure over HTTPS) that lasts 12 h by default. Changing the password logs everyone out. There is a "Log out" button in the top bar.
- Failed logins are rate-limited per IP. After 5 failures the IP is locked out for 30 s, then 1, 2, 4 … minutes, up to 15 min.
- `X-Forwarded-*` headers are only trusted with `--trusted-proxy`. Setup turns this on when you choose a proxy.

**Firewall:** allow only SSH, plus 80/443 if you use a proxy:

```bash
sudo ufw allow OpenSSH
sudo ufw allow 80,443/tcp
sudo ufw enable
```

## Notes

- **Per-core usage of a single process** is only available on Linux. Each thread's CPU time is credited to the core it last ran on (from `/proc/<pid>/task/*/stat`), so a thread that moved mid-interval is counted on its new core; the per-core values always add up to the process total. On macOS and Windows the CPU tab shows whole-system usage per core.
- **App memory** is the sum of the members' RSS by default, so shared pages are counted more than once. On Linux, tick **Fair memory (PSS)** on the Overview tab to split shared pages between the processes using them instead; it is sampled only for what you have selected, and the Details tab shows both.
- **Permissions:** run as a normal user and you'll see everything about your own processes. For other users' processes, some fields (I/O, executable path) show 🔒 n/a unless res-watch runs with more privileges.
- **How processes are grouped into apps:** first macOS `.app` bundles, then Linux systemd/snap/flatpak app scopes (except terminal-like launchers), then the process tree: a process joins its parent if they share an executable or a non-generic install folder.
- **GPU sources:**
  - **Windows:** every GPU through the counters Task Manager uses (busy % per engine, dedicated and shared memory, per-process use); NVIDIA cards also through the driver's NVML library for temperature, power, clock and fan. NVML is read on its own thread because the driver can take hundreds of milliseconds to answer.
  - **Linux:** NVIDIA through NVML; AMD through `amd-smi` when installed, otherwise through the amdgpu driver's sysfs files (busy %, VRAM/GTT, temperature, power, clock); Intel and other GPUs through the kernel's DRM interfaces (clock from sysfs, busy % and per-process use from `/proc/<pid>/fdinfo`, Linux 5.19+). Without root, an Intel GPU's busy % counts only processes you can see (your own). A runtime-suspended GPU is reported asleep and not woken up by polling.
  - **macOS:** Apple silicon, Intel and AMD GPUs through IOKit's accelerator statistics (`ioreg`). macOS has no public per-process GPU figure.
  - If no GPU is found, the GPU tab says "GPU metrics unavailable" and everything else keeps working.

## Development

What's left to do, and in what order, is in [`docs/ROADMAP.md`](docs/ROADMAP.md). To pick the work up on another machine, start with [`docs/HANDOFF.md`](docs/HANDOFF.md).

```bash
go test ./...                              # unit, API and WebSocket tests
go build -o bin/reswatch ./cmd/reswatch    # the binary (CGO_ENABLED=0 works everywhere)
cd web && npm install && npm run build     # only after changing styles: rebuilds static/style.css
```

- `cmd/reswatch/`: the binary's `main`
- `internal/`
  - `monitor/`: sampling (Linux `/proc`, one system snapshot per tick on Windows, gopsutil on macOS), per-core attribution, grouping into apps
  - `gpu/`: GPU metrics: NVML and amd-smi (loaded at run time without cgo), the Windows GPU counters, Linux DRM, macOS IOKit
  - `auth/`: login
  - `server/`: API and WebSocket
  - `config/`: settings layering
  - `setup/` and `templates/`: the setup wizard
  - `cli/`: the command line
- `packaging/`: the Windows, macOS and Linux installers, built by `.github/workflows/release.yml` (see [Releasing](docs/HANDOFF.md#releasing))
- `static/`: frontend, embedded in the binary (ECharts 5.6 and ECharts-GL 2.0.9 are vendored in `static/vendor/`, so it works offline)
- `web/tailwind.css`: the styles, built with Tailwind CSS v4 into `static/style.css` (the built file is committed, so building the binary needs no Node)
- `design/`: the static mockup with sample data (16 cores, a GPU) and its reference images; rebuild them with `node design/render.js`
- `docs/screenshots/`: real screenshots used in this README, each in light and dark (`*-dark.png`)

## Licence

res-watch is released under the [MIT licence](LICENSE). The software it includes keeps its own licences: ECharts is Apache-2.0, ECharts-GL is BSD-3-Clause and Tailwind CSS is MIT (see `static/vendor/LICENSE-*`). The installers and archives contain a `THIRD_PARTY_NOTICES.txt` that also covers Go and the Go modules.

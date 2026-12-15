# res-watch handoff: continuing on your own machine

Written 2026-11-30, when `master` was at `f8e5930` (PR #3 merged) and all 13 CI jobs passed. Updated the same day for the Go rewrite and the Tailwind CSS v4 styles (branch `go-rewrite`). The app is complete against the plan; the only open work is checks that need real hardware (section 5).

If you use Claude Code locally, start it in the repo root. It reads `CLAUDE.md` automatically, and that file points here.

---

## 1. Get it running

```bash
git clone https://github.com/AbrarDW/res-watch.git
cd res-watch
```

**Option A: the installer**, as an end user would run it. It asks where and how the app will run.

```bash
./setup.sh                      # Linux / macOS
```

```powershell
powershell -ExecutionPolicy Bypass -File setup.ps1     # Windows
```

**Option B: a development setup**, without the wizard (needs Go 1.26+):

```bash
go build -o bin/reswatch ./cmd/reswatch
bin/reswatch                                 # http://localhost:8000, no login on localhost
```

On Windows the binary is `bin\reswatch.exe`.

- Builds use `CGO_ENABLED=0` on every OS: no C compiler is needed. GPU libraries (NVML, amd-smi) are loaded at run time, so an NVIDIA machine needs nothing extra.
- Your settings live in `~/.config/reswatch/` (`%APPDATA%\reswatch` on Windows): `config.toml` from setup, and `auth.json` from `set-password`. Set `RESWATCH_CONFIG_DIR` to use a separate folder while testing. Files written by the old Python version (settings, password hashes, session cookies) keep working.

## 2. Tests and checks

| What | Command | Needs |
|---|---|---|
| Unit, API and WebSocket tests | `go test ./...` (and `go vet ./...`, `gofmt -l .`) | Go |
| Styles are up to date | `cd web && npm install && npm run build`, then `git diff static/style.css` | Node |
| Browser smoke test | see below | Node 22, Playwright |
| Proxy configs validated in real nginx, Caddy, Apache, Traefik and cloudflared | `scripts/ci/check-proxy-configs.sh` | Docker, openssl, a Linux `bin/reswatch` |
| Docker image with `--pid=host`, and Compose with login | `scripts/ci/docker-smoke.sh` | Docker with Compose, a Linux `bin/reswatch` |
| Rebuild the design images | `node design/render.js` | Playwright |

Linux-only tests (per-core CPU, PSS, CPU pinning) skip themselves elsewhere. On Windows you can run them in WSL without installing Go there: `GOOS=linux go test -c -o monitor.test ./internal/monitor`, then run `./monitor.test` inside WSL.

To run the browser smoke test:

```bash
cd tests/e2e
npm install
npx playwright install chromium
cd ../..
bin/reswatch &
node tests/e2e/smoke.cjs http://127.0.0.1:8000
```

The smoke test takes these optional environment variables:
- `RW_PIDS=123,456`: busy processes to select
- `RW_SHOTS=dir`: save a screenshot of every view
- `RW_USER` / `RW_PASS`: log in first (server started with `--auth on`)
- `RW_NO_3D=1`: skip the WebGL views

CI (`.github/workflows/ci.yml`) runs all of the above on every PR and on pushes to `master`: `go test` on Linux, macOS and Windows, cross-compiles for six OS/arch pairs, both installers, Docker, the proxy configs, the browser test, and a check that `static/style.css` matches a fresh Tailwind build.

## 3. How the code is laid out

```
cmd/reswatch/      main: hands off to internal/cli
assets.go          embeds static/ and templates/ into the binary
internal/
  cli/             serve (default) | setup | set-password | hash-password | healthcheck; startup safety checks
  config/          layered settings: defaults < config.toml < RESWATCH_* env < CLI flags
  auth/            scrypt hashes, signed session cookie, per-IP login lockout
  monitor/         Collector: one snapshot of every process per tick (CPU/IO from deltas),
                   entities (pid / app / exe / user), 60-sample history for backfill, PSS for watched;
                   sample_linux.go (/proc), sample_windows.go (one NtQuerySystemInformation per tick),
                   sample_other.go (gopsutil, macOS); percore.go (Linux, credited to last core);
                   apps.go: grouping into apps: macOS bundle > Linux cgroup scope > process tree; Windows names
  gpu/             every GPU, merged by Multi: NVML (NVIDIA, polled on its own goroutine), amd-smi
                   (AMD, untested), Windows counters + DXGI (windows.go), Linux DRM sysfs + fdinfo
                   (drm_linux.go), macOS ioreg (darwin.go); vendor libraries loaded at run time
  server/          REST /api/*, WebSocket /ws (hello / subscribe / tick / backfill), static files
  setup/           the setup questions -> only the matching files, from templates/
templates/         deploy files the wizard renders (systemd, LaunchAgent, Dockerfile, compose, proxies)
static/
  index.html, app.js   UI: sidebar (Apps|Processes|Tree), filters, tabs, selection, WebSocket client
  charts.js            ECharts / ECharts-GL option builders, shared with design/mockup.html
  login.html, style.css (built), vendor/ (ECharts 5.6.0, ECharts-GL 2.0.9, vendored for offline use)
web/               tailwind.css (the source of style.css) and the Tailwind CSS v4 build
tests/e2e/         smoke.cjs (Playwright)
packaging/         installers: Inno Setup (Windows), pkgbuild (macOS), nfpm (.deb/.rpm)
scripts/ci/        docker-smoke.sh, check-proxy-configs.sh
design/            mockup.html (sample data), render.js, ref-*.png
docs/              PLAN.md (original design), ROADMAP.md (status), screenshots/, this file
```

**Data flow:**
1. `server.Run` calls `Collector.Tick(specs)` every interval. `specs` is the union of what all clients subscribed to.
2. For each client it sends `{"type":"tick", system, entities}`.
3. On `subscribe`, newly added entities first get a `{"type":"backfill"}` message holding their last 60 samples.
4. The browser keeps one shared timeline (`S.times`) and per-entity history arrays.

## 4. How we work

- **One branch per change.** Branch from the latest `master`, open a PR into `master`, and don't push to `master` directly. A merged PR is done: start the next change from `master` again.
- **CI must be green** before merging. Never skip or disable a test to get green; fix the cause, or make a timing-dependent test robust.
- **You merge.** I don't merge unless you ask.
- **Commits** explain why, not just what. The README and `docs/ROADMAP.md` are updated in the same PR as the feature.

### Releasing

1. Set `Version` in `assets.go` and merge it into `master`.
2. `git switch master && git pull && git tag v1.2.3 && git push origin v1.2.3` (`v1.2.3-rc.1` makes a pre-release).

`.github/workflows/release.yml` then runs the full CI, builds the installers (`packaging/build-*`), installs and starts each one on a clean runner, and publishes the GitHub release with checksums. If any step fails, nothing is published. A tag that doesn't match `assets.go` is rejected.

Pull requests that touch `packaging/` run the same builds and install tests without publishing; so does **Run workflow** in the Actions tab. The files are attached to the run.

Every package contains `LICENSE` and a `THIRD_PARTY_NOTICES.txt`, which `packaging/notices` writes at build time from the linked Go modules and `static/vendor/LICENSE-*`. When you vendor another web library, add its licence there.

The installers are not signed. Signing needs an Apple Developer account (macOS) and a code-signing certificate (Windows).

## 5. What's left: checks on real machines (roadmap 1.2)

These can't be done in a cloud container. Each says what to run, what to expect, and what to send back if it doesn't match.

### 5.1 NVIDIA GPU
1. Run `bin/reswatch` (NVML is loaded from the driver; nothing to install). An RTX 4070 laptop GPU already reported correctly on Windows, in WSL and in Docker with `--gpus all` during the Go rewrite.
2. Start a GPU workload (a game, Blender, `ollama run …`, a PyTorch training loop).
3. **Expect:**
   - The top bar shows `GPU0 · <model>`.
   - The GPU tab shows a gauge and the SM / MEM / ENC / DEC lanes moving.
   - Selecting the workload's process or app shows GPU % and VRAM in its charts and in the GPU-memory chart.
4. **If not, send:** the output of `nvidia-smi`, `curl -s localhost:8000/api/meta`, and a screenshot of the GPU tab.

### 5.1b Integrated GPUs
1. Windows: already checked on the Intel UHD Graphics of the RTX 4070 laptop (busy %, video decode, shared memory, per-process use).
2. Linux with an Intel iGPU or an AMD APU (not WSL, which has no DRM devices): run `bin/reswatch`, play a video or run `glxgears`.
3. macOS (Apple silicon or Intel): run `bin/reswatch` and open the GPU tab.
4. **Expect:** an "integrated" card with a moving 3D lane; on Linux the processes drawing appear with a GPU %.
5. **If not, send:** `curl -s localhost:8000/api/system`, and on Linux `ls -l /sys/class/drm/` plus one `/proc/<pid>/fdinfo/<fd>` of a process that has `/dev/dri/renderD128` open; on macOS `ioreg -r -d 1 -w 0 -c IOAccelerator`.

### 5.2 AMD GPU (never run; written from documentation)
1. ROCm 6+ with `libamd_smi.so` (the amd-smi library).
2. **Expect:** device utilisation and VRAM; per-process memory if the driver reports it.
3. **If not, send:** `curl -s localhost:8000/api/meta` and the server log. `internal/gpu/amd_linux.go` is the code to fix; the `amdsmi_proc_info_t` layout in particular is likely to need adjusting to the real library.

### 5.3 macOS autostart
1. `./setup.sh`, then answer **Local → macOS → Start automatically at login**, and say yes to enabling it.
2. Log out and back in, then open http://localhost:8000.
3. **Expect:** the app is up.
4. **If not, send:** `~/Library/Logs/reswatch.log`, plus the output of `launchctl list | grep reswatch`.

### 5.4 Windows autostart
1. `setup.ps1`, then answer **Local → Windows → Start automatically at login**.
2. Sign out and back in, then open http://localhost:8000.
3. **Expect:** the app is up, with no console window, because the task starts it through `conhost.exe --headless`.
4. **Also check:** the Apps list shows product names such as "Microsoft Edge".
5. **If not, send:** the output of `schtasks /Query /TN res-watch /V /FO LIST`.

### 5.5 VPS behind a real domain and proxy
1. On the server: `./setup.sh --where vps`, then pick your proxy, enter the domain, and turn the built-in login on.
2. Follow the printed steps: install the service and the proxy config, run `set-password`, and open the firewall.
3. **Expect:**
   - https://your-domain/ (or `/reswatch/` if you chose a sub-path) shows the login.
   - After logging in, live data arrives, which proves the WebSocket goes through the proxy.
   - Logging out returns you to the login page.
   - Port 8000 is **not** reachable from outside.
4. **If not, send:** the generated proxy file from `deploy/`, the browser console errors, and `journalctl -u reswatch -n 100`.

When a check passes, tick it off in `docs/ROADMAP.md` in the PR that fixes whatever it found (or in a small docs PR if nothing needed fixing).

## 6. Known limits (deliberate, not bugs)

- **Per-core history isn't kept** (it's only sampled for watched processes), so the CPU-per-core views start empty when you select something. The other charts start with the last minute.
- **Per-process per-core is Linux only.** macOS and Windows show whole-system usage per core.
- **Selecting a process together with its own app** counts it twice in the stacked CPU charts; a note explains this. The "Fair memory (PSS)" switch is Linux only.
- **Other users' processes** show some fields as 🔒 n/a unless res-watch runs with more privileges.

## 7. Lessons learned (read before touching these areas)

- **echarts-gl `bar3D` stacks by data index, not by coordinate.** Every stacked series must keep every (core, time) point in the same order. Zeros stay as `0` with `opacity: 0`; dropping them, or using `'-'`, misplaces the bars above.
- **echarts-gl doesn't write the user's camera back** to the option. Read it from the grid3D view's orbit control (`readCam()` in `app.js`), and never re-send `grid3D.viewControl` on ticks, or the view snaps back every second (`set3d()`).
- **nginx refuses to start** when told to listen on IPv6 on a host without it. The wizard only adds `listen [::]` lines when IPv6 works there (`RESWATCH_IPV6=0/1` overrides).
- **Windows paths** must be split on both `\` and `/` when grouping (`monitor.BaseKey`).
- **Process start-up is slow on Windows CI runners.** Tests that measure busy child processes must wait until they're running, and compare totals to the sum of the members rather than to a wall-clock guess.
- **Containers run as your own uid** with all capabilities dropped. That's why they can read your 0600 `auth.json`, and also why some fields of other users' processes show n/a (add `--cap-add SYS_PTRACE` to see them).
- **In shell scripts,** `pkill -f <pattern>` can match the shell running it. Kill by PID.
- **Docker Hub rate-limits anonymous pulls** on busy shared IPs. If `docker-smoke.sh` fails at `FROM golang:1.27` with HTTP 429, wait or `docker login`; it isn't a code problem.
- **On Windows, many per-process calls scan the whole system.** Thread count, suspended state, and every counter of a process you can't open all come from `NtQuerySystemInformation(SystemProcessInformation)`, which lists every process and thread. Asking per process made the old Python tick take ~3.9 s with ~400 processes; the Go sampler takes that snapshot once per tick (~5 ms). Read new fields from the snapshot.
- **Linux CPU affinity is per thread.** A Go program that pins itself must `runtime.LockOSThread()` first, or the scheduler moves the work to an unpinned thread (see the per-core test's child helper).
- **The UI's "Mine" filter compares process users with `meta.user`.** On Windows both are `DOMAIN\user`; the Python version sent the bare name, so the default view on Windows was empty.
- **Tailwind's preflight differs from the browser defaults the design was drawn with:** it zeroes margins on checkboxes, range sliders and `<dl>`, recolours placeholders, and gives `::after` `border-box` sizing. `web/tailwind.css` restores exactly those (checked by pixel-diffing every mockup state). `.ring` was renamed `.gauge` because Tailwind has a `ring` utility.
- **Checkouts with `core.autocrlf` embed CRLF templates.** The wizard normalises line endings, and `.gitattributes` keeps scripts and templates LF.
- **Test children must not outlive the tests.** The old busy-loop children could be orphaned on Windows (they ran for hours); the Go test helpers exit on their own after 60 s.
- **NVML can take hundreds of milliseconds per call** on laptops whose NVIDIA GPU changes power state (seen: `GetEncoderUtilization` ~300 ms, `GetUtilizationRates` / `GetClockInfo` up to ~400 ms). It is polled on its own goroutine so ticks never wait, the encoder reading is rate-limited once slow, and on Windows missing NVIDIA figures are filled from the GPU counters.
- **DXGI can list an integrated GPU twice** (a display-only LUID). Adapters are de-duplicated by name, keeping the one that has engine counters; software renderers and virtual display adapters are dropped.

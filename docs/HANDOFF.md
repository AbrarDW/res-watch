# res-watch handoff: continuing on your own machine

Written 2026-11-30, when `master` was at `f8e5930` (PR #3 merged) and all 13 CI jobs passed. The app is complete against the plan; the only open work is checks that need real hardware (section 5).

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

**Option B: a development setup**, without the wizard:

```bash
python3 -m venv .venv
.venv/bin/pip install -r requirements-dev.txt
.venv/bin/python -m reswatch                 # http://localhost:8000, no login on localhost
```

On Windows the paths are `.venv\Scripts\python.exe` and `.venv\Scripts\pip.exe`.

- Python 3.10 or newer is required. CI tests 3.10 and 3.13.
- On an NVIDIA machine, also run `pip install -r requirements-gpu.txt`.
- Your settings live in `~/.config/reswatch/` (`%APPDATA%\reswatch` on Windows): `config.toml` from setup, and `auth.json` from `set-password`. Set `RESWATCH_CONFIG_DIR` to use a separate folder while testing.

## 2. Tests and checks

| What | Command | Needs |
|---|---|---|
| Unit and API tests (75, plus 1 Windows-only) | `.venv/bin/python -m pytest -q` | dev requirements |
| Browser smoke test | see below | Node 22, Playwright |
| Proxy configs validated in real nginx, Caddy, Apache, Traefik and cloudflared | `scripts/ci/check-proxy-configs.sh` | Docker, openssl |
| Docker image with `--pid=host`, and Compose with login | `scripts/ci/docker-smoke.sh` | Docker with Compose |
| Rebuild the design images | `node design/render.js` | Playwright |

To run the browser smoke test:

```bash
cd tests/e2e
npm install
npx playwright install chromium
cd ../..
.venv/bin/python -m reswatch &
node tests/e2e/smoke.cjs http://127.0.0.1:8000
```

The smoke test takes these optional environment variables:
- `RW_PIDS=123,456`: busy processes to select
- `RW_SHOTS=dir`: save a screenshot of every view
- `RW_USER` / `RW_PASS`: log in first (server started with `--auth on`)
- `RW_NO_3D=1`: skip the WebGL views

CI (`.github/workflows/ci.yml`) runs all of the above on every PR and on pushes to `master`. pytest runs on Linux, macOS and Windows × Python 3.10 and 3.13, plus both installers. If a check fails locally but passes in CI (or the other way round), compare the Python, Starlette and Docker versions first.

## 3. How the code is laid out

```
reswatch/
  __main__.py      CLI: serve (default) | setup | set-password | hash-password; startup safety checks
  config.py        layered settings: defaults < config.toml < RESWATCH_* env < CLI flags;
                   TOML fallback reader for Python 3.10 (no tomllib)
  monitor.py       Collector: one snapshot of every process per tick (CPU/IO from deltas),
                   entities (pid / app / exe / user), 60-sample history for backfill, PSS for watched
  percore.py       per-process CPU per core on Linux (/proc/<pid>/task/*/stat, credited to last core)
  apps.py          grouping into apps: macOS bundle > Linux cgroup scope > process tree; Windows names
  gpu.py           NVML (NVIDIA) > amdsmi (AMD, untested) > "unavailable"
  auth.py          scrypt hashes, signed session cookie, per-IP login lockout
  main.py          FastAPI: REST /api/*, WebSocket /ws (hello / subscribe / tick / backfill), static files
  setup_wizard.py  the setup questions -> only the matching files, from templates/
static/
  index.html, app.js   UI: sidebar (Apps|Processes|Tree), filters, tabs, selection, WebSocket client
  charts.js            ECharts / ECharts-GL option builders, shared with design/mockup.html
  login.html, style.css, vendor/ (ECharts 5.6.0, ECharts-GL 2.0.9, vendored for offline use)
tests/             pytest suites + e2e/smoke.cjs
scripts/ci/        docker-smoke.sh, check-proxy-configs.sh
design/            mockup.html (sample data), render.js, ref-*.png
docs/              PLAN.md (original design), ROADMAP.md (status), screenshots/, this file
```

**Data flow:**
1. `main.loop()` calls `Collector.tick(specs)` every interval. `specs` is the union of what all clients subscribed to.
2. For each client it sends `{"type":"tick", system, entities}`.
3. On `subscribe`, newly added entities first get a `{"type":"backfill"}` message holding their last 60 samples.
4. The browser keeps one shared timeline (`S.times`) and per-entity history arrays.

## 4. How we work

- **One branch per change.** Branch from the latest `master`, open a PR into `master`, and don't push to `master` directly. A merged PR is done: start the next change from `master` again.
- **CI must be green** before merging. Never skip or disable a test to get green; fix the cause, or make a timing-dependent test robust.
- **You merge.** I don't merge unless you ask.
- **Commits** explain why, not just what. The README and `docs/ROADMAP.md` are updated in the same PR as the feature.

## 5. What's left: checks on real machines (roadmap 1.2)

These can't be done in a cloud container. Each says what to run, what to expect, and what to send back if it doesn't match.

### 5.1 NVIDIA GPU
1. `pip install -r requirements-gpu.txt`, then `python -m reswatch`.
2. Start a GPU workload (a game, Blender, `ollama run …`, a PyTorch training loop).
3. **Expect:**
   - The top bar shows `GPU0 · <model>`.
   - The GPU tab shows a gauge and the SM / MEM / ENC / DEC lanes moving.
   - Selecting the workload's process or app shows GPU % and VRAM in its charts and in the GPU-memory chart.
4. **If not, send:** the output of `nvidia-smi`, `curl -s localhost:8000/api/meta`, and a screenshot of the GPU tab.

### 5.2 AMD GPU (never run; written from documentation)
1. ROCm 6+ with the `amdsmi` Python package installed into the venv.
2. **Expect:** device utilisation and VRAM; per-process memory if the driver reports it.
3. **If not, send:** `curl -s localhost:8000/api/meta` and the server log. `gpu.AmdGpu` is the code to fix, and it is likely to need adjusting to the real `amdsmi` API.

### 5.3 macOS autostart
1. `./setup.sh`, then answer **Local → macOS → Start automatically at login**, and say yes to enabling it.
2. Log out and back in, then open http://localhost:8000.
3. **Expect:** the app is up.
4. **If not, send:** `~/Library/Logs/reswatch.log`, plus the output of `launchctl list | grep reswatch`.

### 5.4 Windows autostart
1. `setup.ps1`, then answer **Local → Windows → Start automatically at login**.
2. Sign out and back in, then open http://localhost:8000.
3. **Expect:** the app is up, with no console window, because it runs under `pythonw`.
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
- **Python 3.10 has no `tomllib`.** `config.parse_flat_toml` is the fallback, and a test forces it on every Python version, so keep that test.
- **nginx refuses to start** when told to listen on IPv6 on a host without it. The wizard only adds `listen [::]` lines when IPv6 works there (`RESWATCH_IPV6=0/1` overrides).
- **Windows paths** must be split on both `\` and `/` when grouping (`apps.base_key`).
- **Process start-up is slow on Windows CI runners.** Tests that measure busy child processes must wait until they're running, and compare totals to the sum of the members rather than to a wall-clock guess.
- **A Windows venv's `python.exe` is a launcher** that starts the base interpreter as a child process. Tests that count child processes must spawn them with the `python_exe` fixture (`tests/conftest.py`), not `sys.executable`, or every child brings an extra process. CI doesn't use a venv, so it can't catch this.
- **Starlette ≥ 1.10 (Python 3.11+) uses `httpx2`** for its test client; older Starlette, as installed on Python 3.10, uses `httpx`. Dev requirements install both, with markers.
- **Containers run as your own uid** with all capabilities dropped. That's why they can read your 0600 `auth.json`, and also why some fields of other users' processes show n/a (add `--cap-add SYS_PTRACE` to see them).
- **In shell scripts,** `pkill -f <pattern>` can match the shell running it. Kill by PID.
- **Docker Hub rate-limits anonymous pulls** on busy shared IPs. If `docker-smoke.sh` fails at `FROM python:3.12-slim` with HTTP 429, wait or `docker login`; it isn't a code problem.

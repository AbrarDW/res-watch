# res-watch: notes for Claude Code

Per-process and per-app resource monitor: a single Go binary (backend + embedded web UI); plain JS + ECharts frontend styled with Tailwind CSS v4.

**Read `docs/HANDOFF.md` first.** It covers setup, tests, how the code is laid out, what's left, and lessons learned. `docs/ROADMAP.md` tracks status.

## Commands
- Build: `go build -o bin/reswatch ./cmd/reswatch` (Windows: `bin\reswatch.exe`)
- Run: `bin/reswatch` (http://localhost:8000, no login on localhost)
- Tests: `go test ./...`, plus `go vet ./...` and `gofmt -l .`. Run them before every push.
- Styles: `cd web && npm install && npm run build` rebuilds `static/style.css` from `web/tailwind.css`; commit both.
- Browser smoke test: `node tests/e2e/smoke.cjs http://127.0.0.1:8000` (after `npm install` in `tests/e2e`)
- Docker / proxy checks: `scripts/ci/docker-smoke.sh`, `scripts/ci/check-proxy-configs.sh` (need `bin/reswatch` built for Linux)

## Conventions
- Branch from the latest `master` for each change, then open a PR into `master`. Never push to `master`, and don't merge unless asked.
- CI must be green. Never skip or disable a test to pass; fix the cause.
- Keep `CGO_ENABLED=0` builds working on Linux, macOS and Windows: GPU libraries are loaded at run time (purego / syscall), never linked.
- On Windows, never add per-process calls to the sampling tick; read new fields from the one `NtQuerySystemInformation` snapshot (`internal/monitor/sample_windows.go`).
- Keep the JSON the API and WebSocket send unchanged unless `static/app.js` changes with it.
- Frontend charts are built in `static/charts.js`, which `design/mockup.html` reuses; after UI changes, re-run `node design/render.js`.
- Update the README and `docs/ROADMAP.md` in the same PR as a feature.

# res-watch: notes for Claude Code

Per-process and per-app resource monitor: Python (FastAPI + psutil) backend, plain JS + ECharts web UI.

**Read `docs/HANDOFF.md` first.** It covers setup, tests, how the code is laid out, what's left, and lessons learned. `docs/ROADMAP.md` tracks status.

## Commands
- Run: `.venv/bin/python -m reswatch` (http://localhost:8000, no login on localhost)
- Tests: `.venv/bin/python -m pytest -q`. Run them before every push.
- Browser smoke test: `node tests/e2e/smoke.cjs http://127.0.0.1:8000` (after `npm install` in `tests/e2e`)
- Docker / proxy checks: `scripts/ci/docker-smoke.sh`, `scripts/ci/check-proxy-configs.sh`

## Conventions
- Branch from the latest `master` for each change, then open a PR into `master`. Never push to `master`, and don't merge unless asked.
- CI must be green. Never skip or disable a test to pass; fix the cause.
- Keep Python 3.10 working: no `tomllib` without the fallback in `reswatch/config.py`, and no 3.11+ syntax.
- Frontend charts are built in `static/charts.js`, which `design/mockup.html` reuses; after UI changes, re-run `node design/render.js`.
- Update the README and `docs/ROADMAP.md` in the same PR as a feature.

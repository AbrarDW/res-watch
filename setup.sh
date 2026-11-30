#!/usr/bin/env sh
# res-watch installer for Linux and macOS.
#   ./setup.sh                 interactive: asks where/how you'll run it
#   ./setup.sh --where local --os linux --start autostart --yes    (non-interactive)
# Builds bin/reswatch with Go, then runs `bin/reswatch setup "$@"`.
#
# Output: on a terminal you get a spinner for slow steps. With --yes / -y, when
# stdout is not a terminal, or when CI is set, output is plain text (no spinner)
# so logs stay clean.
set -eu
cd "$(dirname "$0")"

TOTAL=5
FANCY=1
[ -t 1 ] || FANCY=0
[ -n "${CI:-}" ] && FANCY=0
for a in "$@"; do
  case "$a" in --yes|-y) FANCY=0 ;; esac
done

step() { printf '[%s/%s] %s\n' "$1" "$TOTAL" "$2"; }
info() { printf '      %s\n' "$1"; }

# run_long LABEL CMD... : spinner on a terminal, plain otherwise; output is only shown if it fails
run_long() {
  label=$1; shift
  if [ "$FANCY" != 1 ]; then
    info "$label"
    "$@"
    return
  fi
  log=$(mktemp "${TMPDIR:-/tmp}/reswatch-setup.XXXXXX")
  "$@" >"$log" 2>&1 &
  pid=$!
  i=0
  while kill -0 "$pid" 2>/dev/null; do
    case $((i % 4)) in 0) c='|' ;; 1) c='/' ;; 2) c='-' ;; *) c='\' ;; esac
    printf '\r      %s %s' "$c" "$label"
    i=$((i + 1))
    sleep 0.1 2>/dev/null || sleep 1
  done
  if wait "$pid"; then rc=0; else rc=$?; fi
  printf '\r\033[K'
  if [ "$rc" -eq 0 ]; then
    info "$label: done"
  else
    info "$label: FAILED (exit $rc)"
    cat "$log" >&2
  fi
  rm -f "$log"
  return "$rc"
}

# -------------------------------------------------------------------- 1. go
step 1 "Checking Go"
GO=${GO:-go}
if ! command -v "$GO" >/dev/null 2>&1; then
  echo "error: Go is required to build res-watch (https://go.dev/dl/, or set GO=/path/to/go)" >&2
  exit 1
fi
NEED=$(sed -n 's/^go \([0-9.]*\).*/\1/p' go.mod)
info "found $("$GO" version) ($(command -v "$GO")); go.mod needs $NEED or newer (older Go downloads it automatically)"

# --------------------------------------------------------------- 2. modules
step 2 "Downloading Go modules"
run_long "go mod download" "$GO" mod download

# ----------------------------------------------------------------- 3. build
step 3 "Building res-watch (bin/reswatch)"
mkdir -p bin
run_long "go build" env CGO_ENABLED=0 "$GO" build -trimpath -o bin/reswatch ./cmd/reswatch

# ------------------------------------------------------------------- 4. gpu
step 4 "GPU support"
if command -v nvidia-smi >/dev/null 2>&1; then
  info "NVIDIA GPU detected: res-watch loads the driver's NVML library at start-up, nothing to install"
else
  info "no nvidia-smi found; the GPU tab will say metrics are unavailable (AMD: install ROCm with amd-smi)"
fi

# ---------------------------------------------------------------- 5. wizard
step 5 "Running the setup wizard"
exec ./bin/reswatch setup "$@"

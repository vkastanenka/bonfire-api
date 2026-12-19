#!/usr/bin/env bash
# Runs the outbox benchmarks against a dedicated, resource-limited Postgres with
# default durability, and archives the results with the environment they came from.
#
#   bash scripts/bench.sh                      # 2 CPUs, 1 GiB, full suite
#   CPUS=1 MEM_MB=512 bash scripts/bench.sh    # a smaller tier
#   COUNT=3 PATTERN=BenchmarkCreate bash scripts/bench.sh
#   BENCHTIME=500x PATTERN=BenchmarkClaim bash scripts/bench.sh        # fixed iteration count
#   OUTBOX_BENCH_AUTOVAC_TUNED=1 PATTERN=BenchmarkClaim bash scripts/bench.sh   # per-table autovacuum settings
set -euo pipefail

CPUS="${CPUS:-2}"
MEM_MB="${MEM_MB:-1024}"
COUNT="${COUNT:-6}"
BENCHTIME="${BENCHTIME:-2s}"
PATTERN="${PATTERN:-.}"
IMAGE="${IMAGE:-postgres:18-alpine}"
PORT="${PORT:-55433}"
NAME="outbox_bench_pg"
OUT="docs/outbox/bench/$(date +%Y%m%d-%H%M%S)-${CPUS}cpu-${MEM_MB}mb"

if [ "${OUTBOX_BENCH_AUTOVAC_TUNED:-0}" = "1" ]; then
  OUT="$OUT-vacuumtuned"
fi

docker rm -f "$NAME" >/dev/null 2>&1 || true
trap 'docker rm -f "$NAME" >/dev/null 2>&1 || true' EXIT

# fsync, synchronous_commit and full_page_writes are deliberately left at their defaults.
docker run -d --rm --name "$NAME" \
  --cpus="$CPUS" --memory="${MEM_MB}m" --memory-swap="${MEM_MB}m" --shm-size=256m \
  -e POSTGRES_PASSWORD=bench -p "${PORT}:5432" "$IMAGE" \
  -c shared_buffers="$((MEM_MB / 4))MB" -c max_connections=200 >/dev/null

# The image's init phase listens on a unix socket only, so probe over TCP.
for _ in $(seq 1 60); do
  docker exec "$NAME" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1 && break
  sleep 1
done
docker exec "$NAME" pg_isready -h 127.0.0.1 -U postgres >/dev/null

mkdir -p "$OUT"
psql_show() { docker exec "$NAME" psql -U postgres -Atc "show $1"; }
{
  echo "date:            $(date -u +%FT%TZ)"
  echo "commit:          $(git rev-parse --short HEAD)$(git diff --quiet || echo ' (dirty)')"
  echo "go:              $(go version)"
  echo "docker engine:   $(docker info --format '{{.NCPU}} CPUs, {{.MemTotal}} bytes')"
  echo "postgres limits: ${CPUS} CPUs, ${MEM_MB} MB"
  echo "image id:        $(docker image inspect "$IMAGE" --format '{{.Id}}')"
  echo "postgres:        $(docker exec "$NAME" psql -U postgres -Atc 'select version()')"
  echo "autovacuum tuned: ${OUTBOX_BENCH_AUTOVAC_TUNED:-0}"
  for s in fsync synchronous_commit full_page_writes wal_sync_method shared_buffers max_connections autovacuum; do
    echo "$s = $(psql_show "$s")"
  done
} > "$OUT/environment.txt"
cat "$OUT/environment.txt"

TEST_POSTGRES_DSN="postgres://postgres:bench@localhost:${PORT}/postgres?sslmode=disable" \
  go test -tags integration -run '^$' -bench "$PATTERN" -benchmem \
  -benchtime "$BENCHTIME" -count "$COUNT" -timeout 90m ./internal/outbox/ | tee "$OUT/raw.txt"

if grep -q -- '--- FAIL' "$OUT/raw.txt"; then
  echo "a benchmark failed; see $OUT/raw.txt" >&2
  exit 1
fi

if command -v benchstat >/dev/null 2>&1; then
  benchstat "$OUT/raw.txt" | tee "$OUT/summary.txt"
else
  echo "benchstat not installed: go install golang.org/x/perf/cmd/benchstat@latest" >&2
fi
echo "results saved in $OUT"
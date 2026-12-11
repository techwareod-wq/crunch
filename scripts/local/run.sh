#!/usr/bin/env bash
# Runs the service fully locally: MongoDB on 127.0.0.1:27017 (database
# crunch_local_seed), the ElasticMQ queue on :9324, and `go run ./cmd/service`.
# Everything else (Clerk, AWS keys, LLM keys…) still comes from .env; only the
# database and queue are overridden here, so a local run never touches the
# shared crunchDB or the real SQS queues. Exported variables win over .env.
#
# Needs: .local/mongodb-*/bin/mongod (or mongod on PATH) and Java for the queue.
# Logs: .local/mongod.log, .local/elasticmq.log
set -euo pipefail
cd "$(dirname "$0")/../.."

export MONGO_URI="mongodb://127.0.0.1:27017"
export MONGO_DB_NAME="${MONGO_DB_NAME:-crunch_local_seed}"
export SQS_QUEUE_URL="http://localhost:9324/000000000000/crunch-local-primary"
export SQS_DLQ_URL="http://localhost:9324/000000000000/crunch-local-dlq"
export AWS_ENDPOINT_URL_SQS="http://localhost:9324"

# Local-only values: a copy of values/integration/values.yaml with
# warehousehub.aisearch.enabled switched on, written to the gitignored .local/
# and picked up through VALUES_FILE. The tracked values files stay untouched.
mkdir -p .local
awk '
  /^  aisearch:/ { inblock = 1 }
  inblock && /^  [a-z]/ && !/^  aisearch:/ { inblock = 0 }
  inblock && !done && /^    enabled: false/ { sub(/false/, "true"); done = 1 }
  { print }
' values/integration/values.yaml > .local/values.local.yaml
if ! grep -A3 '^  aisearch:' .local/values.local.yaml | grep -q '^    enabled: true'; then
  echo "could not enable aisearch in .local/values.local.yaml" >&2
  exit 1
fi
export VALUES_FILE=".local/values.local.yaml"

mkdir -p .local/mongo-data
if ! nc -z 127.0.0.1 27017 2>/dev/null; then
  MONGOD=$(ls .local/mongodb-*/bin/mongod 2>/dev/null | head -1 || true)
  MONGOD=${MONGOD:-$(command -v mongod || true)}
  if [ -z "$MONGOD" ]; then
    echo "mongod not found: unpack MongoDB into .local/ or install it" >&2
    exit 1
  fi
  "$MONGOD" --dbpath .local/mongo-data --bind_ip 127.0.0.1 --port 27017 --logpath .local/mongod.log --fork >/dev/null
  echo "local mongo started on :27017"
fi

if [ -d /opt/homebrew/opt/openjdk/bin ]; then
  export PATH="/opt/homebrew/opt/openjdk/bin:$PATH"
fi
bash scripts/local/queue.sh

echo "service: db=$MONGO_DB_NAME (local), queue=ElasticMQ"
exec go run ./cmd/service

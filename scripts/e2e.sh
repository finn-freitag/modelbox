#!/usr/bin/env bash
# End-to-end test of the all-in-one stack (root docker-compose.yml) with real
# models on CPU: dashboard + PostgreSQL + node + Ollama + whisper.cpp.
#
#   scripts/e2e.sh                       # build, run, test, tear down
#   KEEP=1 scripts/e2e.sh                # leave the stack running afterwards
#   DOCKER="sudo docker" scripts/e2e.sh  # docker needs sudo on this host
#
# Environment:
#   DOCKER        docker command (default "docker")
#   PROJECT       compose project name (default modelbox-e2e)
#   E2E_HTTP_PORT published dashboard port (default 18080), E2E_GRPC_PORT (17443)
#   BUILD=0       use existing images (ghcr.io/finn-freitag/modelbox-*:$TAG)
#   TAG           image tag used for the two modelbox images (default e2e)
#   KEEP=1        do not run "docker compose down -v" at the end (prints credentials)
#   IMAGES=1      also test image generation and editing (stable-diffusion.cpp with
#                 FLUX.2 klein 4B: 5.4 GB download, needs 7 GB of free RAM)
#   PERF=0        skip the gateway-overhead / time-to-first-token measurement
#   PERF_ROUNDS   timed requests per path (default 7, median is used)
#   PERF_MAX_OVERHEAD  allowed gateway overhead in percent (default 5)
#   E2E_WORK      work directory (default: a new temp dir); holds .env, cookies, results
#
# Needs: bash, curl, jq, docker compose v2; ffmpeg optional (synthetic audio fallback).
# Secrets (admin password, API keys, ...) are random per run, masked in GitHub
# Actions logs (::add-mask::) and scrubbed from compose.log.
# Downloads: smollm2:135m (~270 MB), all-minilm:22m (~46 MB), ggml-tiny.en-q5_1 (~32 MB)
# and whisper.cpp's samples/jfk.wav (pinned commit, sha256-verified).
# The run is idempotent: an existing stack of the same project is removed first.
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
read -r -a DOCKER_CMD <<<"${DOCKER:-docker}"
PROJECT=${PROJECT:-modelbox-e2e}
PORT=${E2E_HTTP_PORT:-18080}
GRPC_PORT=${E2E_GRPC_PORT:-17443}
TAG=${TAG:-e2e}
BUILD=${BUILD:-1}
KEEP=${KEEP:-0}
PERF=${PERF:-1}
IMAGES=${IMAGES:-0}
WORK=${E2E_WORK:-$(mktemp -d "${TMPDIR:-/tmp}/modelbox-e2e.XXXXXX")}
BASE="http://localhost:$PORT"
JAR="$WORK/cookies"
SAMPLE_URL=https://raw.githubusercontent.com/ggml-org/whisper.cpp/96ec4d9823e9d0211944172da35f9f29134af990/samples/jfk.wav
SAMPLE_SHA=59dfb9a4acb36fe2a2affc14bacbee2920ff435cb13cc314a08c13f66ba7860e

mkdir -p "$WORK"
PASS=0
FAIL=0
FAILED=()

# ------------------------------------------------------------------ helpers

log() { printf '\n\033[1m== %s\033[0m\n' "$*"; }
ok() { PASS=$((PASS + 1)); printf '  \033[32mok\033[0m   %s\n' "$*"; }
bad() { FAIL=$((FAIL + 1)); FAILED+=("$*"); printf '  \033[31mFAIL\033[0m %s\n' "$*"; }
die() { printf '\033[31mfatal: %s\033[0m\n' "$*" >&2; exit 1; }
docker() { command "${DOCKER_CMD[@]}" "$@"; }  # "command": never recurse into this function
compose() { docker compose -p "$PROJECT" -f "$ROOT/docker-compose.yml" --env-file "$WORK/.env" "$@"; }

# check NAME CONDITION...: run a test command, count the result.
check() {
	local name=$1
	shift
	if "$@" >/dev/null 2>&1; then ok "$name"; else bad "$name"; fi
}

# expect NAME WANT_STATUS: compare $STATUS (set by the request helpers).
expect() {
	if [[ "$STATUS" == "$2" ]]; then ok "$1 ($STATUS)"; else bad "$1: want $2, got $STATUS: $(head -c 300 "$WORK/body")"; fi
}

# body: the last response body.
body() { cat "$WORK/body"; }
jbody() { jq -r "$@" "$WORK/body"; }

# mgmt METHOD PATH [JSON]: management API with the session cookie (+CSRF).
mgmt() {
	local args=(-sS -o "$WORK/body" -w '%{http_code}' -b "$JAR" -c "$JAR" -X "$1"
		-H 'X-Modelbox-CSRF: 1' -H "Origin: $BASE")
	[[ $# -ge 3 ]] && args+=(-H 'Content-Type: application/json' --data-binary "$3")
	STATUS=$(curl "${args[@]}" "$BASE$2")
}

# keyreq KEY METHOD PATH [JSON]: inference call with an API key ("" = no key).
keyreq() {
	local args=(-sS -o "$WORK/body" -w '%{http_code}' -X "$2" --max-time 300)
	[[ -n "$1" ]] && args+=(-H "Authorization: Bearer $1")
	[[ $# -ge 4 ]] && args+=(-H 'Content-Type: application/json' --data-binary "$4")
	STATUS=$(curl "${args[@]}" "$BASE$3")
}

# mcp KEY PATH JSON: one stateless MCP JSON-RPC request; the result (JSON or
# the last SSE data line) ends up in $WORK/body.
mcp() {
	local args=(-sS -o "$WORK/mcp.raw" -w '%{http_code}' -X POST --max-time 300
		-H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream'
		-H 'MCP-Protocol-Version: 2025-06-18' --data-binary "$3")
	[[ -n "$1" ]] && args+=(-H "Authorization: Bearer $1")
	STATUS=$(curl "${args[@]}" "$BASE$2")
	if grep -q '^data:' "$WORK/mcp.raw"; then
		grep '^data:' "$WORK/mcp.raw" | tail -n 1 | sed 's/^data: \{0,1\}//' >"$WORK/body"
	else
		cp "$WORK/mcp.raw" "$WORK/body"
	fi
}

# wait_for DESCRIPTION TIMEOUT_SECONDS COMMAND...
wait_for() {
	local what=$1 timeout=$2 start=$SECONDS
	shift 2
	until "$@" >/dev/null 2>&1; do
		((SECONDS - start > timeout)) && die "timeout waiting for $what"
		sleep 2
	done
	echo "  $what after $((SECONDS - start))s"
}

# secret VALUE: remember a generated secret; masked in GitHub Actions output
# and removed from compose.log.
SECRETS=()
secret() {
	[[ -n "$1" ]] || return 0
	SECRETS+=("$1")
	if [[ "${GITHUB_ACTIONS:-}" == true ]]; then echo "::add-mask::$1"; fi
}

cleanup() {
	local rc=$?
	if [[ "$rc" != 0 || "$FAIL" != 0 ]]; then
		compose logs --no-color --tail 300 >"$WORK/compose.log" 2>&1 || true
		for v in "${SECRETS[@]}"; do
			# Literal replacement (secrets are base64url / base62: no sed metacharacters except -/_).
			sed -i "s|$v|***|g" "$WORK/compose.log" 2>/dev/null || true
		done
		echo "compose logs: $WORK/compose.log"
	fi
	if [[ "$KEEP" == 1 ]]; then
		echo
		echo "KEEP=1: stack left running (project $PROJECT). UI: $BASE"
		echo "  admin: ${ADMIN_EMAIL:-} / ${ADMIN_PW:-}   API key: ${KEY:-}"
		echo "  work dir: $WORK"
		echo "  tear down: ${DOCKER:-docker} compose -p $PROJECT -f $ROOT/docker-compose.yml --env-file $WORK/.env down -v"
	else
		log "teardown"
		compose down -v --remove-orphans >/dev/null 2>&1 || true
		if [[ "$BUILD" == 1 ]]; then
			docker rmi "ghcr.io/finn-freitag/modelbox-dashboard:$TAG" "ghcr.io/finn-freitag/modelbox-node:$TAG" >/dev/null 2>&1 || true
		fi
		[[ -z "${E2E_WORK:-}" && "$rc" == 0 && "$FAIL" == 0 ]] && rm -rf "$WORK"
	fi
	exit "$rc"
}

for c in curl jq; do command -v "$c" >/dev/null || die "$c is required"; done
docker compose version >/dev/null || die "docker compose v2 is required"

# ------------------------------------------------------------------ stack

log "stack ($PROJECT, $BASE, work dir $WORK)"
rnd() { head -c "$1" /dev/urandom | base64 | tr '+/' '-_' | tr -d '=\n'; }
ADMIN_EMAIL=admin@example.com
# An explicit random admin password: nothing secret ends up in the container
# log (the CI uploads compose.log on failure). The dashboard still forces a
# change at first login (MODELBOX_ADMIN_PASSWORD_MUST_CHANGE defaults to true).
ADMIN_PW="e2e-init-$(rnd 18)"
PG_PW=$(rnd 24)
BOOT_TOKEN=$(rnd 32)
secret "$ADMIN_PW"
secret "$PG_PW"
secret "$BOOT_TOKEN"
cat >"$WORK/.env" <<ENV
POSTGRES_PASSWORD=$PG_PW
MODELBOX_BOOTSTRAP_ENROLL_TOKEN=$BOOT_TOKEN
MODELBOX_PUBLIC_URL=$BASE
MODELBOX_ADMIN_EMAIL=$ADMIN_EMAIL
MODELBOX_ADMIN_PASSWORD=$ADMIN_PW
MODELBOX_HTTP_PORT=$PORT
MODELBOX_GRPC_PORT=$GRPC_PORT
MODELBOX_VERSION=$TAG
OLLAMA_MEM_LIMIT=${OLLAMA_MEM_LIMIT:-2g}
WHISPER_MEM_LIMIT=${WHISPER_MEM_LIMIT:-1g}
WHISPER_THREADS=${WHISPER_THREADS:-2}
ENV
WANT_DRIVERS='["ollama","whispercpp"]'
if [[ "$IMAGES" == 1 ]]; then
	WANT_DRIVERS='["ollama","rembg","sdcpp","whispercpp"]'
	printf 'COMPOSE_PROFILES=images,cutout\nMODELBOX_NODE_DRIVERS=ollama,whispercpp,sdcpp,rembg\n' >>"$WORK/.env"
fi
chmod 600 "$WORK/.env"
# compose needs the env file even for "down": remove a previous run of this project.
compose down -v --remove-orphans >/dev/null 2>&1 || true
trap cleanup EXIT

if [[ "$BUILD" == 1 ]]; then
	# Sequential builds keep peak memory low on small machines.
	compose build dashboard
	compose build node
fi
compose up -d
wait_for "dashboard healthy" 180 curl -fsS "$BASE/healthz"

# ------------------------------------------------------------------ admin login

log "admin bootstrap and forced password change"
wait_for "first admin created" 60 bash -c "${DOCKER:-docker} compose -p $PROJECT -f $ROOT/docker-compose.yml --env-file $WORK/.env logs dashboard 2>&1 | grep -q 'first admin created'"
check "admin password not in the dashboard log" bash -c "! ${DOCKER:-docker} compose -p $PROJECT -f $ROOT/docker-compose.yml --env-file $WORK/.env logs dashboard 2>&1 | grep -qF -- '$ADMIN_PW'"
check "no generated password printed" bash -c "! ${DOCKER:-docker} compose -p $PROJECT -f $ROOT/docker-compose.yml --env-file $WORK/.env logs dashboard 2>&1 | grep -q 'password: '"
check "plain HTTP published on 127.0.0.1 only (M3/L10)" bash -c "${DOCKER:-docker} compose -p $PROJECT -f $ROOT/docker-compose.yml --env-file $WORK/.env port dashboard 8080 | grep -qx '127.0.0.1:$PORT'"

STATUS=$(curl -sS -o "$WORK/body" -w '%{http_code}' -X POST "$BASE/api/v1/auth/login" -H 'Content-Type: application/json' \
	--data-binary "{\"email\":\"$ADMIN_EMAIL\",\"password\":\"$ADMIN_PW\"}")
expect "login without CSRF header rejected" 403
mgmt POST /api/v1/auth/login "{\"email\":\"$ADMIN_EMAIL\",\"password\":\"wrong-password-123\"}"
expect "login with wrong password" 401
mgmt POST /api/v1/auth/login "{\"email\":\"$ADMIN_EMAIL\",\"password\":\"$ADMIN_PW\"}"
expect "admin login" 200
check "must_change_password set" jq -e '.must_change_password == true' "$WORK/body"
mgmt GET /api/v1/deployments
expect "management blocked until password change" 403
NEW_PW="e2e-$(rnd 18)"
secret "$NEW_PW"
mgmt POST /api/v1/auth/change-password "{\"current_password\":\"$ADMIN_PW\",\"new_password\":\"$NEW_PW\"}"
expect "change password" 204
ADMIN_PW=$NEW_PW
mgmt GET /api/v1/auth/me
if [[ "$STATUS" != 200 ]]; then # the change may end the session: log in again
	mgmt POST /api/v1/auth/login "{\"email\":\"$ADMIN_EMAIL\",\"password\":\"$ADMIN_PW\"}"
fi
expect "session valid after password change" 200
check "must_change_password cleared" jq -e '.must_change_password == false' "$WORK/body"

# ------------------------------------------------------------------ node

log "local node auto-enrollment"
node_online() { mgmt GET /api/v1/nodes && [[ "$STATUS" == 200 ]] && jq -e '[.nodes[] | select(.online)] | length == 1' "$WORK/body"; }
wait_for "node online" 180 node_online
NODE_ID=$(jbody '.nodes[0].id')
check "node is named local-node" jq -e '.nodes[0].name == "local-node"' "$WORK/body"
drivers_healthy() { mgmt GET /api/v1/nodes && jq -e --argjson want "$WANT_DRIVERS" '[.nodes[0].drivers[] | select(.healthy) | .name] | sort == $want' "$WORK/body"; }
wait_for "all drivers healthy" 180 drivers_healthy # rembg needs half a minute to start
mgmt GET /api/v1/enroll-tokens
check "bootstrap token consumed" jq -e '[.enroll_tokens[] | select(.bootstrap and .used_at != null)] | length == 1' "$WORK/body"

# ------------------------------------------------------------------ deploy

log "deploy smollm2-135m, all-minilm-22m, whisper-tiny-en"
mgmt POST /api/v1/deployments/plan '{"template_id":"smollm2-135m"}'
expect "plan" 200
check "plan selects the node" jq -e --arg n "$NODE_ID" '.selected_node_id == $n' "$WORK/body"
declare -A DEP
for t in smollm2-135m all-minilm-22m whisper-tiny-en; do
	mgmt POST /api/v1/deployments "{\"template_id\":\"$t\",\"available_to_all\":false}"
	expect "deploy $t" 201
	[[ "$STATUS" == 201 ]] || die "cannot continue without $t"
	DEP[$t]=$(jbody .id)
done
mgmt POST /api/v1/deployments '{"template_id":"smollm2-135m","slug":"smollm2-135m"}'
expect "duplicate slug rejected" 409

dep_ready() {
	mgmt GET "/api/v1/deployments/$1" && [[ "$STATUS" == 200 ]] || return 1
	local p
	p=$(jbody .status.phase)
	[[ "$p" == failed ]] && die "deployment $1 failed: $(jbody .status.message)"
	[[ "$p" == ready ]]
}
for t in smollm2-135m all-minilm-22m whisper-tiny-en; do
	wait_for "$t ready" 900 dep_ready "${DEP[$t]}"
done
ok "all deployments ready"

# ------------------------------------------------------------------ API keys

log "API keys"
mgmt POST /api/v1/api-keys '{"name":"e2e all","scopes":["inference","mcp"],"all_models":true}'
expect "create key (all models)" 201
KEY=$(jbody .secret)
secret "$KEY"
check "key format" grep -Eq '^mbx_[0-9A-Za-z]{43}$' <<<"$KEY"
mgmt POST /api/v1/api-keys "{\"name\":\"e2e embed only\",\"scopes\":[\"inference\",\"mcp\"],\"deployment_ids\":[\"${DEP[all-minilm-22m]}\"]}"
expect "create key (embeddings only)" 201
KEY_EMB=$(jbody .secret)
secret "$KEY_EMB"
mgmt POST /api/v1/api-keys '{"name":"e2e mcp only","scopes":["mcp"],"all_models":true}'
KEY_MCP=$(jbody .secret)
secret "$KEY_MCP"
mgmt POST /api/v1/api-keys '{"name":"e2e inference only","scopes":["inference"],"all_models":true}'
KEY_INF=$(jbody .secret)
secret "$KEY_INF"
mgmt POST /api/v1/api-keys '{"name":"e2e revoked","scopes":["inference"],"all_models":true}'
KEY_REV=$(jbody .secret)
secret "$KEY_REV"
KEY_REV_ID=$(jbody .api_key.id)

# ------------------------------------------------------------------ OpenAI API

log "OpenAI-compatible API"
keyreq "$KEY" GET /v1/models
expect "GET /v1/models" 200
check "lists the three models" jq -e '[.data[].id] | sort == ["all-minilm-22m","smollm2-135m","whisper-tiny-en"]' "$WORK/body"

CHAT='{"model":"smollm2-135m","messages":[{"role":"user","content":"Say hello in one short sentence."}],"max_tokens":24,"temperature":0}'
keyreq "$KEY" POST /v1/chat/completions "$CHAT"
expect "chat completion" 200
check "chat: assistant content" jq -e '.object == "chat.completion" and (.choices[0].message.content | length > 0) and .choices[0].message.role == "assistant"' "$WORK/body"
check "chat: usage" jq -e '.usage.prompt_tokens > 0 and .usage.completion_tokens > 0 and .usage.total_tokens == .usage.prompt_tokens + .usage.completion_tokens' "$WORK/body"
check "chat: finish_reason" jq -e '.choices[0].finish_reason | IN("stop","length")' "$WORK/body"

STREAM='{"model":"smollm2-135m","messages":[{"role":"user","content":"Count from 1 to 5."}],"max_tokens":32,"stream":true,"stream_options":{"include_usage":true}}'
curl -sS -N --max-time 300 -D "$WORK/sse.h" -o "$WORK/sse" "$BASE/v1/chat/completions" \
	-H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' --data-binary "$STREAM"
check "stream: text/event-stream" grep -qi '^content-type: text/event-stream' "$WORK/sse.h"
check "stream: X-Accel-Buffering: no" grep -qi '^x-accel-buffering: no' "$WORK/sse.h"
check "stream: ends with [DONE]" bash -c "grep '^data:' '$WORK/sse' | tail -n 1 | grep -qx 'data: \[DONE\]'"
grep '^data: {' "$WORK/sse" | sed 's/^data: //' >"$WORK/sse.json"
check "stream: several content chunks" jq -se '[.[] | select(.choices | length > 0) | .choices[0].delta.content // empty] | length >= 3' "$WORK/sse.json"
check "stream: chunk object type" jq -se 'all(.[]; .object == "chat.completion.chunk")' "$WORK/sse.json"
check "stream: first delta has role" jq -se '[.[] | select(.choices | length > 0)][0].choices[0].delta.role == "assistant"' "$WORK/sse.json"
check "stream: finish_reason in last choice chunk" jq -se '[.[] | select(.choices | length > 0)][-1].choices[0].finish_reason | IN("stop","length")' "$WORK/sse.json"
check "stream: usage chunk (empty choices) before [DONE]" jq -se '.[-1].choices == [] and .[-1].usage.completion_tokens > 0' "$WORK/sse.json"

keyreq "$KEY" POST /v1/completions '{"model":"smollm2-135m","prompt":"The capital of France is","max_tokens":8,"temperature":0}'
expect "completion" 200
check "completion: text" jq -e '.object == "text_completion" and (.choices[0].text | length > 0)' "$WORK/body"

keyreq "$KEY" POST /v1/embeddings '{"model":"all-minilm-22m","input":["hello world","the cat sat on the mat"]}'
expect "embeddings" 200
check "embeddings: 2 x 384 dims" jq -e '(.data | length) == 2 and (.data[0].embedding | length) == 384 and .data[1].index == 1' "$WORK/body"
keyreq "$KEY" POST /v1/embeddings '{"model":"all-minilm-22m","input":"single","encoding_format":"base64"}'
check "embeddings: base64 encoding" jq -e '.data[0].embedding | type == "string"' "$WORK/body"
keyreq "$KEY" POST /v1/embeddings '{"model":"smollm2-135m","input":"x"}'
check "embeddings on a chat-only model rejected (4xx)" test "${STATUS:0:1}" = 4

# Audio: the JFK sample (pinned, verified) or a synthetic fallback.
AUDIO="$WORK/jfk.wav"
if curl -fsSL --max-time 60 -o "$AUDIO" "$SAMPLE_URL" && echo "$SAMPLE_SHA  $AUDIO" | sha256sum -c --quiet; then
	SPEECH=1
elif command -v ffmpeg >/dev/null; then
	echo "  (sample download failed, using a synthetic tone)"
	ffmpeg -loglevel error -y -f lavfi -i 'sine=frequency=440:duration=2' -ar 16000 -ac 1 "$AUDIO"
	SPEECH=0
else
	die "no audio sample and no ffmpeg"
fi
STATUS=$(curl -sS -o "$WORK/body" -w '%{http_code}' --max-time 300 "$BASE/v1/audio/transcriptions" \
	-H "Authorization: Bearer $KEY" -F model=whisper-tiny-en -F "file=@$AUDIO;type=audio/wav")
expect "transcription (json)" 200
if [[ $SPEECH == 1 ]]; then
	check "transcription text mentions 'country'" jq -e '.text | ascii_downcase | contains("country")' "$WORK/body"
fi
STATUS=$(curl -sS -o "$WORK/body" -w '%{http_code}' --max-time 300 "$BASE/v1/audio/transcriptions" \
	-H "Authorization: Bearer $KEY" -F model=whisper-tiny-en -F "file=@$AUDIO;type=audio/wav" -F response_format=verbose_json)
expect "transcription (verbose_json)" 200
check "verbose_json has segments" jq -e '(.segments | length) > 0' "$WORK/body"
STATUS=$(curl -sS -o "$WORK/body" -w '%{http_code}' --max-time 300 "$BASE/v1/audio/transcriptions" \
	-H "Authorization: Bearer $KEY" -F model=whisper-tiny-en -F "file=@$AUDIO;type=audio/wav" -F response_format=srt)
expect "transcription (srt)" 200
check "srt format" grep -q -- '-->' "$WORK/body"

# ------------------------------------------------------------------ native API

log "native API"
keyreq "$KEY" GET /api/v1/models/smollm2-135m/schema
expect "schema" 200
NATIVE='{"messages":[{"role":"user","content":"Name a color."}],"options":{"temperature":0.8,"seed":42,"num_predict":16}}'
keyreq "$KEY" POST /api/v1/models/smollm2-135m/chat "$NATIVE"
expect "native chat with options" 200
A1=$(jbody .message.content)
keyreq "$KEY" POST /api/v1/models/smollm2-135m/chat "$NATIVE"
A2=$(jbody .message.content)
check "seed makes output deterministic" test -n "$A1" -a "$A1" = "$A2"
check "native usage + timings" jq -e '.usage.completion_tokens > 0 and .timings.total_ms > 0' "$WORK/body"
keyreq "$KEY" POST /api/v1/models/smollm2-135m/chat '{"messages":[{"role":"user","content":"x"}],"options":{"temperature":99}}'
expect "option out of bounds" 400
check "  code invalid_option" jq -e '.code == "invalid_option"' "$WORK/body"
keyreq "$KEY" POST /api/v1/models/smollm2-135m/chat '{"messages":[{"role":"user","content":"x"}],"options":{"bogus_option":1}}'
expect "unknown option" 400
keyreq "$KEY" POST /api/v1/models/smollm2-135m/chat '{"messages":[{"role":"user","content":"Hi"}],"options":{"num_predict":8},"stream":true}'
expect "native stream" 200
check "native stream: NDJSON with final done line" bash -c "tail -n 1 '$WORK/body' | jq -e '.done == true and .usage.completion_tokens > 0'"
keyreq "$KEY" POST /api/v1/models/all-minilm-22m/embed '{"input":["a","b"]}'
expect "native embed" 200
STATUS=$(curl -sS -o "$WORK/body" -w '%{http_code}' --max-time 300 "$BASE/api/v1/models/whisper-tiny-en/transcribe" \
	-H "Authorization: Bearer $KEY" -F "file=@$AUDIO;type=audio/wav")
expect "native transcribe" 200
STATUS=$(curl -sS -o "$WORK/body" -w '%{http_code}' --max-time 300 "$BASE/api/v1/models/whisper-tiny-en/transcribe" \
	-H "Authorization: Bearer $KEY" -F "file=@$AUDIO;type=audio/wav" -F 'options={"language":"de"}')
expect "fixed option (language) cannot be changed" 400

log "deployment-level options (M4)"
keyreq "$KEY" GET /api/v1/models/smollm2-135m/schema
check "schema: num_ctx is set by the deployment (const)" jq -e '.properties.num_ctx.const == 2048 and .properties.num_ctx["x-modelbox-deployment-level"] == true' "$WORK/body"
keyreq "$KEY" POST /api/v1/models/smollm2-135m/chat '{"messages":[{"role":"user","content":"x"}],"options":{"num_ctx":1024,"num_predict":4}}'
expect "load-time option per request rejected" 400
check "  code invalid_option, option num_ctx" jq -e '.code == "invalid_option" and .details.option == "num_ctx"' "$WORK/body"
keyreq "$KEY" POST /v1/chat/completions '{"model":"smollm2-135m","messages":[{"role":"user","content":"x"}],"max_tokens":4,"options":{"num_batch":64}}'
expect "load-time option via /v1 rejected" 400
keyreq "$KEY" POST /api/v1/models/smollm2-135m/chat '{"messages":[{"role":"user","content":"x"}],"options":{"keep_alive":-1,"num_predict":4}}'
expect "keep_alive -1 per request rejected" 400
keyreq "$KEY" POST /api/v1/models/smollm2-135m/chat '{"messages":[{"role":"user","content":"x"}],"options":{"num_ctx":2048,"num_predict":4}}'
expect "the effective num_ctx is accepted" 200
mgmt PATCH "/api/v1/deployments/${DEP[smollm2-135m]}" '{"limits":{"num_ctx":{"max":4096,"adjustable":true},"keep_alive":{"max":600,"adjustable":true}}}'
expect "installer marks num_ctx / keep_alive adjustable" 200
wait_for "smollm2-135m ready after the limits change" 300 dep_ready "${DEP[smollm2-135m]}"
keyreq "$KEY" GET /api/v1/models/smollm2-135m/schema
check "schema: num_ctx adjustable up to 4096" jq -e '.properties.num_ctx["x-modelbox-adjustable"] == true and .properties.num_ctx.maximum == 4096' "$WORK/body"
keyreq "$KEY" POST /api/v1/models/smollm2-135m/chat '{"messages":[{"role":"user","content":"Hi"}],"options":{"num_ctx":1024,"keep_alive":"2m","num_predict":4}}'
expect "adjustable num_ctx within bounds" 200
keyreq "$KEY" POST /api/v1/models/smollm2-135m/chat '{"messages":[{"role":"user","content":"x"}],"options":{"num_ctx":8192,"num_predict":4}}'
expect "adjustable num_ctx above max rejected" 400
keyreq "$KEY" POST /api/v1/models/smollm2-135m/chat '{"messages":[{"role":"user","content":"x"}],"options":{"keep_alive":"-1s","num_predict":4}}'
expect "keep_alive forever rejected even when adjustable" 400
mgmt PATCH "/api/v1/deployments/${DEP[smollm2-135m]}" '{"limits":{}}'
expect "reset limits" 200
wait_for "smollm2-135m ready" 300 dep_ready "${DEP[smollm2-135m]}"

# ------------------------------------------------------------------ authn/authz

log "authentication and key scopes"
keyreq "" POST /v1/chat/completions "$CHAT"
expect "no key" 401
keyreq "mbx_$(rnd 32 | tr -dc 'A-Za-z0-9' | head -c 43)" POST /v1/chat/completions "$CHAT"
expect "wrong key" 401
keyreq "$KEY_EMB" POST /v1/chat/completions "$CHAT"
check "key scoped to another model -> 403/404 ($STATUS)" grep -Eq '^(403|404)$' <<<"$STATUS"
keyreq "$KEY_EMB" GET /v1/models
check "scoped key lists only its model" jq -e '[.data[].id] == ["all-minilm-22m"]' "$WORK/body"
keyreq "$KEY_MCP" POST /v1/chat/completions "$CHAT"
check "mcp-only key cannot use /v1 ($STATUS)" grep -Eq '^(401|403)$' <<<"$STATUS"
keyreq "$KEY" GET /api/v1/deployments
check "inference key cannot use the management API ($STATUS)" grep -Eq '^(401|403)$' <<<"$STATUS"
keyreq "$KEY_REV" POST /v1/chat/completions "$CHAT"
expect "key works before revocation" 200
mgmt DELETE "/api/v1/api-keys/$KEY_REV_ID"
expect "revoke key" 204
keyreq "$KEY_REV" POST /v1/chat/completions "$CHAT"
expect "revoked key" 401
STATUS=$(curl -sS -o "$WORK/body" -w '%{http_code}' "$BASE/v1/models" -H "x-api-key: $KEY")
expect "x-api-key header accepted" 200

log "roles"
USER_PW="user-$(rnd 18)"
secret "$USER_PW"
mgmt POST /api/v1/users "{\"email\":\"user@example.com\",\"name\":\"E2E User\",\"role\":\"user\",\"password\":\"$USER_PW\"}"
expect "create user" 201
USER_ID=$(jbody .id)
mgmt POST /api/v1/users "{\"email\":\"installer@example.com\",\"name\":\"E2E Installer\",\"role\":\"installer\",\"password\":\"$USER_PW\"}"
expect "create installer" 201
ADMIN_JAR=$JAR
JAR="$WORK/cookies.user"
mgmt POST /api/v1/auth/login "{\"email\":\"user@example.com\",\"password\":\"$USER_PW\"}"
expect "user login" 200
mgmt POST /api/v1/deployments '{"template_id":"qwen2.5-0.5b"}'
expect "user cannot deploy" 403
mgmt GET /api/v1/users
expect "user cannot list users" 403
mgmt GET /api/v1/catalog
check "user cannot browse the catalog ($STATUS)" grep -Eq '^(403)$' <<<"$STATUS"
mgmt POST /api/v1/api-keys '{"name":"user key","scopes":["inference"],"all_models":true}'
expect "user can create an own key" 201
USER_KEY=$(jbody .secret)
secret "$USER_KEY"
keyreq "$USER_KEY" GET /v1/models
check "user sees no models without grants" jq -e '.data == []' "$WORK/body"
mgmt POST /api/v1/api-keys '{"name":"user manage key","scopes":["manage"]}'
check "user cannot create a manage key ($STATUS)" grep -Eq '^(400|403)$' <<<"$STATUS"

JAR=$ADMIN_JAR
mgmt PATCH "/api/v1/deployments/${DEP[smollm2-135m]}" "{\"grants\":[\"$USER_ID\"]}"
expect "grant smollm2 to the user" 200
keyreq "$USER_KEY" GET /v1/models
check "user sees the granted model" jq -e '[.data[].id] == ["smollm2-135m"]' "$WORK/body"
keyreq "$USER_KEY" POST /v1/chat/completions "$CHAT"
expect "user can chat with the granted model" 200

JAR="$WORK/cookies.installer"
mgmt POST /api/v1/auth/login "{\"email\":\"installer@example.com\",\"password\":\"$USER_PW\"}"
expect "installer login" 200
mgmt GET /api/v1/catalog
expect "installer browses the catalog" 200
mgmt GET /api/v1/nodes
expect "installer can read nodes" 200
mgmt PATCH "/api/v1/nodes/$NODE_ID" '{"name":"renamed"}'
expect "installer cannot manage nodes" 403
mgmt POST /api/v1/enroll-tokens '{"name":"x"}'
expect "installer cannot create enrollment tokens" 403
mgmt DELETE "/api/v1/deployments/${DEP[smollm2-135m]}"
expect "installer cannot delete a deployment of another user" 403
mgmt POST /api/v1/deployments '{"template_id":"smollm2-135m","slug":"installer-smol"}'
expect "installer can deploy" 201
INST_DEP=$(jbody .id)
wait_for "installer deployment ready" 300 dep_ready "$INST_DEP"
mgmt DELETE "/api/v1/deployments/$INST_DEP"
check "installer can undeploy own deployment ($STATUS)" grep -Eq '^(202|204)$' <<<"$STATUS"
JAR=$ADMIN_JAR

# ------------------------------------------------------------------ MCP

log "MCP"
LIST='{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}'
mcp "" /mcp/smollm2-135m "$LIST"
expect "MCP without key" 401
mcp "$KEY_INF" /mcp "$LIST"
expect "MCP with a key without scope mcp" 403
mcp "$KEY" /mcp "{\"jsonrpc\":\"2.0\",\"id\":0,\"method\":\"initialize\",\"params\":{\"protocolVersion\":\"2025-06-18\",\"capabilities\":{},\"clientInfo\":{\"name\":\"e2e\",\"version\":\"1\"}}}"
expect "MCP initialize" 200
check "MCP server info" jq -e '.result.serverInfo.name == "modelbox"' "$WORK/body"
mcp "$KEY" /mcp/smollm2-135m "$LIST"
expect "MCP tools/list (per model)" 200
check "per-model tools include chat" jq -e '[.result.tools[].name] | index("chat") != null' "$WORK/body"
mcp "$KEY" /mcp "$LIST"
check "aggregate tools include list_models, chat, embed, transcribe" jq -e '[.result.tools[].name] as $t | all(("list_models","chat","embed","transcribe"); . as $x | $t | index($x) != null)' "$WORK/body"
mcp "$KEY" /mcp/smollm2-135m '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"chat","arguments":{"prompt":"Say hi.","options":{"num_predict":12}}}}'
expect "MCP chat" 200
check "MCP chat returns text" jq -e '.result.isError != true and (.result.content[0].text | length > 0)' "$WORK/body"
mcp "$KEY" /mcp '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"embed","arguments":{"model":"all-minilm-22m","input":"hello"}}}'
check "MCP embed (aggregate)" jq -e '.result.isError != true' "$WORK/body"
mcp "$KEY" /mcp '{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_models","arguments":{}}}'
check "MCP list_models" jq -e '.result.isError != true and (.result.content[0].text | contains("smollm2-135m"))' "$WORK/body"
B64=$(base64 -w0 "$AUDIO")
printf '{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"transcribe","arguments":{"audio":"%s","filename":"jfk.wav"}}}' "$B64" >"$WORK/mcp-transcribe.json"
mcp "$KEY" /mcp/whisper-tiny-en "@$WORK/mcp-transcribe.json"
check "MCP transcribe" jq -e '.result.isError != true and (.result.content[0].text | length > 0)' "$WORK/body"
mcp "$KEY_EMB" /mcp/smollm2-135m "$LIST"
expect "MCP on a model outside the key's model scope" 404
mcp "$KEY_EMB" /mcp "$LIST"
check "aggregate MCP with a scoped key offers only embed tools" jq -e '[.result.tools[].name] | index("embed") != null and index("chat") == null' "$WORK/body"
STATUS=$(curl -sS -o "$WORK/body" -w '%{http_code}' -X POST "$BASE/mcp" -H "Authorization: Bearer $KEY" \
	-H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' -H 'Origin: https://evil.example' --data-binary "$LIST")
expect "MCP foreign Origin" 403

# ------------------------------------------------------------------ performance

if [[ "$PERF" == 1 ]]; then
	log "performance (smollm2-135m, CPU)"
	PROMPT='Write a short story about a robot learning to paint.'
	N=128
	MSGS="[{\"role\":\"user\",\"content\":\"$PROMPT\"}]"
	REQ_GW="{\"messages\":$MSGS,\"options\":{\"num_predict\":$N,\"seed\":1,\"temperature\":0}}"
	REQ_OL="{\"model\":\"smollm2:135m\",\"messages\":$MSGS,\"stream\":false,\"options\":{\"num_predict\":$N,\"seed\":1,\"temperature\":0,\"num_ctx\":2048}}"
	# A throwaway curl container on the internal drivers network talks to Ollama directly.
	CURL_IMG=curlimages/curl:8.17.0
	PERF_CTR="${PROJECT}-perf-curl"
	docker rm -f "$PERF_CTR" >/dev/null 2>&1 || true
	docker run -d --rm --name "$PERF_CTR" --network "${PROJECT}_drivers" --entrypoint sleep "$CURL_IMG" 3600 >/dev/null
	direct() { docker exec "$PERF_CTR" curl -sS -o /dev/null -w '%{time_total}\n' -X POST http://ollama:11434/api/chat -d "$REQ_OL"; }
	gateway() {
		curl -sS -o /dev/null -w '%{time_total}\n' "$BASE/api/v1/models/smollm2-135m/chat" -H "Authorization: Bearer $KEY" \
			-H 'Content-Type: application/json' --data-binary "$REQ_GW"
	}
	direct >/dev/null
	gateway >/dev/null # warm-up (model load)
	median() { sort -n | awk '{a[NR]=$1} END {print a[int((NR+1)/2)]}'; }
	ROUNDS=${PERF_ROUNDS:-7}
	: >"$WORK/t.direct"
	: >"$WORK/t.gw"
	for i in $(seq 1 "$ROUNDS"); do # alternate the order to cancel out drift
		if ((i % 2)); then direct >>"$WORK/t.direct"; gateway >>"$WORK/t.gw"; else gateway >>"$WORK/t.gw"; direct >>"$WORK/t.direct"; fi
	done
	TD=$(median <"$WORK/t.direct")
	TG=$(median <"$WORK/t.gw")
	keyreq "$KEY" POST /api/v1/models/smollm2-135m/chat "$REQ_GW"
	TOK=$(jbody .usage.completion_tokens)
	EVAL_MS=$(jbody .timings.eval_ms)
	OVER=$(awk -v d="$TD" -v g="$TG" 'BEGIN {printf "%.1f", (g - d) / d * 100}')
	printf '  %d tokens, median of %d: direct %.3fs (%.1f tok/s), gateway %.3fs (%.1f tok/s), overhead %s%% (ollama eval rate %.1f tok/s)\n' \
		"$TOK" "$ROUNDS" "$TD" "$(awk -v t="$TOK" -v s="$TD" 'BEGIN {print t/s}')" "$TG" "$(awk -v t="$TOK" -v s="$TG" 'BEGIN {print t/s}')" "$OVER" \
		"$(awk -v t="$TOK" -v m="$EVAL_MS" 'BEGIN {print t/(m/1000)}')"
	MAXO=${PERF_MAX_OVERHEAD:-5}
	check "gateway overhead < ${MAXO}% (${OVER}%)" awk -v d="$TD" -v g="$TG" -v m="$MAXO" 'BEGIN {exit !((g - d) / d * 100 < m)}'

	# Time to first token. Ollama sends its headers with the first chunk, so curl's
	# time_starttransfer is the TTFT there. The gateway answers with SSE headers
	# right away, so its TTFT is the arrival time of the first content chunk.
	TTFT_OL=$(docker exec "$PERF_CTR" curl -sS -N -o /dev/null -w '%{time_starttransfer}' -X POST http://ollama:11434/api/chat \
		-d "{\"model\":\"smollm2:135m\",\"messages\":$MSGS,\"options\":{\"num_predict\":$N,\"num_ctx\":2048}}")
	# stamps: request start, then one line per SSE content event (seconds).
	sse_times() {
		local t0
		t0=$(date +%s.%N)
		echo "$t0"
		curl -sS -N "$BASE/v1/chat/completions" -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
			--data-binary "{\"model\":\"smollm2-135m\",\"messages\":$MSGS,\"max_tokens\":$N,\"stream\":true}" |
			while IFS= read -r line; do
				if [[ "$line" == *'"content":"'?* ]]; then date +%s.%N; fi
			done
	}
	sse_times >"$WORK/sse.times"
	TTFT_GW=$(awk 'NR==1 {s=$1} NR==2 {printf "%.3f", $1 - s}' "$WORK/sse.times")
	SPREAD=$(awk 'NR==2 {f=$1} {l=$1} END {printf "%.3f", l - f}' "$WORK/sse.times")
	EVENTS=$(($(wc -l <"$WORK/sse.times") - 1))
	printf '  time to first token: gateway (SSE, first content event) %.3fs, direct (ollama NDJSON) %.3fs\n' "$TTFT_GW" "$TTFT_OL"
	printf '  stream: %d content events spread over %.3fs (incremental, not buffered)\n' "$EVENTS" "$SPREAD"
	check "stream is incremental (events spread over ${SPREAD}s)" awk -v g="$SPREAD" -v e="$EVENTS" 'BEGIN {exit !(g > 0.2 && e > 10)}'
	check "TTFT through the gateway < direct + 100 ms" awk -v g="$TTFT_GW" -v d="$TTFT_OL" 'BEGIN {exit !(g < d + 0.1)}'
	docker rm -f "$PERF_CTR" >/dev/null 2>&1 || true
	printf '{"tokens":%s,"rounds":%s,"direct_s":%s,"gateway_s":%s,"overhead_pct":%s,"ttft_gateway_s":%s,"ttft_direct_s":%s}\n' \
		"$TOK" "$ROUNDS" "$TD" "$TG" "$OVER" "$TTFT_GW" "$TTFT_OL" >"$WORK/perf.json"
fi

# ------------------------------------------------------------------ undeploy

log "undeploy"
mgmt DELETE "/api/v1/deployments/${DEP[all-minilm-22m]}"
check "undeploy all-minilm-22m ($STATUS)" grep -Eq '^(202|204)$' <<<"$STATUS"
mgmt DELETE "/api/v1/deployments/${DEP[whisper-tiny-en]}"
check "undeploy whisper-tiny-en ($STATUS)" grep -Eq '^(202|204)$' <<<"$STATUS"
gone() { mgmt GET "/api/v1/deployments/$1" && [[ "$STATUS" == 404 ]]; }
wait_for "all-minilm-22m removed" 120 gone "${DEP[all-minilm-22m]}"
wait_for "whisper-tiny-en removed" 120 gone "${DEP[whisper-tiny-en]}"
check "ollama no longer has all-minilm" bash -c "! ${DOCKER:-docker} compose -p $PROJECT -f $ROOT/docker-compose.yml --env-file $WORK/.env exec -T ollama ollama list | grep -q all-minilm"
check "ollama still has smollm2 (still deployed)" bash -c "${DOCKER:-docker} compose -p $PROJECT -f $ROOT/docker-compose.yml --env-file $WORK/.env exec -T ollama ollama list | grep -q smollm2"
check "whisper model file deleted" bash -c "! ${DOCKER:-docker} compose -p $PROJECT -f $ROOT/docker-compose.yml --env-file $WORK/.env exec -T whisper ls /models/whisper | grep -q tiny"
keyreq "$KEY" POST /v1/embeddings '{"model":"all-minilm-22m","input":"x"}'
expect "removed model is gone from /v1" 404

# ------------------------------------------------------------------ images

if [[ "$IMAGES" == 1 ]]; then
	log "images (flux2-klein-4b, CPU)"
	mgmt GET /api/v1/settings
	mgmt PUT /api/v1/settings "$(jq -c '.default_ram_overcommit = 2' "$WORK/body")" # other models are idle
	expect "allow RAM overcommit" 200
	mgmt POST /api/v1/deployments '{"template_id":"flux2-klein-4b"}'
	expect "deploy flux2-klein-4b" 201
	[[ "$STATUS" == 201 ]] || die "cannot continue without flux2-klein-4b"
	IMG_DEP=$(jbody .id)
	wait_for "flux2-klein-4b ready" 3600 dep_ready "$IMG_DEP"
	keyreq "$KEY" POST /v1/images/generations '{"model":"flux2-klein-4b","prompt":"a red apple on a white table, photo","size":"256x256","seed":1}'
	expect "image generation (OpenAI API)" 200
	jbody '.data[0].b64_json' | base64 -d >"$WORK/apple.png"
	check "image is a PNG of 256x256" bash -c "head -c 24 '$WORK/apple.png' | od -An -v -tx1 | tr -d ' \n' | grep -q '^89504e470d0a1a0a.*0000010000000100$'"

	# Edit as a background job.
	STATUS=$(curl -sS -o "$WORK/body" -w '%{http_code}' "$BASE/api/v1/models/flux2-klein-4b/images/edit" -H "Authorization: Bearer $KEY" \
		-H 'Prefer: respond-async' -F "image=@$WORK/apple.png" -F 'prompt=make the apple green' -F 'options={"seed":1}')
	expect "image edit accepted as background job" 202
	JOB=$(jbody .id)
	job_done() {
		keyreq "$KEY" GET "/api/v1/jobs/$JOB"
		[[ "$(jbody .status)" == failed ]] && die "image job failed: $(jbody .error.message)"
		[[ "$(jbody .status)" == done ]]
	}
	wait_for "image edit done" 900 job_done
	jbody '.result.images[0].b64_json' | base64 -d >"$WORK/apple-green.png"
	check "edited image is a PNG" bash -c "head -c 8 '$WORK/apple-green.png' | od -An -v -tx1 | tr -d ' \n' | grep -qx 89504e470d0a1a0a"
	keyreq "$KEY" DELETE "/api/v1/jobs/$JOB"
	expect "delete the job" 204

	# Enlarge the apple and cut it out (small models).
	declare -A IMG_TOOL=([real-esrgan-x4plus]=upscale [isnet]=cutout)
	for t in "${!IMG_TOOL[@]}"; do
		mgmt POST /api/v1/deployments "{\"template_id\":\"$t\"}"
		expect "deploy $t" 201
		DEP[$t]=$(jbody .id)
	done
	for t in "${!IMG_TOOL[@]}"; do
		wait_for "$t ready" 900 dep_ready "${DEP[$t]}"
		STATUS=$(curl -sS -o "$WORK/body" -w '%{http_code}' "$BASE/api/v1/models/$t/images/${IMG_TOOL[$t]}" -H "Authorization: Bearer $KEY" -F "image=@$WORK/apple.png")
		expect "$t: ${IMG_TOOL[$t]}" 200
		jbody '.images[0].b64_json' | base64 -d >"$WORK/apple-${IMG_TOOL[$t]}.png"
	done
	# PNG header: width and height (4 bytes each), bit depth 8, colour type 6 = with alpha.
	check "enlarged image has 1024x1024 pixels" bash -c "head -c 24 '$WORK/apple-upscale.png' | od -An -v -tx1 | tr -d ' \n' | grep -q '0000040000000400$'"
	check "cut-out has 256x256 pixels and transparency" bash -c "head -c 26 '$WORK/apple-cutout.png' | od -An -v -tx1 | tr -d ' \n' | grep -q '00000100000001000806$'"
	if [[ "$KEEP" != 1 ]]; then
		for t in "${!IMG_TOOL[@]}"; do
			mgmt DELETE "/api/v1/deployments/${DEP[$t]}"
			wait_for "$t removed" 120 gone "${DEP[$t]}"
		done
		mgmt DELETE "/api/v1/deployments/$IMG_DEP"
		wait_for "flux2-klein-4b removed" 120 gone "$IMG_DEP"
		check "image model files deleted" bash -c "! ${DOCKER:-docker} compose -p $PROJECT -f $ROOT/docker-compose.yml --env-file $WORK/.env exec -T sdcpp find /models/sdcpp -type f | grep -q ."
	fi
fi

mgmt GET /api/v1/audit
check "audit log has deploy entries" jq -e '[.entries[].action] | any(test("deploy"))' "$WORK/body"

# ------------------------------------------------------------------ client IP (last: locks out this host's logins)

log "X-Forwarded-For from untrusted peers is ignored (M3)"
# Ten failures with rotating X-Forwarded-For values and e-mails: if XFF were
# honoured every attempt would count for a different client.
for i in $(seq 1 10); do
	STATUS=$(curl -sS -o "$WORK/body" -w '%{http_code}' -X POST "$BASE/api/v1/auth/login" -H 'Content-Type: application/json' \
		-H 'X-Modelbox-CSRF: 1' -H "Origin: $BASE" -H "X-Forwarded-For: 203.0.113.$i" \
		--data-binary "{\"email\":\"nobody$i@example.com\",\"password\":\"wrong-password-$i\"}")
done
STATUS=$(curl -sS -o "$WORK/body" -w '%{http_code}' -X POST "$BASE/api/v1/auth/login" -H 'Content-Type: application/json' \
	-H 'X-Modelbox-CSRF: 1' -H "Origin: $BASE" -H "X-Forwarded-For: 198.51.100.77" \
	--data-binary '{"email":"nobody-else@example.com","password":"wrong-password-x"}')
expect "per-client login limit not bypassed by spoofed X-Forwarded-For" 429

# ------------------------------------------------------------------ summary

log "result: $PASS passed, $FAIL failed"
for f in "${FAILED[@]}"; do echo "  - $f"; done
[[ "$FAIL" == 0 ]]

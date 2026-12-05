#!/usr/bin/env sh
set -eu

ROOT=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
CYCLES=${CYCLES:-3}
KEEP_WORK_DIR=${KEEP_WORK_DIR:-0}
SSH_TUNNEL_BIN=${SSH_TUNNEL_BIN:-}
SSHD=$(command -v sshd 2>/dev/null || true)
if [ -z "$SSHD" ] && [ -x /usr/sbin/sshd ]; then
  SSHD=/usr/sbin/sshd
fi
for command in go python3 curl ssh-keygen; do
  if ! command -v "$command" >/dev/null 2>&1; then
    echo "missing required command: $command" >&2
    exit 1
  fi
done
if [ -z "$SSHD" ]; then
  echo "missing OpenSSH server (sshd)" >&2
  exit 1
fi
case "$CYCLES" in
  ''|*[!0-9]*|0)
    echo "CYCLES must be a positive integer" >&2
    exit 1
    ;;
esac

WORK_DIR=$(mktemp -d "${TMPDIR:-/tmp}/ssh-tunnel-reconnect.XXXXXX")
CLIENT_PID=
PROXY_PID=
HTTP_PID=
SSHD_PID=
cleanup() {
  trap - EXIT INT TERM
  for pid in "$CLIENT_PID" "$PROXY_PID" "$HTTP_PID" "$SSHD_PID"; do
    if [ -n "$pid" ]; then
      kill "$pid" 2>/dev/null || true
    fi
  done
  for pid in "$CLIENT_PID" "$PROXY_PID" "$HTTP_PID" "$SSHD_PID"; do
    if [ -n "$pid" ]; then
      wait "$pid" 2>/dev/null || true
    fi
  done
  if [ "$KEEP_WORK_DIR" = "1" ]; then
    echo "test files retained in $WORK_DIR"
  else
    rm -rf "$WORK_DIR"
  fi
}
trap cleanup EXIT INT TERM

fail() {
  echo "FAIL: $*" >&2
  if [ -f "$WORK_DIR/client.log" ]; then
    echo "--- client log ---" >&2
    cat "$WORK_DIR/client.log" >&2
  fi
  exit 1
}

cd "$ROOT"
ports=$(python3 -c 'import socket
listeners = [socket.socket() for _ in range(4)]
for listener in listeners:
    listener.bind(("127.0.0.1", 0))
print(" ".join(str(listener.getsockname()[1]) for listener in listeners))
for listener in listeners:
    listener.close()')
set -- $ports
SSH_PORT=$1
PROXY_PORT=$2
LOCAL_PORT=$3
HTTP_PORT=$4

mkdir -p "$WORK_DIR/www"
printf 'ssh-tunnel-reconnect-ok\n' > "$WORK_DIR/www/index.html"
ssh-keygen -q -t ed25519 -N '' -f "$WORK_DIR/ssh_host_ed25519_key"
ssh-keygen -q -t ed25519 -N '' -f "$WORK_DIR/id_ed25519"
cp "$WORK_DIR/id_ed25519.pub" "$WORK_DIR/authorized_keys"
chmod 600 "$WORK_DIR/authorized_keys"

cat > "$WORK_DIR/sshd_config" <<EOF
Port $SSH_PORT
ListenAddress 127.0.0.1
HostKey $WORK_DIR/ssh_host_ed25519_key
PidFile $WORK_DIR/sshd.pid
AuthorizedKeysFile $WORK_DIR/authorized_keys
PasswordAuthentication no
KbdInteractiveAuthentication no
UsePAM no
AllowTcpForwarding yes
AllowUsers $(id -un)
StrictModes no
LogLevel VERBOSE
EOF

cat > "$WORK_DIR/config.yaml" <<EOF
servers:
  reconnect-stress:
    host: "127.0.0.1"
    port: $PROXY_PORT
    username: "$(id -un)"
    auth:
      type: "key_totp"
      key_path: "$WORK_DIR/id_ed25519"
      totp_seed: "JBSWY3DPEHPK3PXP"
    forwards:
      - name: "http"
        local_host: "127.0.0.1"
        local_port: $LOCAL_PORT
        remote_host: "127.0.0.1"
        remote_port: $HTTP_PORT
    reconnect:
      enabled: true
      initial_delay_seconds: 1
      max_delay_seconds: 2
      max_retries: 0
    keepalive:
      enabled: true
      interval_seconds: 1
EOF
chmod 600 "$WORK_DIR/config.yaml"

"$SSHD" -t -f "$WORK_DIR/sshd_config"
"$SSHD" -D -e -f "$WORK_DIR/sshd_config" > "$WORK_DIR/sshd.log" 2>&1 &
SSHD_PID=$!
python3 -m http.server "$HTTP_PORT" --bind 127.0.0.1 --directory "$WORK_DIR/www" > "$WORK_DIR/http.log" 2>&1 &
HTTP_PID=$!

if [ -z "$SSH_TUNNEL_BIN" ]; then
  SSH_TUNNEL_BIN="$WORK_DIR/ssh-tunnel"
  GOTOOLCHAIN=local go build -o "$SSH_TUNNEL_BIN" ./cmd/ssh-tunnel
fi
GOTOOLCHAIN=local go build -o "$WORK_DIR/blackhole-proxy" ./test/reconnect/blackhole_proxy.go
"$WORK_DIR/blackhole-proxy" "127.0.0.1:$PROXY_PORT" "127.0.0.1:$SSH_PORT" "$WORK_DIR/drop" > "$WORK_DIR/proxy.log" 2>&1 &
PROXY_PID=$!

"$SSH_TUNNEL_BIN" run reconnect-stress --config "$WORK_DIR/config.yaml" > "$WORK_DIR/client.log" 2>&1 &
CLIENT_PID=$!

wait_http() {
  timeout=$1
  deadline=$(( $(date +%s) + timeout ))
  while [ "$(date +%s)" -lt "$deadline" ]; do
    if curl -fsS --max-time 2 "http://127.0.0.1:$LOCAL_PORT/" >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  return 1
}

wait_http 15 || fail "initial SSH forwarding did not become ready"
echo "initial forwarding is ready; starting $CYCLES silent-disconnect cycles"

cycle=1
while [ "$cycle" -le "$CYCLES" ]; do
  touch "$WORK_DIR/drop"
  echo "cycle $cycle: established TCP is now silently unresponsive"
  sleep 28

  timeout_count=$(grep -c 'keepalive failed: keepalive response timed out after 10s' "$WORK_DIR/client.log" || true)
  if [ "$timeout_count" -lt "$cycle" ]; then
    fail "cycle $cycle did not detect the stale SSH session without forwarding traffic"
  fi
  handshake_timeouts=$(grep -c 'ssh: handshake failed:.*i/o timeout' "$WORK_DIR/client.log" || true)
  if [ "$handshake_timeouts" -lt "$cycle" ]; then
    fail "cycle $cycle did not time out the interrupted SSH handshake"
  fi

  rm -f "$WORK_DIR/drop"
  echo "cycle $cycle: network restored; waiting for automatic reconnect"
  wait_http 40 || fail "cycle $cycle forwarding did not recover automatically"

  connected_count=$(grep -c 'SSH connection established for reconnect-stress' "$WORK_DIR/client.log" || true)
  if [ "$connected_count" -lt "$((cycle + 1))" ]; then
    fail "cycle $cycle did not establish a replacement SSH session"
  fi
  echo "cycle $cycle passed: stale session detected, handshake retried, forwarding restored"
  cycle=$((cycle + 1))
done

echo "PASS: $CYCLES silent-disconnect cycles recovered without restarting the client"
echo "--- client log ---"
cat "$WORK_DIR/client.log"

# Local reconnect testing

## Silent-disconnect stress test

Run the real OpenSSH reconnect stress test without Docker:

```bash
./scripts/reconnect-stress.sh
```

The script builds the current client, generates disposable host and client keys, starts a local OpenSSH server and HTTP target, and runs three silent-disconnect cycles. A controlled TCP proxy keeps established connections open while stopping traffic, simulating the stale connection left by sleep or a network change. Each cycle requires keepalive detection without forwarding traffic, an SSH handshake timeout and retry, and successful HTTP forwarding after recovery.

Requirements: Go, Python 3, curl, `ssh-keygen`, and a local `sshd`. The test uses dynamically allocated loopback ports and removes its temporary files on exit.

To select the cycle count or test a previously built binary:

```bash
CYCLES=5 ./scripts/reconnect-stress.sh
CYCLES=1 SSH_TUNNEL_BIN=/path/to/ssh-tunnel ./scripts/reconnect-stress.sh
```

Set `KEEP_WORK_DIR=1` to retain generated test files and logs. The fixture secret `JBSWY3DPEHPK3PXP` is only a placeholder because the local OpenSSH fixture accepts the generated key without requesting TOTP.

## Local Linux container test

Build and run the test OpenSSH + PAM TOTP container:

```bash
docker build -t ssh-tunnel-totp-test ./test/sshd-totp
docker run --rm --name ssh-tunnel-totp-test -p 2222:22 ssh-tunnel-totp-test
```

In another terminal, build and run the client:

```bash
go build -o ssh-tunnel ./cmd/ssh-tunnel
./ssh-tunnel check local-test --config ./test/sshd-totp/config.yaml
./ssh-tunnel run local-test --config ./test/sshd-totp/config.yaml
```

Verify the local forward:

```bash
curl http://127.0.0.1:8080
```

Reconnect test:

```bash
docker exec ssh-tunnel-totp-test sh -c 'pkill sshd; /usr/sbin/sshd'
```

The client should log that the session ended, reconnect, and continue serving the local forward.

Failure tests:

- Change `totp_seed` and confirm authentication fails with guidance to check seed and time.
- Bind `127.0.0.1:8080` with another process and confirm `check` reports the occupied local port.
- Change `remote_port` to a closed port and confirm per-connection forwarding logs show the remote dial failure.

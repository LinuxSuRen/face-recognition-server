# Desktop Agent guard contract

## Quick start: Face in Docker Desktop, Agent on macOS

Use a Face build containing this integration. On the Mac, install FFmpeg and grant camera and automation permissions to the process running the [Agent](https://github.com/LinuxSuRen/desktop-agent/releases/tag/v0.1.0). Use existing credentials or follow the Agent's development certificate instructions. In the extracted Agent directory run:

```sh
./desktop-agent serve -ca certs/ca.pem -cert certs/desktop.pem -key certs/desktop.key \
  -allow camera,lock,locked,wake
```

Create a separate client directory containing only `ca.pem`, `face.pem`, `face.key` and this `agents.json`:

```json
{
  "macbook": {
    "address": "host.docker.internal:9443",
    "ca": "/run/desktop/ca.pem",
    "cert": "/run/desktop/face.pem",
    "key": "/run/desktop/face.key"
  }
}
```

Mount that directory read-only at `/run/desktop` and set `FACE_RECOGNITION_DESKTOP_AGENTS=/run/desktop/agents.json`. Restart Face. Never mount the CA signing key. For a native Face on the same host use `127.0.0.1:9443` and paths readable by the Face process. If Docker cannot reach the loopback listener, set the Agent's `-addr` to a reachable host interface and firewall it to trusted clients. For a remote machine use its routable address.

For TLS errors, verify the server certificate contains the connecting name or IP as a SAN. If connecting by IP to a certificate with only a DNS SAN, add `"server_name":"desktop.local"` inside the alias **only if** that is the expected DNS identity in the certificate. Otherwise reissue a matching certificate. Check that the client and server trust each other's CAs and restart after rotation. There is no insecure fallback.

Select the discovered camera in **屏幕守护 → 守护设置** and save. A `camera_disabled` status can also mean FFmpeg is absent. Discovery proves enumeration, not that a camera can be opened: enable the guard with the model engine ready and verify the preview. Use a safe test policy; enabling the guard may actually lock the selected desktop. Several aliases may be configured, but only one guard target is active at a time.

## API

Face connects to Desktop Agent v0.1.0 via mTLS, using desktop.v1.Desktop. The operator configures an allowlist of aliases (see README). The browser can select `agent://alias/<escaped-camera-id>` but can never supply credentials or a network destination. Only the administrator can use `/api/v1/guard/*`. Remote video is for the guard and its authorized preview, never for login. All manual and automatic controls target the saved source, never a draft selection. Switching sources stops the previous reader first. Remote sources require `wake_on_trusted=false` and `require_eyes_open=false`.

`GET /api/v1/guard/sources` retains `current` and `data` (`{value,label,kind}` with `kind: "agent"` for a remote source), and adds `agents`, a sorted array of `{alias, status, capabilities, camera_count}`. `capabilities` is an array of enabled, supported feature names (`lock`, `locked`, `wake`, `camera`, `screenshot`). `camera_count` is the number of selectable cameras reported now. No host, credentials, certificates or underlying errors are returned. One failed endpoint must not suppress another. Refresh explicitly; do not poll the discovery endpoint.

| status | Meaning |
|---|---|
| `ok` | Discovery succeeded, at least one camera |
| `no_cameras` | Connected, no cameras found |
| `camera_disabled` | Connected, camera not enabled or unsupported |
| `camera_error` | Connected, camera discovery failed |
| `tls_error` | Certificate or handshake problem; verify CA, client key pair and server_name/SAN |
| `offline` | Unreachable or timed out |

Always keep the saved selection visible, even while offline. Before manual lock or wake, save any pending source change. A successful wake is not an unlock. `GET /api/v1/guard/locked` returns `{known,locked}`; never infer unlocked from an unknown state.

## Reproduce the integration tests

Run on Linux with Python 3, OpenSSL 3, FFmpeg, a CGO-enabled Face binary and the extracted Linux desktop-agent v0.1.0 archive. Use absolute paths. The released Agent validates `/dev/video0` metadata and sysfs index 0; on a headless host provision a virtual V4L2 device first. The test uses an isolated database, generated credentials, a synthetic FFmpeg input and marker commands for lock/wake. It does not open the physical camera. Explicitly supply an authorized single-face test image for the recognition checks.

```sh
export FRS_SERVER_BIN="$PWD/bin/server" FRS_AGENT_DIR=/path/to/extracted-agent
export FACE_RECOGNITION_MODELS="$PWD/models" FACE_RECOGNITION_ORT_LIB="$PWD/onnxruntime-lib/libonnxruntime.so"
export FRS_TEST_IMAGE=/path/to/face-test.jpg
python3 scripts/test-desktop-agent.py
```

For Chrome coverage build Face with the production Vue assets embedded as in CI, make `playwright-core` available to Node, then run `FRS_BROWSER_TEST=1 CHROME_BIN=/usr/bin/google-chrome python3 scripts/test-desktop-agent.py`. Set `FRS_SCREENSHOTS` to a directory to capture the desktop and mobile views. `FRS_VERBOSE=1` shows subprocess stderr for troubleshooting. The separate `go test -race ./...` suite also covers permission and invalid-source checks without hardware.

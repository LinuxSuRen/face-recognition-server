# face-recognition-server

<p align="center">
  <img src="docs/logo.svg" width="110" alt="face-recognition-server logo" />
</p>

[![ci](https://github.com/LinuxSuRen/face-recognition-server/actions/workflows/ci.yml/badge.svg)](https://github.com/LinuxSuRen/face-recognition-server/actions/workflows/ci.yml)
[![release](https://github.com/LinuxSuRen/face-recognition-server/actions/workflows/release.yml/badge.svg)](https://github.com/LinuxSuRen/face-recognition-server/actions/workflows/release.yml)
[![GitHub release](https://img.shields.io/github/v/release/LinuxSuRen/face-recognition-server)](https://github.com/LinuxSuRen/face-recognition-server/releases)
[![container image](https://img.shields.io/badge/image-ghcr.io-2496ed)](https://github.com/LinuxSuRen/face-recognition-server/pkgs/container/face-recognition-server)

Standalone face recognition service written in **Go + Vue 3**, built on
[ONNX Runtime](https://onnxruntime.ai/) inference of two open models from the
Apache-2.0 licensed [opencv_zoo](https://github.com/opencv/opencv_zoo):

| Model | Role |
| --- | --- |
| [YuNet](https://github.com/opencv/opencv_zoo/tree/main/models/face_detection_yunet) | face detection with 5-point landmarks |
| [SFace](https://github.com/opencv/opencv_zoo/tree/main/models/face_recognition_sface) | face embedding / recognition |

The whole pipeline — detection decoding, NMS, landmark alignment, embedding
post-processing and matching — is pure Go on top of the ONNX Runtime C API.
Employee profiles and face samples live in one SQLite file; enrollment
images are stored with their 128-d normalized embeddings.

## Features

- **Face library management** (REST + Vue UI): employee profiles, sample
  upload, camera capture, deletion, previews.
- **Image recognition**: multi-face detection with known / unknown verdicts,
  similarity scores and quality-aware `unusable` classification.
- **Enrollment quality gates**: minimum face size (48 px), area ratio
  (≥ 1.5%), Laplacian blur, single-person check, and a consistency floor
  against the employee's existing samples (cosine ≥ 0.35).
- **RTSP live recognition** over SSE: ffmpeg pulls the stream, the server
  analyzes the latest frame at its own pace, the browser renders boxes with
  zero polling; the local camera works too (frames posted from the browser).
- **RTSP enrollment**: the first qualified face requires a manual
  confirmation, then up to 5 samples are auto-collected with pose hints, a
  2-second minimum interval and similarity-based skipping.
- **Screen guard** (屏幕守护): an optional background watch of one local or remote
  camera that **locks the desktop** when a face that is not enrolled stays
  in front of it — with a trigger delay, a cooldown and an audited frame
  snapshot per lock. When a trusted person comes back in front of the locked
  screen the guard can **wake the display again** (the session stays locked).
  The login page can **reuse the local guard camera stream**, so face login keeps
  working while the guard owns the device.
- **Stranger auto-enrollment**: unknown faces seen repeatedly are promoted to
  employee profiles (flagged `auto_enrolled`); the screen guard deliberately
  does not trust those profiles.
- **External recognition API** with bearer tokens (scopes `verify`,
  `identify`, `enroll`) so other systems can add face login on top of this
  platform.
- **Platform login**: local accounts (bcrypt) plus **face login** — bind
  your face under 我的人脸 and sign in from the login page's camera — and
  OIDC federated login (authorization code + PKCE; works with any compliant
  issuer such as [home-gate](https://github.com/LinuxSuRen/home-gate)).
  Management endpoints require a session; users and tokens are managed by
  admins.

## External API (face login for other systems)

Admin issues a token in the UI (系统管理 → 对外接口令牌). The token carries
scopes; `Authorization: Bearer face_...` authenticates:

```bash
# enroll a subject (creates the profile on first use)
curl -X POST -H "Authorization: Bearer $TOKEN" \
  -F image=@photo.jpg -F subject=user-42 -F name=Alice \
  http://localhost:8080/api/v1/enroll

# 1:1 verify — the login check
curl -X POST -H "Authorization: Bearer $TOKEN" \
  -F image=@login.jpg -F subject=user-42 \
  http://localhost:8080/api/v1/verify
# -> {"subject":"user-42","verified":true,"similarity":0.87,"reason":"ok"}

# 1:N identify — who is in this picture?
curl -X POST -H "Authorization: Bearer $TOKEN" \
  -F image=@photo.jpg http://localhost:8080/api/v1/identify

# enrollment status for a subject (used by home-gate's "我的人脸")
curl -H "Authorization: Bearer $TOKEN" \
  http://localhost:8080/api/v1/subjects/user-42
# -> {"subject":"user-42","enrolled":true,"sample_count":2,"name":"Alice","enabled":true}

# remove a subject and all of its face samples
curl -X DELETE -H "Authorization: Bearer $TOKEN" \
  http://localhost:8080/api/v1/subjects/user-42
```

`verified` requires similarity ≥ `FACE_RECOGNITION_KNOWN_THRESHOLD`;
`reason` distinguishes `ok`, `below_threshold`, `subject_not_found`,
`subject_not_enrolled` and `no_usable_face`.

## Quick start

```bash
# 0. fetch the onnxruntime shared library matching onnxruntime_go
#    (pinned version, SHA-256 verified; unpacks into third_party/ and links
#    ./onnxruntime-lib so no system install is needed)
make ort

# 1. build & run (CGO + onnxruntime + ffmpeg for RTSP)
make build && ./bin/server

# 2. open http://localhost:8080 — the first boot creates the admin account
# and prints its one-time password (see Initial admin credential)
```

`make ort` wraps `./scripts/download-onnxruntime.sh`: override the version
with `ORT_VERSION`/`ONNXRUNTIME_VERSION`, verify a custom archive with
`ONNXRUNTIME_SHA256`, or point at an existing library with
`FACE_RECOGNITION_ORT_LIB`. Local builds then need no environment variable at
all — the loader discovers `./onnxruntime-lib/`,
`third_party/onnxruntime-*/lib/`, the directory next to the binary and the
system library directories, and the error banner lists every path it tried.

The first boot downloads the ONNX models (~97 MB total) into
`FACE_RECOGNITION_MODELS` (`./models`) **in the background** — the server
starts immediately and the 模型下载 page reports each file's progress, error
and on-disk path, verified against pinned SHA-256 digests: YuNet, SFace and
YOLOX from the Apache-2.0 OpenCV Zoo, `open_closed_eye.onnx` from the
Apache-2.0 OpenVINO Open Model Zoo, and the ViT-Tiny person re-identification
model. Once the download finishes the inference engine lights up without a
restart. For an air-gapped or pre-warmed deployment fetch them ahead of time
and keep auto download off:

```bash
./scripts/download-models.sh          # or scripts/download-models.ps1
FACE_RECOGNITION_MODELS_AUTO_DOWNLOAD=disabled make build && ./bin/server
```

Docker (the published image ships the web UI, the ONNX models, onnxruntime
and ffmpeg; keep the face database on a volume):

```bash
docker run -d --name face-recognition -p 8080:8080 \
  -v face-data:/app/data ghcr.io/linuxsuren/face-recognition-server:latest
# or a pinned version
docker run -d -p 8080:8080 -v face-data:/app/data \
  ghcr.io/linuxsuren/face-recognition-server:0.0.1
```

### Run as a systemd service

The server can install itself as a systemd unit without Docker. Run the
installer from the final application directory (the binary, `models/` and
`onnxruntime-lib/` should stay together):

```bash
# per-user service — no root, uses systemctl --user
./server install-service -scope user -addr 127.0.0.1:8090

# system-wide service
sudo ./server install-service -scope system -user deploy \
  -addr :8090 \
  -data /home/deploy/.local/share/face-recognition-server \
  -models /opt/face/models \
  -ort-lib /opt/face/onnxruntime-lib/libonnxruntime.so

# restart / remove the unit (data and binary are preserved)
./server restart
./server uninstall-service
```

Useful options:

| Option | Meaning |
| --- | --- |
| `-scope user\|system` | Per-user service (default) or system service |
| `-name` | Unit name, default `face-recognition-server` |
| `-bin` | Executable to reference, default the current process |
| `-workdir` | Working directory, default the executable directory |
| `-data` | Data directory, default `<workdir>/data` |
| `-models` / `-ort-lib` | ONNX model directory / ONNX Runtime shared library |
| `-env KEY=VALUE` | Extra environment variable; repeatable |
| `-env-file` | Optional `0600` file for secrets (admin password, OIDC secret) |
| `-no-start` / `-force` / `-dry-run` | Enable without starting / overwrite unit / print only |

The installer writes the unit only; it does **not** copy the binary or model
files. Keep the application directory in place, or pass absolute `-bin`,
`-models` and `-ort-lib` paths. For a user service, run
`loginctl enable-linger "$USER"` if it must keep running after logout.
If moving from Docker, stop the container first to free the port.

Releases are cut by pushing a `v*` tag: the
[release workflow](.github/workflows/release.yml) publishes the multi-arch
GHCR image, the linux/amd64 and linux/arm64 binary tarballs with checksums
and the GitHub release in one go.

> The onnxruntime shared library version must match the one expected by
> [onnxruntime_go](https://github.com/yalue/onnxruntime_go) (1.31.0 at the
> time of writing, i.e. C API version 31); `make ort` downloads exactly that
> version. `ffmpeg` must be on `PATH` for RTSP features. Without
> `FACE_RECOGNITION_ORT_LIB` the loader looks for the platform name
> (`libonnxruntime.so` on Linux, `libonnxruntime.dylib` on macOS,
> `onnxruntime.dll` on Windows) in `./onnxruntime-lib/`, next to the binary,
> `third_party/onnxruntime-*/lib/` and the usual Homebrew/system library
> directories, and reports every attempted path when it fails.
>
> macOS note: the official releases ship an arm64 dylib only. Apple Silicon
> machines work once the path is set; **Intel Macs cannot run the engine** —
> the newest Intel build is 1.23.2, whose C API version (23) predates the 31
> this binding requests. Use the Linux container or a newer machine for local
> inference there.

## Use an existing employee for face login

As an administrator, open **我的人脸 → 关联已有员工** for your own account,
or **系统管理 → 用户管理 → 人脸登录** for another account. Search by employee
number or name and verify the person and **all** their samples before
confirming: the employee will be able to sign in with that account's role.
Only enabled, manually enrolled employees with face features and no existing
account link are offered. Each account and employee can have only one link.

Login reads the employee's current samples without copying photos or vectors.
Only admins may change linked employees and their samples; external enrollment
tokens cannot maintain login credentials. Non-admin users can see their link
but cannot change it. While linked, independent account samples are retained
but inactive. Disabling the employee or removing their last usable sample stops
new face logins without falling back to personal samples. **解除关联** preserves
the employee record. Unlinking or deleting the employee restores the account's
previous personal samples. Password and OIDC login are unaffected.

## Face login from a phone or another computer

Open the login page in the device's browser. **人脸登录** uses that device's
camera (front camera preferred on phones); recognition runs on the server.
A LAN address such as `http://192.168.1.100:8080` is **not** a secure context
for browser capture. Use trusted HTTPS, not a certificate warning bypass.

1. Sign in as an admin on the server via `localhost`. Under **系统管理 → HTTPS**,
   enable HTTPS (off by default, port `8443`). Include the LAN IP or DNS name
   clients will use. Docker users must also publish `-p 8443:8443`.
2. Use a trusted custom certificate or the built-in local CA. For the latter,
   compare the downloaded root's SHA-256 fingerprint with the value shown on
   the server's local admin page **before** trusting it. Trust extends beyond
   this site. Never distribute a private key.
3. Open the HTTPS URL or scan its QR code, confirm there is no certificate
   warning, and allow camera access. Test HTTPS before turning off HTTP access.

See [HTTPS setup, certificate installation and removal (中文)](docs/https.md)
for mobile and desktop instructions, custom PEM files and troubleshooting.

## Server camera settings

On Linux, open **系统管理 → 服务器摄像头** as an administrator. The server
needs `ffmpeg` and access to a V4L2 capture node. Refresh reads the driver's
current mode without opening a stream. This is not a measured inference rate.

- All three input selectors on Auto preserve the original driver defaults.
  For a 720p USB camera, try **1280 × 720 / MJPG / 25 FPS** when listed.
  Selecting just the resolution prefers MJPG and 25 FPS where available.
  YUYV can have a lower FPS limit at the same resolution.
- Output FPS (1–30, default 10) controls JPEG delivery, not the analysis
  interval. Choose a value no higher than the camera's capture rate.
- **保存并应用** reopens the camera and checks a decoded frame against the
  driver before saving. On failure the previous configuration is retained
  and an active guard is restarted. No server restart is needed.
- The guard, server-side face login and **实时识别 → 服务端摄像头** share
  the capture device. With the guard off, preview releases it after four
  seconds without requests. Browser cameras and RTSP are independent. A
  still-image guard source is unchanged until you explicitly apply a camera.
  Changing sources from the guard page resets device-specific parameters.

## Screen guard (auto-lock)

屏幕守护 watches one camera in the background and locks the corresponding desktop
when its **trigger condition** holds. Who counts as a trusted person is
configurable too (信任名单):

- 全部已录入人员 (default): every enrolled employee and every face bound to a
  platform account under 我的人脸;
- 仅限指定的员工清单: only the employees an admin selected in 屏幕守护 →
  信任名单. Anyone else — including enrolled colleagues outside the list and
  account-bound faces — is a stranger, so the “no trusted person in view”
  policy means “lock unless one of the selected employees is in front of the
  camera”. A colleague cannot keep your screen unlocked unless you allow it.

How a lock happens:

- the trigger condition is configurable (触发条件) and must hold for the
  configured delay (default 3 s):

  | 触发条件 | `trigger` | locks when |
  | --- | --- | --- |
  | 出现未授信的人（默认） | `unknown_face` | a face outside the trust list stays in view |
  | 画面中没有授信的人 | `no_known_face` | nobody from the trust list is in view — the owner left, whether the frame is empty or shows a stranger |
  | 画面里完全没有脸 | `no_face` | the frame contains no face at all (tolerates a mis-recognition while the owner still sits there) |

- in the default mode a trusted person disarms the guard, so a colleague
  passing behind you does not lock the screen;
- for **trusted-person sessions**, select `no_known_face`, enable 人体检测
  and 外貌一致性, and set 触发延迟 (e.g. 6 s). Only a trusted face starts a
  session. YOLOX locates bodies; [ViT-Tiny ReID](https://huggingface.co/obendidi/reid-vit-tiny-ONNX)
  compares them with up to 24 distinct, face-confirmed samples in memory.
  Each comparison uses **prior** samples, not the current frame. A matching body
  can maintain the session indefinitely, even with a bystander in view.
  Keyboard activity, motion and an arbitrary body do not prove identity;
- if a frame contains neither a face nor a detected body, the guard can check
  the last trusted body rectangle (dashed blue) without counting it as a new
  detection. It requires a match against **both** the last confirmed crop and
  the face-confirmed gallery, with a floor of 0.80 or your higher threshold.
  Local changes inside the rectangle are also required. After 3 seconds or the
  configured delay (whichever is shorter) without local activity, the crop
  stops confirming presence. The fallback cannot move the box, add samples,
  start a session, or override a detection error;
- after a session starts, the first missing or inconclusive observation starts
  **one** confirmation window. A trusted face or a sufficient match cancels
  it. Otherwise the next analysis at or after the deadline requests a lock
  (subject to cooldown). Returning after expiry requires a trusted face again.
  The legacy presence multiplier and face grace apply to absence triggers
  outside established sessions, not on top of this window. If the models are
  unavailable only face recognition can confirm presence;
- 当前画面 pairs boxes with the exact analyzed image. Scores are cosine
  similarities, **not probabilities**. Missing values mean no comparison.
  The lower threshold (80% of the configured threshold) distinguishes repeated
  low scores from uncertain evidence; neither extends the deadline. Review the
  last minute of scores and recent transitions to tune your camera. Similar
  clothing and occlusion can cause mistakes. This feature never unlocks the OS;
- 分析画面会把已识别的人体标注成姓名而不是「人体 1 / 人体 2」：每当看到受信人脸
  及其对应的身体，该身体的 ReID 外观样本会按人归档到数据库（每人最多保留 24 份），
  之后即使脸转过去、甚至在服务重启后，也能靠身体外观把人体对应到具体的人。
  只有授信名单里的人才会有名字，陌生人的人体仍显示为「人体 N」；这个标注仅用于
  展示，绝不改变锁屏判定；
- when 闭眼时视为不在场 is enabled, a trusted face with closed eyes no longer
  counts as "a trusted person is present": combined with the
  「画面中没有授信的人」 trigger the screen locks after the configured delay,
  so resting with eyes closed protects the screen. The eye state is decided
  by several roll-aligned crops per eye plus an iris-visibility check, and it
  is deliberately biased towards "open": a closed verdict needs every crop to
  disagree and no iris-like blob, so a noisy frame cannot lock the screen.
  The policy only applies after the keyboard/mouse has been idle for
  键鼠空闲门控 seconds (default 60; 0 = always) and after 闭眼确认时长 seconds
  (default 8) of consistently closed frames. It needs the eye state model: if
  it is missing the toggle stays disabled, and the policy also stays inactive
  when idleness cannot be measured (e.g. Wayland or a service without an X11
  session);
- when 授信人出现时点亮屏幕 is enabled, a trusted face in front of the locked
  or blanked screen turns the display back on after the configured delay. The
  session stays locked — the guard never authenticates anybody, so a password,
  fingerprint or whatever the operating system offers is still required. One
  wake per lock episode, with a cooldown;
- after a lock the guard cools down (default 30 s), so the condition staying
  true cannot spam the lock screen;
- every trigger is recorded under 屏幕守护 → 锁屏记录 together with the
  frame that caused it (the audit trail keeps the newest 200 events).

Enable it under **系统管理 → 屏幕守护** (admin only); the settings are
stored in the database, so they survive restarts:

| Setting | Default | Meaning |
| --- | --- | --- |
| 视频源 | `/dev/video0` | dropdown of the V4L2 cameras discovered on the host, plus 自定义 for `image:/path/photo.jpg` (still-picture self-test) or a manual device path |
| 触发条件 | `unknown_face` | what arms the guard: `unknown_face`, `no_known_face` or `no_face` (see the table above) |
| 触发延迟 | `3` s | how long the trigger condition must persist before locking |
| 冷却时间 | `30` s | silent period after a lock |
| 信任名单 | `all` | `all` trusts every enrolled person; `allowlist` trusts only the selected employees (`guard_trust_mode` / `guard_trusted_employees` in the settings store) |
| 授信人出现时点亮屏幕 | 关闭 | wake the display for a trusted face while the screen is locked (`guard_wake_on_trusted`); 唤醒延迟 2 s, 唤醒冷却 30 s. The session stays locked |
| 闭眼时视为不在场 | 关闭 | treat a trusted face with closed eyes as "not present" (`guard_require_eyes_open`), so resting with eyes closed locks the screen; requires the eye-state model and an enabled engine |
| 在场超时倍数 | `2` | multiply the absence delay while somebody is still present (`guard_present_multiplier`, 1-10; 1 disables the extension) |
| 授信宽限期 | `10` s | keep the screen unlocked this long after the last trusted face (`guard_trusted_grace_seconds`, 0-120; 0 disables the grace) |
| 人体检测 | on | locate bodies with YOLOX (`guard_person_detection`) |
| 外貌一致性 | on | use face-confirmed ReID samples in `no_known_face` mode (`guard_person_reid`); also powers naming detected bodies after the enrolled person |
| 外貌相似度阈值 | `0.5` | minimum cosine similarity for a body match (`guard_reid_threshold`, above 0 and at most 1) |
| 键鼠空闲门控 | 60 | only apply the eyes policy after this many idle seconds (`guard_eyes_idle_seconds`); 0 = always. Active typing/scrolling never locks on a noisy eye frame |
| 闭眼确认时长 | 8 | how long the eyes must stay consistently closed before the face counts as absent (`guard_eyes_confirm_seconds`) |

### Multi-user desktop fleet (optional)

For several people or computers sharing one Face service, use [outbound device registration](docs/fleet.md).
Each desktop initiates a TLS connection. Users can run several independent guards, trust only their own account by default and opt into sharing. This requires a fleet-capable Agent, not v0.1.0.

### Remote desktop agent (optional, single guard)

Run [Desktop Agent](https://github.com/LinuxSuRen/desktop-agent/releases/tag/v0.1.0)
in the logged-in desktop session. Face initiates the connection. In **屏幕守护 → 守护设置**,
click **刷新视频源** to see each configured desktop's connection status, capabilities
and cameras. Choose a source and save before testing controls. See the
[connection guide and end-to-end tests](docs/desktop-agent.md) for Docker Desktop,
certificate troubleshooting and the diagnostics response.

For a guard running on a different machine from the camera, set
`FACE_RECOGNITION_DESKTOP_AGENTS` to the **path** of a JSON file and restart
the server. Leave it unset for local-only use. Example:

```json
{
  "office": {
    "address": "desktop.example:9443",
    "ca": "/etc/face/desktop-ca.pem",
    "cert": "/etc/face/face-client.pem",
    "key": "/etc/face/face-client.key",
    "server_name": "desktop.example"
  }
}
```

Use a dedicated client identity trusted by the agent, restrict the private
key to the service account and protect the config from modification. gRPC
requires mutual TLS. `server_name` overrides the address host for certificate
verification; there is no insecure mode. The server refuses to start with
an agent file and `FACE_RECOGNITION_AUTH=disabled`. Grant the agent's camera,
lock, locked and wake permissions as needed; screenshots are not required.

As an administrator, select a camera from `GET /api/v1/guard/sources`.
The source is `agent://alias/<escaped-id>`: use the returned value verbatim
(one URL-escaped segment, e.g. `/dev/video0` becomes `%2Fdev%2Fvideo0`).
Aliases are case-sensitive and must match `[A-Za-z0-9][A-Za-z0-9_-]*`.
For example, with an existing admin session cookie jar:

```bash
curl -b "$COOKIES" -X PUT -H 'Content-Type: application/json' \
  -d '{"source":"agent://office/%2Fdev%2Fvideo0","wake_on_trusted":false,"require_eyes_open":false,"enabled":true}' \
  "$BASE/api/v1/guard/configuration"
curl -b "$COOKIES" "$BASE/api/v1/guard/locked"
curl -b "$COOKIES" -X POST "$BASE/api/v1/guard/wake"
```

The selected alias controls streaming, automatic and manual locking, lock
status and explicit wake. A missing alias, denied permission or disconnect
**never** redirects to the server's own desktop. `known:false` means the
lock state could not be verified, not that the desktop is unlocked. Wake
never unlocks a session. Remote sources cannot use automatic wake, the
local keyboard/mouse idle policy or server-camera login and its preview.
The admin guard preview and audit snapshots still contain remote images.

The generated Go bindings in `internal/desktop/pb` are copied from
`desktop-agent/api/v1` (desktop.v1); update both generated files together
when the contract changes. Run `go test ./internal/guard -run TestDesktopAgentMTLS`
to check the integration with an ephemeral mutual-TLS server and simulated camera.

### Green or tinted video

Some cheap UVC cameras (the HIK 720P among them) freeze their white balance /
chroma state and then stream all-green frames in every V4L2 pixel format —
MJPEG and YUYV, 640×480 and 1280×720 alike — so the picture is green in every
application, browser camera included. The server refreshes the camera color
controls (neutral saturation/hue, automatic white balance, default color
temperature) **at service start and every time the guard opens the device**,
which brings such a camera back.

If the picture is still green, repair the camera manually (needs
`v4l-utils`) or unplug and replug it:

```bash
v4l2-ctl -d /dev/video0 \
  --set-ctrl=white_balance_temperature_auto=1,saturation=128,hue=128
```

Wake support depends on the desktop. On Linux/X11 the guard injects one
synthetic key through XTest, i.e. it wakes the display exactly like a real
user would — this matters on GNOME/mutter, where blanking is owned by the
compositor and `xset dpms force on` alone has no visible effect (it is still
attempted as a best-effort fallback). When the screen is confirmed locked the
key is Return, so the lock screen shows the password/unlock prompt right away;
when the lock state is unknown or the screen is not locked, it is a harmless
Shift tap that cannot activate or submit anything in a focused application.
macOS uses `caffeinate -u -t 1`.
Wayland sessions (including Xwayland) and Windows have no standard way to
wake a blanked locked screen, so the toggle stays disabled unless
`FACE_RECOGNITION_WAKE_COMMAND` names a command that wakes the display (the
same escape hatch as `FACE_RECOGNITION_LOCK_COMMAND`; CI and the end-to-end
suite use marker commands). The guard only ever turns the display on: it never
unlocks, and prefers to wait until a trusted face has stayed in view for the
configured delay so a photo or a passer-by cannot light the screen. A failed
wake is recorded as 点亮失败 in the audit trail and shown on the guard page;
屏幕守护 → 立即测试点亮 verifies the mechanism without locking the screen.

The eye-state policy is enabled in 屏幕守护 → 闭眼时视为不在场. It is only
available when the engine loaded `open_closed_eye.onnx`. Unreadable eye states
are ignored (they never count as absent, so a bad crop cannot lock the
screen); only consistently closed eyes do. The idle gate keeps the policy off
while the user is typing or scrolling, and the confirmation window suppresses
single-frame misclassifications. Wake-on-trusted and the eye policy are
independent.

The allowlist is edited in 屏幕守护 → 信任名单: pick “仅限指定的员工清单”,
search the employee library and tick the people the screen should stay
unlocked for. Saving with an empty list is rejected, and selected employees
must exist and be enabled. The same settings are available through the guard
API as `trust_mode` (`all` / `allowlist`) and `trusted_employee_ids`.

Requirements and caveats:

- The server must run **on the machine whose screen should lock**, inside the
  desktop session (it inherits `DISPLAY` / `DBUS_SESSION_BUS_ADDRESS` from
  there). Locking a different machine from a remote server is out of scope.
- A real camera is pulled with `ffmpeg` (`-f v4l2`); install it
  (`sudo apt install ffmpeg`). Without a camera, `image:/absolute/photo.jpg`
  replays a still picture so the whole chain — recognition → verdict →
  lock → audit — can be validated on a laptop. Pair it with a stand-in lock
  command to avoid locking your own screen:

  ```bash
  FACE_RECOGNITION_LOCK_COMMAND="printf locked > /tmp/guard-locked" ./bin/server
  # then enable 屏幕守护 with 视频源 = image:/tmp/stranger.jpg and watch
  # /tmp/guard-locked appear ~3 s later
  ```

- Locking uses the platform's own mechanism: GNOME's screensaver D-Bus
  (`gdbus … org.gnome.ScreenSaver.Lock`, also used to detect an already
  locked screen), `loginctl lock-session`, `xdg-screensaver lock` on Linux;
  on macOS `CGSession -suspend` on macOS 10.12 and older, otherwise the
  private `login.framework` primitive (`SACLockScreenImmediate`) invoked
  through `python3` + `ctypes`, falling back to the System Events
  Ctrl+Cmd+Q keystroke and finally `pmset displaysleepnow`; and
  `LockWorkStation` on Windows. macOS 10.13+ removed `CGSession`, so the
  python3 fallback is what makes the guard work on current Macs.
  `FACE_RECOGNITION_LOCK_COMMAND` overrides the detection with any command
  that returns once the screen is locked (used by tests and non-GNOME
  compositors such as sway/Hyprland).
- The guard needs the recognition engine (models + onnxruntime); without it
  enabling returns 识别引擎未加载 instead of silently doing nothing.

Docker: the published image ships ffmpeg and the models, but a container
cannot lock the host screen out of the box. Mount the session bus and the
camera, for example

```bash
docker run -d -p 8080:8080 -v face-data:/app/data \
  --device /dev/video0:/dev/video0 \
  -v /run/user/1000/bus:/run/user/1000/bus \
  -e DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus \
  ghcr.io/linuxsuren/face-recognition-server:latest
```

and set `FACE_RECOGNITION_LOCK_COMMAND` when the container user does not
match the desktop session.

### Server-camera face login (camera reuse)

A UVC camera usually allows only one streaming process. While the guard owns
`/dev/video0` the browser can no longer open it, which used to break face
login. The login page therefore reuses the guard's stream:

- `GET /api/v1/auth/camera` reports whether the server camera is usable for
  this client (`local`, `allowed`, `available`, `owner`, `reason`);
- on a direct loopback connection with the server camera available, Auto
  asks the server to capture and verify the face
  (`POST /api/v1/auth/face-login/capture`) instead of calling
  `getUserMedia`, with a live preview from `GET /api/v1/auth/camera/frame`;
- otherwise Auto uses the browser camera. You can also choose the current
  device manually. The login page only offers the server camera on loopback,
  even if the API allow list below is wider;
- passive liveness uses four frames spread over ~1.35 s taken from the
  guard's ring buffer, so the multi-frame check keeps working too.

Security scope: the server camera sees the person in front of the machine, so
the capture endpoints only serve the configured client networks — loopback by
default. `FACE_RECOGNITION_SERVER_CAMERA_LOGIN` controls it:

| Value | Meaning |
| --- | --- |
| `loopback` (default) | only `127.0.0.0/8` and `::1/128` |
| `disabled` | server-camera login off, browser camera only |
| `10.0.0.0/8,192.168.1.5` | explicit allow list (CIDR or single IP) |

The gate reads the peer address, never `X-Forwarded-For`, and attempts are
throttled per client (`429` when hammered). Auto-enrolled strangers (profiles
created by the stranger tracker) are not trusted by the guard: a person seen
a few times must not become an allowed person in front of the locked screen.

## Initial admin credential

There is no default password. The first boot (when the `users` table is still
empty) seeds a single `admin` account whose password is:

- taken from `FACE_RECOGNITION_ADMIN_PASSWORD` when set, or
- generated with `crypto/rand` — 20 characters mixing upper case, lower case,
  digits and symbols, with `0/O` and `1/l/I` excluded so it can be copied off
  the screen safely.

The generated password is available through exactly two channels, both
one-time:

1. a banner on the console of that first boot, and
2. a `0600` file `initial-admin-password` next to the database
   (`data/initial-admin-password` by default, so a container volume keeps it).

Later boots are silent: the database is the source of truth, so an existing
admin is never regenerated and the file is not re-printed. Changing the
password (PATCH `/api/v1/users/{id}` on the `admin` account) deletes the file,
which ends the credential's lifetime; store the new password in your own
vault from then on.

## Configuration

| Variable | Default | Description |
| --- | --- | --- |
| `FACE_RECOGNITION_ADDR` | `:8080` | HTTP listen address; when the port is already in use the server logs a warning and drifts to a free OS-assigned port on the same host |
| `FACE_RECOGNITION_DESKTOP_AGENTS` | unset | path to the [desktop alias and mutual TLS configuration](docs/desktop-agent.md); requires session auth |
| `FACE_RECOGNITION_FLEET_ADDR` | unset | optional [multi-device](docs/fleet.md) TLS gRPC listen address, e.g. `:9444`; requires session auth |
| `FACE_RECOGNITION_FLEET_HOSTS` | `localhost,127.0.0.1` | comma-separated DNS names and IP addresses clients use to reach the fleet listener (certificate SANs) |
| `FACE_RECOGNITION_DB` | `data/faces.sqlite3` | SQLite database file |
| `FACE_RECOGNITION_MODELS` | `models` | directory with the ONNX models |
| `FACE_RECOGNITION_MODELS_AUTO_DOWNLOAD` | `enabled` | download missing ONNX models on boot (`disabled` for air-gapped hosts) |
| `FACE_RECOGNITION_ORT_LIB` | auto-discovered | path to the onnxruntime shared library; when unset `./onnxruntime-lib/`, `third_party/onnxruntime-*/lib/` and the system directories are searched (`make ort` provisions the former) |
| `FACE_RECOGNITION_KNOWN_THRESHOLD` | `0.45` | cosine similarity for a known face |
| `FACE_RECOGNITION_UNKNOWN_THRESHOLD` | `0.35` | below this a face is reported unknown |
| `FACE_RECOGNITION_MAX_IMAGE_MB` | `10` | upload size limit in MB |
| `FACE_RECOGNITION_AUTH` | `enabled` | session auth for management endpoints; `disabled` is the single-user escape hatch |
| `FACE_RECOGNITION_ADMIN_PASSWORD` | random, issued once | bootstrap admin password on first boot (no default password; the generated one is printed once and kept in `initial-admin-password`, 0600) |
| `FACE_RECOGNITION_LOCK_COMMAND` | platform default | shell command the screen guard runs to lock the screen (see Screen guard) |
| `FACE_RECOGNITION_WAKE_COMMAND` | platform default | shell command the screen guard runs to wake the display (X11/macOS auto-detect; needed on Wayland/Windows for 授信人出现时点亮屏幕) |
| `FACE_RECOGNITION_SERVER_CAMERA_LOGIN` | `loopback` | client networks allowed to use the server camera for face login: `loopback`, `disabled` or a comma separated CIDR list |
| `FACE_RECOGNITION_OIDC_ISSUER` | — | OIDC issuer URL (e.g. home-gate); enables SSO |
| `FACE_RECOGNITION_OIDC_CLIENT_ID` | — | OIDC client id |
| `FACE_RECOGNITION_OIDC_CLIENT_SECRET` | — | OIDC client secret |
| `FACE_RECOGNITION_OIDC_REDIRECT_URL` | — | OAuth callback URL (`/api/v1/auth/oauth/callback`) |

## HTTP API

All list endpoints share the pagination contract
`data` / `page` / `total` / `page_size` with `page` starting at 1.

| Method | Path | Purpose |
| --- | --- | --- |
| GET | `/healthz` | status, engine and database readiness |
| POST | `/api/v1/auth/login` | username/password → session cookie |
| POST | `/api/v1/auth/face-login` | face photo → session cookie (face login) |
| POST | `/api/v1/auth/logout` | drop the session |
| GET | `/api/v1/auth/session` | current user, auth/SSO state |
| GET | `/api/v1/auth/oauth/{start,callback}` | OIDC authorization-code + PKCE flow |
| GET / POST / DELETE | `/api/v1/me/faces` | personal login samples; GET also reports linked employee and permission |
| GET | `/api/v1/users/eligible-employees?q=...` | search up to 50 available employees by name or number (admin) |
| PUT | `/api/v1/users/{id}/employee` | link or replace with `{"employee_id":123}`, unlink with `{"employee_id":null}` (admin) |
| POST / GET | `/api/v1/users` | create / page platform users (admin) |
| PATCH | `/api/v1/users/{id}` | rename, reset password (deletes the bootstrap credential file), toggle, role (admin) |
| POST / GET | `/api/v1/tokens` | issue (scope-picked) / list API tokens (admin) |
| DELETE | `/api/v1/tokens/{id}` | revoke a token (admin) |
| POST | `/api/v1/enroll` | bearer: enroll a face for a subject |
| POST | `/api/v1/verify` | bearer: 1:1 verify for face login |
| POST | `/api/v1/identify` | bearer: 1:N identify |
| GET | `/api/v1/subjects/{subject}` | bearer (`enroll` scope): enrollment status |
| DELETE | `/api/v1/subjects/{subject}` | bearer (`enroll` scope): remove subject and samples |
| POST / GET | `/api/v1/faces/employees` | create / page employees |
| GET / PATCH / DELETE | `/api/v1/faces/employees/{id}` | detail (+ samples) / update / delete |
| POST / GET | `/api/v1/faces/employees/{id}/samples` | upload / page face samples |
| GET | `/api/v1/faces/employees/{id}/samples/{sid}/image` | sample image bytes |
| DELETE | `/api/v1/faces/employees/{id}/samples/{sid}` | delete one sample |
| POST | `/api/v1/faces/recognize` | multipart `image` → faces + summary |
| GET / PUT | `/api/v1/rtsp/configuration` | RTSP source URL and transport |
| POST | `/api/v1/rtsp/sessions` | start a session, `{mode:"enroll",employee_id}` optional |
| GET | `/api/v1/rtsp/sessions/{id}` | session snapshot |
| GET | `/api/v1/rtsp/sessions/{id}/events` | SSE: state + analyzed frames |
| POST | `/api/v1/rtsp/sessions/{id}/confirm` | confirm the first enrollment face |
| DELETE | `/api/v1/rtsp/sessions/{id}` | stop the session |
| GET | `/api/v1/models/status` | background model download progress, errors and paths (logged-in) |
| GET | `/api/v1/guard/status` | screen guard state, camera verdict, configuration (admin) |
| GET | `/api/v1/guard/sources` | local and configured agent cameras (admin) |
| GET | `/api/v1/guard/locked` | current target's lock state: `known`, `locked` (admin) |
| PUT | `/api/v1/guard/configuration` | enable/disable, video source, delay, cooldown (admin) |
| POST | `/api/v1/guard/lock` | lock the screen now — the test button (admin) |
| GET | `/api/v1/guard/frame` | newest camera frame as JPEG (admin) |
| GET | `/api/v1/guard/events` | paged lock audit trail (admin) |
| GET | `/api/v1/guard/events/{id}/image` | frame snapshot of one event (admin) |
| POST | `/api/v1/guard/wake` | wake the display now (the 立即测试点亮 button; admin) |
| GET | `/api/v1/auth/camera` | server-camera availability for face login (public, loopback by default) |
| GET | `/api/v1/auth/https` | HTTPS availability and certificate names (public) |
| GET | `/api/v1/auth/https/ca.crt` | local CA public root in DER format, when available |
| GET / PUT | `/api/v1/https/settings` | HTTPS status and configuration (admin) |
| GET | `/api/v1/https/qr` | QR code for a configured HTTPS URL (admin) |
| GET | `/api/v1/auth/camera/frame` | newest guarded frame as the login preview (public, same scope) |
| POST | `/api/v1/auth/face-login/capture` | capture from the server camera → session cookie (public, same scope) |

The UI communicates the same contract in Chinese; backend errors carry
stable English `detail` phrases that the frontend maps to friendly copy.

## Architecture

```
cmd/server            entrypoint: config, store, engine (best effort), HTTP
internal/auth         accounts, sessions, API tokens, OIDC client
internal/engine       pure-Go pipeline: YuNet decode/NMS, SFace alignment,
                      quality gates, image decode/encode
internal/engine/onnxrt  ONNX Runtime binding (cgo build tag + factory)
internal/recognizer   matching (max-template cosine) + enrollment selection
internal/store        SQLite registry (employees + face_templates)
internal/api          HTTP handlers, SSE, RTSP enrollment controller
internal/rtsp         ffmpeg subprocess, latest-frame sessions, events
internal/guard        local screen guard: camera source and shared camera
                      provider for face login, verdict debounce,
                      cooldown, audit events, admin status
internal/screenlock   platform lock commands and already-locked probe
internal/jpegstream   shared JPEG frame scanner for ffmpeg pipes
web/                  Vue 3 + Vite UI, embedded into the binary
```

Without CGO the server still builds and serves health + UI + profile
management; recognition endpoints report the engine as unavailable.

## Development

```bash
make test-nocgo             # pure-Go unit tests, no C toolchain needed
make vet
make web-install web-build  # Vue 3 + Vite frontend
make ort                    # pinned onnxruntime shared library (once)
make build                  # full binary (CGO + onnxruntime)
go test -tags integration ./internal/engine/...   # real-model tests
go test -tags e2e ./internal/e2e/ -v              # boots the real binary:
                            # employee/sample/recognize over HTTP plus an
                            # RTSP loop (ffmpeg serves the sample photo)
```

The `TestE2EScreenGuard*` cases also boot the real binary: they replay a
still photo as the guard camera and set
`FACE_RECOGNITION_LOCK_COMMAND` / `FACE_RECOGNITION_WAKE_COMMAND` to marker
commands, so they need neither a camera nor a desktop session.

CI ([ci.yml](.github/workflows/ci.yml)) runs five lanes: formatting/vet/unit
tests, the web build, the CGO build with real-model integration tests, the
end-to-end suite and a no-push Docker image build.

## License

Apache-2.0. The ONNX models are downloaded from opencv_zoo (Apache-2.0) and
are not committed to this repository.

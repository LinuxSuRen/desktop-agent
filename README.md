<p align="center"><img src="docs/logo.svg" width="120" alt="Desktop Agent"></p>

# Desktop Agent

[CI](https://github.com/LinuxSuRen/desktop-agent/actions/workflows/ci.yml) · [Protocol](api/v1/desktop.proto) · [Apache-2.0](LICENSE)

A Go agent for a **logged-in desktop**. It controls a display and shares a camera over mutually authenticated gRPC. The included MCP stdio adapter uses the same gRPC service, so tool calls cannot bypass its permissions. There is no remote shell, password entry or unlock operation.

```text
Face server (container or LAN) ───────┐
                                    ├── gRPC / mutual TLS → desktop-agent serve → OS / FFmpeg
MCP host → stdio → desktop-agent mcp ┘
```

Face detection, policy, scheduling and event history belong in [Face Recognition Server](https://github.com/LinuxSuRen/face-recognition-server), not here. A standalone MCP client needs no Face server.

## Try it locally

Use Go 1.27 and a trusted `ffmpeg` on PATH for camera capture. Run as the desktop user, **not root or a system service**. Before deployment, test each requested capability on the actual session. Only use on devices you administer with the consent of people being recorded.

```sh
go build -o bin/desktop-agent ./cmd/desktop-agent
bin/desktop-agent version
# POSIX shell + OpenSSL 3. Creates a new certs/ directory; refuses to overwrite it.
sh scripts/dev-certs.sh
bin/desktop-agent serve -ca certs/ca.pem -cert certs/desktop.pem -key certs/desktop.key \
  -allow camera,lock,locked,wake,unlock
```

By default `serve` listens on `127.0.0.1:9443` and **no device actions are enabled**. Add `screenshot` to `-allow` only if explicitly needed. Successful lock, wake and unlock responses mean the OS accepted the request; probe `Locked` separately. Wake turns the display on without unlocking, and cannot resume a sleeping computer over the network. Unlock requires a trusted local `DESKTOP_AGENT_UNLOCK_COMMAND` and `unlock` in `-allow`.

| Desktop | Controls and capture | Camera input |
| --- | --- | --- |
| macOS | System Events, `pmset touch`, `screencapture`; grant Accessibility, Automation, Screen Recording and Camera as applicable | AVFoundation |
| Windows | Interactive Windows PowerShell, user32/WTS and .NET; policy must permit Add-Type | DirectShow |
| Linux | logind-aware desktop; `xset` for X11 wake only, `gnome-screenshot`, `scrot` or `grim` for capture | V4L2 |

[Platform limitations](internal/platform/README.md) · [Camera selection and sharing](internal/camera/README.md). Capabilities indicate local prerequisites, not guaranteed permissions. Camera IDs can change after hot-plug. macOS lock state uses a non-public session flag; Linux depends on the session's LockedHint. Wayland wake is not implemented.

## Connect Face

On Docker Desktop, the container normally reaches the Mac via `host.docker.internal`. If loopback is unreachable, bind `-addr` to a host interface reachable from Docker and restrict inbound TCP 9443 to intended clients. For LAN use, issue a server certificate with the correct DNS/IP SAN. Do not expose this listener to the internet.

Mount **only** `ca.pem`, `face.pem`, `face.key` and the following JSON read-only in Face. Set `FACE_RECOGNITION_DESKTOP_AGENTS` to the JSON file path inside the container and keep Face authentication enabled.

```json
{
  "office": {
    "address": "host.docker.internal:9443",
    "ca": "/run/desktop/ca.pem",
    "cert": "/run/desktop/face.pem",
    "key": "/run/desktop/face.key"
  }
}
```

Use a Face build with the desktop-agent integration. In 屏幕守护 select the enumerated source, for example `agent://office/0` on macOS or `agent://office/%2Fdev%2Fvideo0` on Linux. The selected camera also selects the lock, wake and unlock target. Remote mode supports agent-side auto-unlock after Face verifies a live face and matching body. Remote frames are not a login camera. No fallback to the server's own desktop occurs on connection failure.

## MCP stdio

Configure the MCP host to spawn the following command (use absolute paths). This process is a client of the running `serve` process, not another device owner.

```sh
bin/desktop-agent mcp -addr 127.0.0.1:9443 -ca certs/ca.pem -cert certs/mcp.pem -key certs/mcp.key
```

| MCP tool | gRPC method | Result |
| --- | --- | --- |
| `capabilities` | `Capabilities` | Enabled and locally supported features |
| `lock`, `wake`, `unlock` | `Lock`, `Wake`, `Unlock` | Request accepted |
| `locked` | `Locked` | Boolean or an error, never infer unlocked on failure |
| `screenshot` | `Screenshot` | JPEG image |
| `cameras` | `Cameras` | Camera IDs |
| `camera_frame` with `{"id":"0"}` | `Stream` | One JPEG then cancellation |

Use the gRPC server stream directly for continuous video. Subscribers share one FFmpeg process per device; slow readers drop stale frames. JPEG payloads are limited to 8 MiB; configure the gRPC receive limit above that (e.g. 9 MiB). No audio. Cancel the stream to free the camera.

## Trust boundary

TLS 1.3, a dedicated private CA and a separate certificate per client are required. **All clients trusted by this listener share the same allow-list**. Do not trust a general corporate CA. Configure the MCP host to require human approval for sensitive tools; images returned to it may leave your device. Agent logs record certificate serials, actions and status, not image content. Screenshots use temporary files; Face may retain camera frames in its own event history.

The demo certificates expire after 30 days. Keep `ca.key` offline and never share client keys. For production, issue short-lived credentials with serverAuth/clientAuth usage, rotate files and restart both endpoints. To revoke a compromised client immediately, stop the agent and replace its client trust root and credentials before restarting.

## Build and distribution

After publication, use `go install github.com/linuxsuren/desktop-agent/cmd/desktop-agent@latest` or download the appropriate archive and verify checksums from [Releases](https://github.com/LinuxSuRen/desktop-agent/releases). Release archives do not include FFmpeg. The container image is for the **MCP adapter only**, not for operating the host desktop. Mount only its client credentials, readable by the container user:

```sh
docker run --rm -i -v "$PWD/mcp-client:/tls:ro" ghcr.io/linuxsuren/desktop-agent:latest \
  mcp -addr host.docker.internal:9443 -ca /tls/ca.pem -cert /tls/mcp.pem -key /tls/mcp.key
```

```sh
go test -race ./...
go vet ./...
# Regenerate with protoc 31.1, protoc-gen-go 1.36.12, protoc-gen-go-grpc 1.6.2
protoc --go_out=paths=source_relative:. --go-grpc_out=paths=source_relative:. api/v1/desktop.proto
```

Keep the generated Face client in sync when changing the protocol. Tests use simulated desktop commands and synthetic video, not a live user's screen.

# `sandbox_create`

Create a persistent sandbox and return its handle.

## Parameters

| Name | Type | Required | Default | Description |
|------|------|----------|---------|-------------|
| `image` | string | no | `anaconda` | Container image. One of: `node` (node:22), `python` (python:3.12), `go` (golang:1), `anaconda` (continuumio/anaconda3:latest, default), `browser` (demesne-built; Playwright JS + Chromium/Firefox/WebKit + Node, headless rendering at egress=none, built lazily on first use), `media` (demesne-built; ffmpeg + ImageMagick + libvips + audio tooling for video/audio/image conversion, built lazily on first use), `twine` (demesne-built; Tweego + Twine story formats + Chromium for offline interactive-fiction build/playtest, built lazily on first use), `webgamedev` (demesne-built; warm Phaser + Vite + TypeScript template + Chromium for offline HTML5-game build/playtest, built lazily on first use), `wine` (demesne-built; Wine + MinGW-w64 and native GCC + CMake/Ninja/Make for building Windows programs and running them, built lazily on first use), `wine-vc9` (demesne-built; `wine` plus clang-cl/lld-link + Visual C++ 2008 and Windows SDK 7.0 for 32-bit programs that need the VC9 runtime, built lazily on first use). |
| `egress` | string | no | `package-managers` | Outbound network policy. `package-managers` allows npm, PyPI, and conda registries; `none` denies all egress. |
| `files` | array of strings | no | — | Host file paths to mount read-only into `/in/<basename>`. Each path must be absolute and inside `DEMESNE_ALLOWED_PATHS`. The live MCP input schema's description for this parameter is populated at registration time with the configured `DEMESNE_ALLOWED_PATHS` roots (or a no-host-inputs warning when none are configured). |
| `directories` | array of strings | no | — | Host directory paths to mount read-only into `/in/<basename>`. Each path must be absolute and inside `DEMESNE_ALLOWED_PATHS`. The live MCP input schema's description for this parameter is populated at registration time with the configured `DEMESNE_ALLOWED_PATHS` roots (or a no-host-inputs warning when none are configured). |

## Annotations

| Hint | Value | Rationale |
|------|-------|-----------|
| `readOnlyHint` | `false` | Creates a new sandbox container and host output directory. |
| `destructiveHint` | `false` | Only creates new resources; does not mutate or destroy existing state. |
| `idempotentHint` | `false` | Each call mints a fresh sandbox with a new `sandbox_id`. |
| `openWorldHint` | `true` | With `egress=package-managers` (the default) the sandbox can reach npm/PyPI/conda registries on the open internet. |

## Sample request

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "method": "tools/call",
  "params": {
    "name": "sandbox_create",
    "arguments": {
      "image": "python",
      "egress": "package-managers",
      "files": [],
      "directories": []
    }
  }
}
```

## Sample result

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "result": {
    "content": [
      {
        "type": "text",
        "text": "sandbox_id: b7e23a1f-...\noutput_dir: /var/demesne/out/b7e23a1f-..."
      }
    ],
    "structuredContent": {
      "sandbox_id": "b7e23a1f-...",
      "output_dir": "/var/demesne/out/b7e23a1f-..."
    },
    "isError": false
  }
}
```

The text payload format (from `internal/server/format.go`):

```
sandbox_id: <OpenSandbox UUID>
output_dir: <host path of /out>
```

Returned as `structuredContent` against the declared output schema — see [Structured output](README.md#structured-output) for the cross-tool conventions. Fields for this tool:

| Field | Type |
|-------|------|
| `sandbox_id` | string |
| `output_dir` | string |

Pass `sandbox_id` to `sandbox_exec`, `sandbox_upload`, `sandbox_download`, and `sandbox_destroy`. The sandbox TTL is 48 hours from creation, refreshed by each `sandbox_exec` call. Call `sandbox_destroy` to tear it down explicitly before the TTL expires.

## Errors

| Error | When it occurs |
|-------|----------------|
| `image "<name>" is not in the allowlist (node, python, anaconda, go, browser, media, twine, webgamedev, wine, wine-vc9)` | `image` parameter names an unknown container image. |
| `egress mode "<mode>" is not in the allowlist (none, package-managers, open)` | `egress` parameter is not one of the three valid modes. |
| `mount path must be absolute: <path>` | A path in `files` or `directories` is relative. |
| `mount path <path> is not within DEMESNE_ALLOWED_PATHS` | A path in `files` or `directories` is outside every configured `DEMESNE_ALLOWED_PATHS` entry. |
| `resolve mount path <path>: <OS error>` | Symlink resolution failed for a path in `files` or `directories`. |
| `mount path is empty` | An empty string was passed in `files` or `directories`. |
| `mount basename "<base>" would collide: <p1> and <p2>` | Two input paths share the same basename. |
| `<path> is not a regular file` | A path in `files` is a directory or special file. |
| `<path> is not a directory` | A path in `directories` is a regular file. |
| `DOCKER::SANDBOX_EXECD_DISTRIBUTION_FAILED … passing bulk input to subprocess` | Transient buildah-copier race. Demesne retries up to 3 times; surfaces only if all attempts fail. |
| `VOLUME::HOST_PATH_NOT_ALLOWED` | OpenSandbox server rejected the bind mount because the host path is not in the server's `allowed_host_paths` list. Check `~/.sandbox.toml`. |
| `create sandbox: <error>` | OpenSandbox SDK returned an error during sandbox creation. |

## JSON Schema

See [sandbox_create.schema.json](sandbox_create.schema.json).

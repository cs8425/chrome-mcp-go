# chrome-mcp-go

A pure-Go rewrite of a Chrome DevTools MCP server. It speaks the
[Model Context Protocol](https://modelcontextprotocol.io) (Streamable HTTP +
stdio) and drives a running Chrome via the Chrome DevTools Protocol (CDP) using
a typed client generated from the pinned protocol JSON.

No CGO. Go 1.27+.

## Architecture

```
   +-------------------+   MCP: stdio (pipes)    +----------------------+
   |                   |   or Streamable HTTP    |                      |
   |   MCP client /    |  ---------------------> |    chrome-mcp-go     |
   |      LLM          |   (tools/list,          |      (this repo)     |
   |                   |    tools/call)          |                      |
   +-------------------+                         +-----------+----------+
                                                            |
                                                            | CDP over
                                                            | WebSocket
                                                            v
                                                +-----------+----------+
                                                |  Chrome / Chromium    |
                                                |  --remote-debugging-  |
                                                |       port=9222       |
                                                |   (may run in Docker) |
                                                +-----------------------+
```

## Tools

Grouped into packs that can be enabled/disabled independently (see
[Configuration](#configuration)):

| pack | default | tools |
|---|---|---|
| core | on | `tabs`, `dialog`, `window` |
| browse | on | `pointer`, `input`, `scroll`, `wait`, `read`, `find`, `interact` |
| dev | on | `evaluate`, `console`, `emulate`, `network`, `storage`, `raw_call` |
| files | on | `upload`, `download` |
| perf | off | *(planned: trace / heapsnapshot)* |

## Keyboard input

`interact`'s `key` action (and the `key` step) emits real `Input.dispatchKeyEvent` events. A named key (`Enter`, `Tab`, `Escape`, `ArrowUp`, `F5`, …) uses a fixed key table. A **single character** is looked up in an embedded US-layout table (derived from Puppeteer's `USKeyboardLayout`) and sent with a matching `code`, `key`, `text` and Windows virtual-key code, adding the Shift modifier for capitals and shifted symbols — so `e.code` / `e.keyCode` are correct instead of empty. Characters outside the US layout fall back to a text-only event.

> If `type` (which uses `Input.insertText`) fires no `keydown` on your target, use `key` — it goes through the real key pipeline. A future flag may override the per-character `code` from `navigator.keyboard.getLayoutMap()` for non-US keyboards; the embedded table is the offline / non-secure-context fallback and is always used for `keyCode`.

Each key press is held down before it is released for a **human-like dwell** drawn from a normal distribution centered on **~90 ms (sd ~15 ms)** — clustered around the mean, not spread flat. Physically larger keys are held longer: **Space ~125 ms, Enter/Backspace/Tab ~110 ms**, letters/symbols ~90 ms. This matters because rAF-polling apps — games / emulators such as **EmulatorJS**, which sample button state once per animation frame — never observe an instant `keyDown`+`keyUp` issued back-to-back in the same frame. Pass `hold` (ms) to pin the hold duration for a step (e.g. a charged/directional input), or `hold: 0` for the old instant down+up.

**Press-and-hold (the point of an `interact` tool — games / keyboard control).** `do: "keydown"` fires only a `keyDown`, `do: "keyup"` only a `keyUp`, so you can hold several keys at once and release them independently. Modifier keys are addressable (`Control`/`Shift`/`Alt`/`Meta`, plus `…Left`/`…Right`; aliases `ctrl`/`shift`/`alt`/`cmd`/`super`/`win`).

```jsonc
// W held, then W+A together, then W up while A stays held (diagonal → straight)
{"steps":[
  {"do":"keydown","key":"w"},
  {"do":"wait","ms":400},
  {"do":"keydown","key":"a"},
  {"do":"wait","ms":400},
  {"do":"keyup","key":"w"},
  {"do":"wait","ms":400},
  {"do":"keyup","key":"a"}
]}
```

For a chord that a page detects via **real** modifier events (or a game polling keyCodes), do `keydown control` → `key c` (carry `mods:["ctrl"]` so the `c` event also reports `ctrlKey`) → `keyup control` — the browser does **not** inherit modifier state between synthetic events, so set `mods` on each step that needs it. A plain `key` step is still the convenience down + dwell + up.

### Pointer / click timing

`pointer` (and `interact`'s `click` / `tap`) hold the mouse button down for a human-like **~65 ms** (normal, sd ~15) before releasing — same reasoning as keystrokes. DOM `onclick` fires regardless of timing, but **rAF-polling canvas / WebGL apps and games** that sample pointer-down state once per frame miss an instant `mousePressed`+`mouseReleased` issued in the same frame. Pass `hold` (ms) to override, or `hold: 0` for the old instant down+up. `dblclick` applies the dwell to each press; `hover` is a pure move. `drag` / `swipe` / `pinch` already hold on press and emit interpolated move events, so they are unaffected.

### Text & URLs are UTF-8

Every string argument (`url`, `text`, `selector`, query, grep, …) is **plain UTF-8 and is transmitted verbatim**. Write non-ASCII — CJK, accents, emoji — as literal characters. **Never percent-encode a URL yourself**: pass `https://例え.jp/日本語` directly, not `https://%E4%BE%8B%E3%81%88...`. Hand-built `%XX` / `\u` escaping is almost always miscounted and is a leading cause of 404s — Chrome and these tools handle raw Unicode end to end. The same applies to typed text (`input` and `interact` type): pass Unicode directly.

## Build

```sh
cd chrome-mcp-go
go build ./...
go test ./...
(cd mcptransport && go test ./...)
```

## Run

The server talks to a Chrome that is already running with remote debugging:

```sh
chromium --remote-debugging-port=9222
```

### stdio

```sh
go run ./cmd/chrome-mcp -stdio -cdp 127.0.0.1:9222
```

### Streamable HTTP

```sh
go run ./cmd/chrome-mcp -l 127.0.0.1:8766 -cdp 127.0.0.1:9222
```

Default bind when HTTP is selected is `127.0.0.1:8766`. Bind to localhost unless
you add authentication and understand the exposure (the server applies an
Origin allow-list as a DNS-rebinding defence but has no auth token today).

## Configuration

Settings resolve with this precedence (**lowest → highest**):

```
built-in defaults  <  JSON config file  <  environment (CDPMCP_*)  <  CLI flags
```

The config file is located by `-config <path>`, else `$CDPMCP_CONFIG`, else
`./chrome-mcp.json` if it exists. See [`config.sample.json`](./config.sample.json).

```json
{
  "stdio": false,
  "http": "127.0.0.1:8766",
  "cdp": "127.0.0.1:9222",
  "max_bytes": 0,
  "file_root": "/path/to/workspace",
  "browser_root": "/tmp/Downloads",
  "browser_vroot": "/downloads",
  "tool_prefix": "",
  "stealth": true,
  "stealth_lock": false,
  "packs": { "core": true, "browse": true, "dev": true, "files": true, "perf": false }
}
```

### Flags

| flag | config key | env | default | meaning |
|---|---|---|---|---|
| `-config` | — | `CDPMCP_CONFIG` | `./chrome-mcp.json` | config file path |
| `-stdio` | `stdio` | `CDPMCP_STDIO` | false | serve over stdio instead of HTTP |
| `-l` | `http` | `CDPMCP_HTTP` | `127.0.0.1:8766` | HTTP bind address |
| `-cdp` | `cdp` | `CDPMCP_CDP` | `127.0.0.1:9222` | Chrome remote-debugging host:port |
| `-max-bytes` | `max_bytes` | `CDPMCP_MAX_BYTES` | 0 (built-in) | cap tool-result text bytes |
| `-root` | `file_root` | `CDPMCP_ROOT` | `""` (writes disabled) | jail for all file I/O |
| `-browser-root` | `browser_root` | `CDPMCP_BROWSER_ROOT` | `""` (same FS) | path the browser sees for `browser_vroot` |
| `-browser-vroot` | `browser_vroot` | `CDPMCP_BROWSER_VROOT` | `/` | virtual dir `browser_root` maps to |
| — | `tool_prefix` | `CDPMCP_TOOL_PREFIX` | `""` | prefix added to every tool name |
| `-cdp-call-timeout` | `cdp_call_timeout_seconds` | `CDPMCP_CDP_CALL_TIMEOUT` | 60 | per-CDP-call deadline seconds (0 = off) |
| `-request-timeout` | `request_timeout_seconds` | `CDPMCP_REQUEST_TIMEOUT` | 0 (off) | whole-request deadline seconds; **off by default** so long tools (`evaluate`) can run — rely on `-cdp-call-timeout` + per-tool timeouts |
| `-activate-on-select` | `activate_on_select` | `CDPMCP_ACTIVATE_ON_SELECT` | false | raise window to foreground on `tabs` select/new (startup/reconnect/auto-select never steal focus; `bringToFront` overrides per call) |
| `-stealth` | `stealth` | `CDPMCP_STEALTH` | true | anti-CDP-detection: avoid `Runtime.enable` + inject a stealth init script (see [Anti-detection](#anti-detection-stealth)) |
| `-stealth-lock` | `stealth_lock` | `CDPMCP_STEALTH_LOCK` | false | force `--stealth` for every tab and remove the per-tab stealth toggle (and its tool option/description) entirely |
| — | `packs.*` | `CDPMCP_PACK_{CORE,BROWSE,DEV,FILES,PERF}` | see table | enable/disable a pack |

## Anti-detection (stealth)

A page can detect that it is being driven over CDP even when DevTools is closed:
the strongest signal is calling `Runtime.enable`, which makes V8 start serializing
console/error objects (a page can observe this through an `Error.prototype`
getter). Other tells are `navigator.webdriver === true` and a `HeadlessChrome`
user agent.

**`stealth` is on by default.** In this mode the server:

- never sends `Runtime.enable` (the page-visible tell) — it captures console via
  the `Log` domain instead (`Log.enable` is not observable from the page);
- injects a small init script that only *fixes an actual leak*: it overrides
  `navigator.webdriver` **only when it is currently `true`** (a normal headed
  Chrome is already `false`, so it is left untouched rather than creating a new
  descriptor tell) and fills in `window.chrome` only when missing;
- attaches only to `page` targets (never workers/service workers).

The trade-off: structured `console.log(...)` text needs `Runtime.enable`, so
under stealth the `console` tool shows **Log-domain entries only** (uncaught
errors, network, warnings). Run with `-stealth=false` (or `CDPMCP_STEALTH=0`) to
restore the plain behaviour — full `console.log` capture and no injection.

**Per tab** (no server restart), via the `tabs` tool:

```jsonc
{ "action": "stealth", "stealth": false }                   // full console.log on the current tab
{ "action": "stealth", "targetId": "id", "stealth": true }   // force stealth on one tab
{ "action": "stealth", "targetId": "id" }                    // report its state
{ "action": "stealth", "targetId": "id", "reset": true }     // inherit the server default again
```

A per-tab override wins over `-stealth`; new tabs follow the server default. Turning stealth off re-enables `Runtime` on that tab immediately (console fidelity returns); the `navigator.webdriver` / `window.chrome` init patch only takes effect on the next navigation, and turning stealth back on drops it from future documents.

**Forcing one mode (`-stealth-lock`).** With `--stealth-lock` (or `stealth_lock: true`) the `-stealth` value is law for every tab, per-tab overrides are rejected, and the whole per-tab control is **removed from the tool surface** — the `tabs` tool no longer advertises the `stealth` action or its `stealth`/`reset` arguments, and the stealth wording is stripped from the `tabs` and `console` descriptions. So a locked deployment never shows the model a toggle it cannot use (`--stealth-lock --stealth=true` = always stealth, `--stealth-lock --stealth=false` = always plain).

The robust fix for `navigator.webdriver` is a launch flag, not CDP: start Chrome
with `--disable-blink-features=AutomationControlled`. The injected script is only
a backstop. We deliberately do not attempt user-agent rewriting, canvas/WebGL /
audio/WebRTC/TLS fingerprint work, or running in an isolated world — see
`internal/tools/stealth.go`.

## File sandbox and path model

All file-touching tools (`read` `saveAs`, `upload`, `download`, and the planned
`storage` state) are jailed to `-root`. Paths in tool arguments and results are
**virtual**, always `/`-rooted; the real host path is never shown. `..` escapes
are refused.

Everything the agent touches is confined to the jail. Only the `browser_vroot`
subtree is shared with the browser:

```
  -root  (jail; all file I/O is confined here)
  +--------------------------------------------------------------+
  |  workspace           (host filesystem - agent reads/writes)  |
  |                                                              |
  |     +------------------------------+                         |
  |     | /downloads   = browser_vroot |  <- only this subtree   |
  |     |   visible to the browser     |     is bind-mounted     |
  |     +------------------------------+     into the container   |
  |                                                              |
  |   /shot.png   /probe.txt   ...   (host-only, NOT shared)     |
  +--------------------------------------------------------------+
```

The same file has three names — one per filesystem — kept in sync by the
`-browser-root` / `-browser-vroot` mapping:

```
  VIRTUAL (LLM/tools)     HOST (-root = .../workspace)      CHROME (container)
  -------------------     ----------------------------      ------------------
  /downloads/up.txt  ==   workspace/downloads/up.txt    ==  /tmp/Downloads/up.txt
  /downloads/a/b.pdf ==   workspace/downloads/a/b.pdf   ==  /tmp/Downloads/a/b.pdf
  /shot.png          ==   workspace/shot.png            ==  (not visible)
```

Uploads from outside the shared subtree are refused instead of being handed a
path the container cannot resolve (which would crash the renderer):

```
  upload  /probe.txt
     |
     +-- under browser_vroot (/downloads)?  -->  NO
     |
     +-- REFUSE: "not accessible to the browser (only /downloads is shared)"
```

To configure the mapping when Chrome runs in a container sharing only one
subdirectory:

- `-root` — the host directory that is jailed (this is also where the agent writes).
- `-browser-root` — the path **inside the browser/container** for that shared dir.
- `-browser-vroot` — the **virtual** subdir (under `-root`) that maps to `-browser-root`.

Example (host `…/workspace/downloads` bind-mounted to container `/tmp/Downloads`):

```sh
docker run ... -v "$PWD/workspace/downloads:/tmp/Downloads" chromium --remote-debugging-port=9222

go run ./cmd/chrome-mcp -cdp 127.0.0.1:9222 \
  --root "$PWD/workspace" \
  --browser-root /tmp/Downloads \
  --browser-vroot /downloads
```

Then virtual `/downloads/file.bin` == host `workspace/downloads/file.bin` ==
container `/tmp/Downloads/file.bin`.

## MCP protocol support

The HTTP transport implements the modern per-request-metadata revision
`2026-07-28` (POST-only, `Mcp-Method`/`Mcp-Name`/`MCP-Protocol-Version` headers,
`server/discover`) and falls back to the legacy `initialize` handshake
`2025-11-25`. Responses are `application/json`; there is no SSE server-push,
resources, or prompts (this is a tool-only server).

## Reconnecting after a browser restart

If Chrome is restarted while the server is running, the DevTools WebSocket
connection drops. The server reconnects **lazily**: the next tool call
detects the dead connection, transparently re-dials the endpoint, and
re-adopts a tab — you do not need to restart the server. A call that was
in-flight when the browser went away fails once (`ErrClosed`); the following
call recovers. If Chrome is not back up yet the call returns
`browser unavailable: …` and retries on the next call. (Startup still requires
Chrome to be running: the server dials once at start.)

## Regenerating the CDP client

`internal/cdp/cdp_*_gen.go` is generated from the vendored protocol JSON and
must not be edited by hand. To bump the protocol or after changing the
generator:

```sh
cd chrome-mcp-go
go generate ./...
gofmt -w ./internal/cdp
go build ./... && go test ./...
```

See [`docs/protocol-gen.md`](./docs/protocol-gen.md) for where the protocol JSON
comes from and the full refresh workflow, and
[`internal/cdp/protocol/README.md`](./internal/cdp/protocol/README.md) for the
provenance of the vendored schema.

## License

The original source in this repository is licensed under the
[Apache License 2.0](./LICENSE).

The vendored Chrome DevTools Protocol schema
(`internal/cdp/protocol/*.json`) and the Go code generated from it
(`internal/cdp/cdp_*_gen.go`) derive from Chromium and remain under Chromium's
BSD 3-Clause license — see
[`internal/cdp/protocol/LICENSE`](./internal/cdp/protocol/LICENSE). The two
licenses are compatible.

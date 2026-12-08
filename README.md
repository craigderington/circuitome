# Cartograph

**Living Codebase Cartography** — static multi-language AST analysis fused with live runtime execution telemetry, rendered as an interactive 3D nocturnal circuit city (WebGL2 / Three.js) paired with a Bubbletea terminal cockpit and bidirectional Neovim RPC navigation.

Built as a **single self-contained Go binary** (`./bin/cartograph`) with an embedded Vite/TypeScript/Three.js frontend — zero external databases, zero auth layers, zero telemetry phoning home.

![Cartograph 3D Nocturnal Circuit City Overview](assets/city-overview.png)
*Cartograph dogfooding its own Go + C + TypeScript repository (16 districts, 557 symbols, 743 call/import conduits) with live WebSocket pulse streams, thermal bloom, and 60-second timeline scrubbing.*

---

## Visual Tour

### Call-Graph Inspection & Neovim Jump
Click any monolith (or press `Cmd/Ctrl + K` to fly directly to a symbol) to illuminate its **direct callers in Acid Cyan**, **direct callees in Oxidized Amber**, live GPU Bezier signal comets, and full static + runtime telemetry in the inspector rail.

![Symbol Inspector and Caller/Callee Call Graph](assets/inspector-callgraph.png)

### Real `go test ./...` Live Execution Trace (`GO-TRACE`)
Running `cartograph run --repo . -- go test ./...` executes your Go test suite with automatic CPU pprof + call-graph propagation and replays the captured execution cascade across the 3D AST city — illuminating only the tested Go districts (`AST`, `TELEMETRY`, `TUI`, `SERVER`, `GRAPH`) while untouched C/TypeScript districts remain authentically cold.

![Live Go Test Execution Trace in WebGL2](assets/gotrace-live.png)

### Bubbletea Terminal Cockpit
Stay in the terminal with a Lipgloss cockpit synced over WebSocket to the 3D viewport: fuzzy-filter symbols (`/`), sort by live heat or complexity (`s`), inspect live sparklines and callers/callees, fly the 3D camera (`f`), scrub the 60s ring buffer (`Space`, `[` / `]`), or jump straight to Neovim (`Enter`).

![Cartograph Bubbletea TUI Cockpit](assets/tui-cockpit.png)

---

## Mental Model

| City Element | Codebase Meaning |
| --- | --- |
| **Districts** (Slate PCB platforms) | Packages / Directories packed via deterministic Squarified Treemap (`4.0`-unit street gutters) |
| **Monoliths** (Instanced 3D buildings) | Functions, Methods, Structs/Classes, and Interfaces |
| **Building Height** | `log2(LOC + 1)` scaled by cyclomatic complexity |
| **Building Footprint** | Scaled by structural fan-in / centrality |
| **Conduits** (Bezier & bus traces) | Call graph, import, and interface-implementation edges |
| **Cyan Pulses** (`#00F0FF`) | Active execution current traveling along live call paths |
| **Amber / Orange Bloom** (`#F5A623` → `#FF5E1A`) | Hot-path CPU heat & call frequency |
| **Signal Crimson** (`#FF2E63`) | Runtime errors, panics, and high-allocation spikes |

---

## Architecture

```mermaid
flowchart LR
    Repo["Repository<br/>(Go / C / TS / TSX)"] --> AST["internal/ast<br/>Go stdlib + Tree-sitter<br/>Deterministic Squarified Layout"]
    AST -->|TopologySnapshot| Hub["internal/server<br/>HTTP + WebSocket Hub<br/>fsnotify 150ms Hot Reload"]
    Collectors["internal/telemetry<br/>--demo | go test pprof | OTLP :4318"] -->|RuntimePulseBatch 20Hz| Ring["60s Ring Buffer<br/>(1,200 frames)"]
    Ring --> Hub
    Hub <-->|"/ws + embedded web/dist"| Web["3D WebGL2 Viewport<br/>Three.js InstancedMesh + GLSL"]
    Hub <-->|"/ws?client=tui"| TUI["internal/tui<br/>Bubbletea Cockpit"]
    Hub -->|jump_editor / POST /api/jump| Nvim["Neovim RPC<br/>nvim --server"]
```

---

## Quick Start

### Prerequisites
- Go `1.24+` (CGO enabled for C & TypeScript Tree-sitter parsing; `CGO_ENABLED=0` keeps the Go analyzer 100% functional)
- Node.js `20+` & `npm` (only required at build time; frontend is embedded via `//go:embed`)
- Optional: Neovim (`nvim`) for bidirectional click-to-jump navigation

### Build the Single Binary

```bash
make build
```

This typechecks and bundles `web/dist`, then embeds it into `./bin/cartograph`.

### Launch Modes

```bash
# 1. Interactive server + Bubbletea TUI cockpit with synthetic demo traffic
./bin/cartograph --repo . --demo

# 2. Headless server + 3D WebGL2 viewport only (open http://127.0.0.1:7777)
./bin/cartograph serve --repo . --demo --port 7777

# 3. Real Go test execution trace lighting up the 3D city
./bin/cartograph run --repo . --port 7777 -- go test ./...

# 4. Live OTLP HTTP/JSON trace ingestion (POST http://127.0.0.1:4318/v1/traces)
./bin/cartograph serve --repo . --otlp-addr :4318 --port 7777

# 5. Attach the TUI cockpit to an already-running server
./bin/cartograph tui --port 7777

# 6. Export deterministic topology JSON to stdout
./bin/cartograph analyze . --json
```

---

## Neovim Bidirectional RPC Setup

Start Neovim listening on a Unix socket (or rely on `$NVIM` when running inside a Neovim `:terminal`):

```bash
# Pane 1: Start Neovim with an RPC socket
nvim --listen /tmp/nvim.sock

# Pane 2: Launch Cartograph linked to that Neovim session
./bin/cartograph --repo . --demo --nvim-socket /tmp/nvim.sock
```

Clicking any building in the 3D city (or pressing `Enter` in the TUI) jumps Neovim directly to `<file>:<line>` centered with `zz`. All jump targets are strictly validated against `RepoRoot` to prevent path traversal; if no Neovim socket is active, Cartograph degrades cleanly and logs the jump intent.

---

## Keybindings

### 3D WebGL2 Viewport (`http://127.0.0.1:7777`)

| Input | Action |
| --- | --- |
| **Left-drag / Right-drag / Scroll** | Orbit, pan, and zoom camera |
| **W / A / S / D / Q / E** | Fly camera across the circuit city |
| **Click monolith** | Select symbol, highlight callers (cyan) & callees (amber), and jump Neovim |
| **Cmd/Ctrl + K** | Open fuzzy symbol search palette |
| **Space** | Pause / resume live telemetry stream |
| **1 – 5** / **Shift + 1 – 5** | Recall / save camera bookmarks |
| **P** | Export current WebGL2 viewport frame as PNG |
| **HUD Toggles** | Toggle `CALLS`, `IMPORTS`, `LABELS`, `BLOOM`, and `HOT PATH` isolation |
| **Timeline Scrubber** | Scrub backward through the 60-second ring buffer or snap back to `LIVE` |

### Bubbletea TUI Cockpit

| Key | Action |
| --- | --- |
| **j / k** or **↑ / ↓** | Navigate symbol list |
| **/** | Fuzzy-filter symbols (`Enter` / `Esc` to exit filter) |
| **s** | Toggle sort order (`Live Heat` vs `Complexity`) |
| **f** | Send `focus_node` to fly the 3D viewport camera to the selected monolith |
| **Enter** | Jump Neovim directly to symbol definition |
| **Space** | Pause / resume execution stream |
| **[** / **]** | Scrub 60-second ring buffer backward / forward by 1 second |
| **o** | Open `http://127.0.0.1:7777` in default browser |
| **q** / **Ctrl + C** | Quit cleanly |

---

## HTTP & WebSocket API

- `GET /` — Embedded 3D WebGL2 viewport
- `GET /api/health` — Server status, active collector mode, topology revision, and node/edge counts
- `GET /api/topology` — Latest canonical `TopologySnapshot` (`pkg/graph/schema.go`)
- `GET /api/history?from=<ms>&to=<ms>` — Historical `RuntimePulseBatch` slice from the 60s ring buffer
- `POST /api/jump` — Trigger Neovim RPC jump (`{"nodeId": "..."}` or `{"file": "...", "line": 42}`)
- `GET /ws` — Multiplexed WebSocket streaming `topology`, `pulse`, `control`, and `status` envelopes
- `POST :4318/v1/traces` — OpenTelemetry OTLP/HTTP JSON span ingestion

---

## Development & Verification

```bash
# Run Go unit and race-detector tests
go test -race ./...

# Lint Go + strict TypeScript check
make lint

# Build embedded production binary
make build

# Dogfood self-analysis check
./bin/cartograph analyze . --json | jq '{districts: (.districts|length), nodes: (.nodes|length), edges: (.edges|length)}'
```

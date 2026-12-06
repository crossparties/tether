# ⚓ Tether

**The Local-First Coding Agent, Memory & Safety Substrate**

Tether is a single, zero-CGO Go binary with an embedded Svelte 5 Web UI, interactive TUI, MCP server/client, and enforceable `plan` / `code` / `review` guardrails. It works both as a standalone coding agent and as a local memory/safety layer for external agents (Antigravity CLI, Claude Code, Cursor)—with **zero cloud dependency** and **zero data leaving your machine**.

---

## 💡 Why Tether?

| Without Tether | With Tether |
| :--- | :--- |
| **Amnesiac Sessions**: Context, decisions, and history vanish on restart. | **Persistent Local Memory**: Threads, decisions, and tasks persist in `.tether/session.db` (SQLite WAL) and reload automatically across restarts. |
| **Premature or Unchecked Edits**: Agents mutate files or run risky commands without oversight. | **Guardrails & Approvals**: Enforce `plan`, `code`, and `review` modes, `.tether/ignore` secret/mount rules, per-file `guarded` approvals, and 1-click snapshot `/undo`. |
| **Cloud Memory Risks**: Third-party services upload codebase metadata off-machine. | **100% Local Sovereignty**: Single static binary (`CGO_ENABLED=0`), local SQLite storage, and credentials kept in `~/.config/tether/credentials.json` (`0600`). |
| **Heavy Setup**: Docker containers or multi-runtime stacks just to run a local agent UI. | **Zero-Dependency Runtime**: Embedded Web UI (`tether web`), built-in terminal, and MCP tooling ship inside one binary. |

---

## ⚡ Quick Start

### 1. Install Tether

Requires Go 1.26+:

```bash
go install github.com/crossparties/tether@latest
```

*(Legacy path `go install github.com/crossparties/tether/cmd/tether@latest` also remains supported. Or download a prebuilt binary from [Releases](https://github.com/crossparties/tether/releases).)*

**Build & install from a local clone:**

```bash
# Optional: rebuild embedded Web UI assets if you modified web/src/
cd web && npm ci && npm run build && cd ..

CGO_ENABLED=0 go install .
```

### 2. Initialize in Your Project

Run inside any Git repository:

```bash
tether init
```

Tether detects your tech stack, initializes `.tether/session.db`, `.tether/cache.db`, and `.tether/ignore`, and updates `.gitignore`.

### 3. Configure an AI Provider & Start

```bash
# Option A: Launch the local Web UI (setup, chat, file mounts, diffs, undo, terminal)
tether web

# Option B: Interactive CLI setup + terminal TUI
tether setup
tether
```

### 4. Connect External AI Agents (Optional)

Wire Tether's MCP server and lifecycle hooks into your preferred coding agent:

```bash
# Google Antigravity CLI (agy)
tether install agy

# Anthropic Claude Code
tether install claude
```

Verify your setup at any time:

```bash
tether doctor
```

---

## 🚀 Governance Modes

```bash
# Plan mode: codebase writes blocked (plan artifacts only)
tether mode plan

# Code mode: full implementation unlocked with automatic undo snapshots
tether mode code

# Review mode: strict read-only audit mode
tether mode review
```

---

## 🛠️ CLI Commands

| Command | Description |
| :--- | :--- |
| `tether [prompt]` | Launch interactive TUI or run a prompt directly (`run` / `agent` / `chat` / `tui`) |
| `tether web` | Start the localhost embedded Web UI (`127.0.0.1`, ephemeral port by default) |
| `tether setup` | Configure global API keys, providers, and default model |
| `tether init` | Initialize `.tether/` storage, ignore rules, and `.gitignore` in the current repo |
| `tether mode [plan\|code\|review]` | Inspect or switch active governance mode |
| `tether undo` | Restore workspace files from recorded turn snapshots |
| `tether status` | Display active session ID, mode, tech stack, and pending tasks |
| `tether mcp` | Run Tether MCP server or manage external MCP server configurations |
| `tether hook` | Execute lifecycle hook checks (`PreToolUse`, `PostToolUse`, `PreInvocation`) |
| `tether doctor` | Run environment, database, ignore-rule, and agent wiring diagnostics |
| `tether install [agent]` | Wire Tether into external agent configs (`agy`, `claude`) |
| `tether version` | Display current Tether version |

---

## 🧩 Compatibility

- **Standalone**: Embedded Web UI (`tether web`) & Terminal TUI (`tether`)
- **Google Antigravity CLI (`agy`)**: MCP server + lifecycle hooks
- **Anthropic Claude Code**: MCP server + lifecycle hooks
- **Cursor / VS Code**: MCP server integration
- **Platforms**: Linux, macOS, Windows

---

## 📚 Deep Dive

Interested in how Tether works under the hood (SQLite WAL storage, KV-cache prefix stability, 5-point `.tether/ignore` enforcement, process isolation)?
Check out the [Architecture Specification](docs/architecture.md).

---

## 📄 License

MIT License © [crossparties](https://github.com/crossparties)

# Contributing to Devpeek

Thanks for helping! Devpeek is a Go project with few dependencies.

## Setup

```bash
git clone https://github.com/dineshanjana/devpeek.git && cd devpeek
go test ./... ./middleware/...
go run ./examples/demo          # demo app with a bug (frontend :4173, API :8089)
go run ./cmd/devpeek start --foreground --open http://localhost:4173
```

Use a throwaway data folder while developing so you don't touch your real profile:

```bash
DEVPEEK_HOME=/tmp/devpeek-dev go run ./cmd/devpeek start --foreground --headless --open http://localhost:4173
```

## Layout

| Package | Responsibility |
|---|---|
| `internal/config` | Settings from `~/.devpeek/config.yaml` and defaults |
| `internal/model` | The normalized records: requests, console entries, user actions, screenshots |
| `internal/browser` | Find and launch Chrome/Edge/Brave with a debugging port and profile |
| `internal/cdp` | Minimal CDP client (WebSocket, flat sessions) and the protocol types we use |
| `internal/capture` | Auto-attach to targets, enable domains, console collector, body fetcher, user-action page script, failure screenshots, the Devpeek panel (isolated world, bridge, point mode, component lookup, drawing, Watch me recordings, screen sizes) and the agent's browser control (page snapshot with refs, real mouse and key input, replaying the user's steps) |
| `internal/correlate` | CDP Network events → one `model.Request` per request (pure logic) |
| `internal/store` | Bounded ring buffer, filters, live subscribers |
| `internal/redact` | Secret redaction applied to every output |
| `internal/sourcemap` | Initiator stack → original `file:line` (loopback hosts only) |
| `internal/endpoints` | Conservative URL → endpoint pattern grouping |
| `internal/nextjs` | Next.js server actions and RSC fetches: recognition and the build manifest |
| `internal/api` | Local HTTP API (loopback + token) |
| `internal/client` | API client + `daemon.json` |
| `internal/daemon` | Daemon lifecycle and browser (re)connection |
| `internal/cli` | Cobra commands and terminal output |
| `internal/mcp` | MCP server over stdio: read-only tools, plus the browser tools in panel chats |
| `internal/doctor` | `devpeek doctor`: rules for reliability, performance and security problems |
| `internal/replay` | `curl` and `replay`: rebuild a captured request |
| `internal/snapshot`, `internal/snapdiff`, `internal/textdiff` | Saved snapshots and the before/after `diff` |
| `internal/har` | HAR 1.2 export |
| `internal/backend` | Backend spans and logs: store, request linking, per-request summaries (server/DB time, N+1), log-line parser, OTLP decoder |
| `internal/traffic` | Loads redacted traffic for the generators: the daemon's export, a saved snapshot or a history session |
| `internal/schema` | JSON shape inference (required fields, formats, nullability, maps) with key order kept |
| `internal/apispec` | Captured requests → operations → OpenAPI 3.1 |
| `internal/codegen` | Inferred shapes → TypeScript, Zod and Go types |
| `internal/testgen` | Captured requests → Playwright, Go, `.http` and curl tests |
| `internal/mock` | Mock API server from captured responses |
| `internal/contract` | Contract checks: Go route/handler/struct discovery with `go/ast`, and OpenAPI loading |
| `internal/moment` | Browser moments from the Devpeek panel: in-memory store, screenshot and extra image files, drawing marks drawn into screenshots, recorded step timelines and the agent Markdown |
| `internal/agentrun` | The panel chat: finds Claude Code and Codex, runs them, turns their output into chat events and decides which tool calls need the user's approval (file edits, commands, using the page, restarts) |
| `internal/proc` | Stops a process and all its children (`devpeek run` restarts) |
| `internal/capsule` | Bug capsule format, Markdown issue body and the self-contained HTML viewer |
| `internal/history` | On-disk sessions (gzip JSON Lines): recorder, list, search, retention |
| `internal/agentsetup` | Claude Code hook (status line, settings merge) and the CLAUDE.md/AGENTS.md snippet |
| `middleware/` | Go middleware (**separate module, standard library only**: apps import it without pulling in the CLI's dependencies). `sql.go` is `devpeek.OpenDB`: a `database/sql` driver wrapper that must behave exactly like the driver it wraps (it mirrors database/sql's fallbacks); `go test -run '^$' -bench . ./middleware` measures its overhead |
| `examples/demo` | Demo app (separate module, uses the middleware) |
| `npm/` | npm packages: the `@devpeek/cli` launcher and the script that builds the per-platform binary packages from a release |

The three modules share a `go.work` workspace, so `go run ./examples/demo` works from the repository root. Keep the root `go.mod` free of `replace` directives: they would break `go install github.com/dineshanjana/devpeek/cmd/devpeek@latest`.

## Contract-check fixtures

`internal/contract/testdata/backend` is a small Go backend that is only parsed, never built. It covers `net/http`, chi, gin and gorilla routes, decode helpers, embedded structs and `DisallowUnknownFields`. To support another router or decode pattern, add it there and a case in `internal/contract/contract_test.go`.

## Reproducing capture bugs: replay fixtures

The correlator is pure logic, tested by replaying CDP event streams from `testdata/cdp/*.jsonl` (one `{"sessionId","method","params"}` object per line). To report or fix a capture bug, add a fixture that reproduces it and a test in `internal/correlate/correlator_test.go`. **Redact real tokens and personal data from fixtures.**

## Rules of thumb

* Every new output path must go through the redactor. Add a test that a secret doesn't leak.
* Never make outbound network calls beyond the browser, loopback dev servers and Devpeek's own clients.
* MCP tools stay read-only and bounded (limits on items and body size).
* Represent missing data explicitly (`body.state`, `unavailable`); never as empty.
* The middleware must never block or fail the app's requests, and must do nothing when Devpeek isn't running.
* Add a line to the README when you add a command, flag or MCP tool.
* Run `gofmt`, `go vet ./... ./middleware/... ./examples/demo/...` and `go test ./... ./middleware/...` before opening a PR.

By contributing, you agree that your contributions are licensed under the [MIT License](LICENSE).

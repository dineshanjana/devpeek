# Devpeek

[![CI](https://github.com/dineshanjana/devpeek/actions/workflows/ci.yml/badge.svg)](https://github.com/dineshanjana/devpeek/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/dineshanjana/devpeek/middleware.svg)](https://pkg.go.dev/github.com/dineshanjana/devpeek/middleware)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

**A local flight recorder for browser traffic, searchable by you and your AI agent.**

AI coding agents can read your code, but they can't see your running app. Devpeek records the network traffic of a Chrome window while you use your app, then lets you (or your agent) ask what happened:

```text
$ devpeek errors
ID  TIME      METHOD  STATUS  DUR    TYPE   URL
#7  09:17:45  PATCH   500     141ms  fetch  localhost:8089/api/profile
#8  09:17:45  GET     CORS     10ms  fetch  localhost:8089/api/no-cors  CORS MissingAllowOriginHeader · net::ERR_FAILED

$ devpeek inspect 7
#7  PATCH http://localhost:8089/api/profile
  status     500 Internal Server Error
  sent by    src/components/ProfileForm.tsx:58 (handleSave)
  ...
Request body
  { "display_name": "Sam", "dob": "10-12-1995" }
Response body
  { "error": "invalid date format, expected YYYY-MM-DD" }
```

* **Passive recording.** Use your app normally and every request is kept: across tabs, reloads and navigations.
* **Request → source line.** Each request shows the line of *your* code that sent it, resolved through your dev server's source maps.
* **Built for agents.** An MCP server lets Claude Code, Codex and other MCP clients query traffic, and `expect_request` lets an agent **verify its own fix** against real traffic.
* **Point, don't describe.** Click the Devpeek button in the browser, point at what's wrong and write a note. Your agent gets the screenshot, the component and source line, and the requests and errors behind it.
* **Full stack.** Connect your backend and each request shows the handler, queries and log lines it caused.
* **Traffic → code.** Turn what you clicked through into an OpenAPI spec, TypeScript/Zod/Go types, tests, fixtures and a mock API, and catch frontend/backend contract bugs before they ship.
* **Local and private.** Nothing leaves your machine. Secrets are redacted before anything reaches an agent.

Works with Chromium browsers (Chrome, Edge, Brave) on Windows, macOS and Linux.

---

## Install

Devpeek needs Chrome, Edge, Brave or Chromium.

**With npm** (Node.js 16 or newer):

```bash
npm install -g @devpeek/cli
```

**Prebuilt binaries** for Windows, macOS and Linux (amd64 and arm64) are on the [Releases page](https://github.com/dineshanjana/devpeek/releases). Download the archive for your system and put `devpeek` (or `devpeek.exe`) on your `PATH`.

**With Go** (1.26 or newer):

```bash
go install github.com/dineshanjana/devpeek/cmd/devpeek@latest
```

Check it works with `devpeek --version`.

## Quick start

```bash
# 1. Run your app as usual (any order)
npm run dev            # e.g. http://localhost:3000
go run .               # e.g. http://localhost:8080

# 2. Start Devpeek: it opens a Chrome window it records
devpeek start --open http://localhost:3000

# 3. Use your app in that window, then:
devpeek watch          # live stream
devpeek errors         # failed requests
devpeek inspect 42     # everything about request #42
devpeek endpoints      # API endpoints discovered from traffic
```

Devpeek uses its own browser profile (`~/.devpeek/profile`), so log in to your app once in the Devpeek window and the login is remembered. Devpeek runs **once per computer**: start it from any terminal, and every terminal, editor window and agent uses the same recording.

## Use it from AI agents (MCP)

Register once; the agent starts `devpeek mcp` itself.

**Claude Code** (all projects):

```bash
claude mcp add --scope user devpeek -- devpeek mcp
# or without installing anything first:
claude mcp add --scope user devpeek -- npx -y @devpeek/cli mcp
```

**Codex**: `~/.codex/config.toml`

```toml
[mcp_servers.devpeek]
command = "devpeek"
args = ["mcp"]
```

Then ask your agent: *"Saving my profile fails. Check Devpeek and fix it."*

| Tool | What it returns |
|---|---|
| `list_tabs` | Recorded tabs with title, URL and request count |
| `get_recent_requests` | Request summaries, filterable by method, status, host, type, tab, URL, time; with a connected backend also server and database time, the slowest query and N+1 queries |
| `get_failed_requests` | 4xx/5xx, network, CORS and blocked requests, with the backend's error |
| `get_request_details` | Headers, bodies, timing, redirects, failure, **`sent_by` / `called_from` source locations** and, with a [backend connected](#see-the-backend-too), **`served_by`**, backend errors and log lines |
| `get_api_endpoints` | Endpoint patterns (`GET /api/users/:id`) with calls, errors and latency |
| `get_network_summary` | Totals, failing endpoints and slowest requests for a time window |
| `get_console_errors` | Console errors, uncaught exceptions and browser messages (CORS etc.) |
| `expect_request` | Waits for the next matching request and reports whether its status matched, so the agent can verify its fix |
| `run_doctor` | A prioritised list of problems in the captured traffic (see [`devpeek doctor`](#find-problems-devpeek-doctor)) |
| `diff_snapshots` | What changed since a snapshot you saved before a change: fixed, regressed, new and changed endpoints |
| `get_websocket_events` | WebSocket connections, or the messages of one connection |
| `get_request_trace` | Full-stack timeline of one request: browser → server handler → database queries → log lines |
| `get_backend_logs` | Backend log lines by service, level, time and text, plus the connected services |
| `get_api_spec` | OpenAPI 3.1 for the captured endpoints, or one endpoint (see [Turn traffic into code](#turn-traffic-into-code)) |
| `generate_types` | TypeScript, Zod or Go types for one endpoint's request, response and error bodies |
| `check_contract` | Compares what the frontend actually sent with the Go structs that decode it, or with an OpenAPI file |
| `get_capsule` | A [bug capsule](#share-a-bug-capsules): the user's steps, failed requests, console and backend errors. Live (`last: "2m"`) or from a capsule file |
| `get_moment` | A [browser moment](#ask-your-agent-from-the-browser) the user sent from the Devpeek panel: their note, a screenshot, the element and component they pointed at, what they drew, their recorded steps, related requests and errors, plus any extra screenshots (recording, phone, tablet, desktop) |
| `list_moments` | Moments the user sent, newest first, and whether an agent has read each one |
| `get_user_actions` | What the user did in the page: clicks, form changes (never the typed values), submits, navigations |
| `list_sessions` | Saved [history](#history) sessions |
| `search_history` | Search past sessions by text, method or status; one request in full with `session` + `request_id` |
| `browser_snapshot`, `browser_screenshot` | The page as a list of elements with refs (`[e12]`), or a screenshot. In [panel chats](#the-agent-checks-its-fix-in-your-browser) |
| `browser_click`, `browser_type`, `browser_select`, `browser_press`, `browser_navigate` | Act in the page like a user, after you allow it. In panel chats |
| `browser_replay_actions`, `wait_for_reload` | Repeat the user's last steps and list requests that failed; wait for the dev server to reload the page. In panel chats |
| `browser_screen_sizes` | Screenshots of the page at phone, tablet and desktop width. In panel chats |
| `restart_backend`, `show_result` | Restart a `devpeek run` backend (asks first); show the result card with checks and before/after screenshots. In panel chats |

All tools are bounded (item and body-size limits) and **always redacted**. All are read-only except the `browser_*`, `wait_for_reload`, `restart_backend` and `show_result` tools, which exist only in panel chats (or when you [turn them on](#the-agent-checks-its-fix-in-your-browser) for terminal agents) and act only after you allow it. `get_moment` returns the screenshot of a moment the user chose to send; in panel chats, `browser_screenshot` returns the page the agent is using.

## Commands

| Command | Description |
|---|---|
| `devpeek start [--open URL] [--headless] [--foreground]` | Start the daemon and managed browser (or open a tab if already running) |
| `devpeek start --attach [port] [--all-tabs]` | Record your own debug-enabled Chrome/Edge instead ([details](#record-your-own-browser---attach)) |
| `devpeek stop` · `status` | Stop / show status |
| `devpeek open <url>` | Open a tab (relaunches the browser if you closed it) |
| `devpeek tabs` | Recorded tabs |
| `devpeek watch [filters] [--console]` | Live stream of completed requests |
| `devpeek watch --backend [--queries] [--slow 500ms]` | Live stream with server time, database time, the slowest query, N+1 queries and backend errors ([details](#live-server-and-database-time-devpeek-watch---backend)) |
| `devpeek requests [filters]` | Captured requests |
| `devpeek errors [filters]` | Failed requests only |
| `devpeek search <text>` | Search URLs and captured bodies |
| `devpeek inspect <id> [--body] [--reveal] [--json]` | Full details of one request |
| `devpeek endpoints [--host] [--all-types]` | Discovered API endpoints |
| `devpeek console` | Console errors and exceptions |
| `devpeek tui` | Full-screen live view: requests, errors, endpoints and details |
| `devpeek doctor [--format text\|md\|html\|json] [-o file]` | Problems found in the captured traffic |
| `devpeek curl <id> [--shell bash\|powershell\|cmd]` | The request as a curl command |
| `devpeek replay <id> [--edit] [-X] [-H] [-d] [--url]` | Send a request again (optionally edited) and compare responses |
| `devpeek ws [id] [--follow]` | WebSocket connections and their messages |
| `devpeek snapshot save\|list\|rm <name>` · `devpeek diff <before> [after]` | Save the current traffic, then see what a change fixed or broke |
| `devpeek run [--name svc] -- <command>` | Run your server and record its logs (and its traces, with the middleware or OpenTelemetry) |
| `devpeek logs [--service] [--level] [--since] [-q text] [--follow]` | Backend log lines |
| `devpeek trace <id>` | Full-stack timeline of one request |
| `devpeek spec [--format yaml\|json] [-o file]` | OpenAPI 3.1 spec inferred from the captured API calls |
| `devpeek types [endpoint\|id…] [--lang ts\|zod\|go]` | Types for request, response and error bodies |
| `devpeek test <id…> [--format playwright\|go\|http\|curl] [--errors]` | Runnable tests from captured requests |
| `devpeek fixtures [-o dir]` | Real responses as redacted JSON fixture files |
| `devpeek mock [--port 4010] [--latency] [--fail-rate] [--fail "M /path=503"]` | A local mock API that answers with captured responses |
| `devpeek contract [--go dir] [--spec file] [--strict]` | Check captured requests against Go structs or an OpenAPI spec |
| `devpeek capsule [--last 2m] [--title] [--note] [-o file] [--open] [--md]` | Save the last minutes as a [bug capsule](#share-a-bug-capsules) |
| `devpeek capsule view\|show\|md <file>` | Open a capsule in the browser, print it, or print it as GitHub Markdown |
| `devpeek moment [--note] [--element css] [--no-screenshot]` | Save a [browser moment](#ask-your-agent-from-the-browser) for your agent; `list`, `show [id]`, `screenshot [id] -o file` |
| `devpeek actions [--since] [--tab]` | What you clicked, changed and submitted |
| `devpeek screenshot [--tab] [-o file]` | Save a screenshot of a recorded tab |
| `devpeek history [search\|show\|name\|rm]` | Past sessions saved on disk, when [history](#history) is on |
| `devpeek agent setup claude [--scope] [--dry-run] [--remove]` | Add the [prompt hook](#agents-prompt-hook-and-instructions) to Claude Code |
| `devpeek agent snippet [--write CLAUDE.md]` | Instructions for `CLAUDE.md` / `AGENTS.md` |
| `devpeek agent approvals [allow\|allow-chat\|deny <id>]` | Answer the panel chat's open questions from the terminal |
| `devpeek reset` | Clear captured requests, console entries, user actions, screenshots, moments and backend data |
| `devpeek export --format json\|jsonl\|har [-o file]` | Export (redacted by default). HAR opens in Chrome DevTools, Charles, Fiddler… |
| `devpeek mcp` | MCP server over stdio |
| `devpeek config path\|show` | File locations / effective config |

Generators (`spec`, `types`, `test`, `fixtures`, `mock`, `contract`) also take `--snapshot <name>` or `--session <history session>` to work offline.

Filters: `--method POST,PATCH`, `--status 5xx|404|400-499|failed`, `--host localhost:8080`, `--type fetch,xhr,websocket`, `--tab <id>`, `--url <text>`, `--regex '^/api/v[12]/'`, `--since 5m`, `--until 1m`, `--limit N`, `--json`. Every command supports `--json`, so agents without MCP can use the CLI too.

## Debugging tools

### Find problems: `devpeek doctor`

`doctor` reads everything captured so far and lists what's wrong, most serious first:

```text
Errors
  ✗ PATCH localhost:8089 /api/profile fails [reliability]
    1 of 1 calls failed: 500 ×1. Last error: invalid date format, expected YYYY-MM-DD
Warnings
  ! N+1 pattern: 8 calls to GET localhost:8089 /api/users/:id [performance]
    → Fetch them in one request (a batch endpoint such as ?ids=1,2,3 …)
  ! Slow endpoint GET localhost:8089 /api/stats [performance]
    p95 1.3s … Almost all of it is server time (waiting 1.3s for the first byte).
```

It checks failing endpoints, CORS failures, unreachable hosts, console exceptions, duplicate requests, N+1 patterns, slow endpoints and request waterfalls, oversized or uncompressed responses, secrets in URLs, risky CORS policies, insecure cookies, missing security headers, mixed content and third-party hosts. On a local dev server, checks that only matter in production are reported as notes. `--format md` or `--format html -o report.html` writes a shareable, self-contained report (redacted). Agents use `run_doctor`.

### Try a request again: `curl` and `replay`

```bash
devpeek curl 42                     # copy-paste curl command (secrets stay redacted; --reveal for real values)
devpeek replay 42                   # send it again from the terminal and compare with the original response
devpeek replay 42 -d '{"dob":"1995-12-10"}' --reveal   # try a fix without touching the UI
devpeek replay 42 --edit            # edit method, URL, headers and body in your editor first
```

Replays are sent by Devpeek, not the browser, so they don't appear in the capture. Methods other than GET/HEAD/OPTIONS ask before sending (`--yes` skips the question). Redirects aren't followed.

### Before and after a change: `snapshot` and `diff`

```bash
devpeek snapshot save before        # 1. while the bug happens
# 2. change the code, repeat the same steps in the browser
devpeek diff before                 # 3. what the change fixed, broke or changed
```

```text
  ✓ PATCH localhost:8089 /api/profile  fixed: 500 → 200
      request body:
        -   "dob": "10-12-1995"
        +   "dob": "1995-12-10"
  ✗ GET localhost:8089 /api/no-cors  still failing: CORS MissingAllowOriginHeader
```

Snapshots are saved redacted in `~/.devpeek/snapshots/`. `diff a b` compares two snapshots. Agents use `diff_snapshots`.

### WebSockets

`devpeek ws` lists connections with message counts; `devpeek ws <id>` shows the messages (↑ sent, ↓ received), `--follow` streams new ones, `--grep` filters. Dev-server live-reload sockets (Vite, webpack) are ignored. Agents use `get_websocket_events`.

### Terminal UI: `devpeek tui`

A full-screen live view. Once a backend reports timing, the request list gains SERVER and DB columns (a `!` marks repeated queries). `1` `2` `3` switch between requests, errors and endpoints; `↑` `↓` and `enter` open a request's details; `/` searches; `f` shows only fetch/XHR; `t` switches between browser tabs; `space` pauses; `c` copies the request as curl; `x` clears; `q` quits.

### Record your own browser: `--attach`

By default Devpeek opens its own Chrome window. To record the Chrome or Edge you already use:

1. Turn on remote debugging: open `chrome://inspect/#remote-debugging` (Edge: `edge://inspect/#remote-debugging`) and enable it. Or start the browser with `--remote-debugging-port=9222 --user-data-dir=<a separate folder>`.
2. `devpeek start --attach` finds it automatically (or `devpeek start --attach 9222`). If the browser asks, allow the connection.

To protect the rest of your browsing, Devpeek then **connects only to local development tabs**: `localhost`, `127.0.0.1`, `*.localhost`, `*.test`, `*.local`, private IP addresses, plus tabs that Devpeek opened with `devpeek open` and hosts you list in `browser.local_hosts`. It never connects to other tabs, and it disconnects from a tab as soon as that tab navigates elsewhere (the tab shows as `paused`). A tab that was already open starts recording from the moment Devpeek attaches, so reload it once to capture its page load. `devpeek stop` leaves your browser running. `--all-tabs` records every tab instead.

## See the backend too

The browser shows *what* failed. To see *why*, connect your backend. Devpeek then links each browser request to the server work it caused:

```text
$ devpeek inspect 9
#9  PATCH http://localhost:8089/api/profile
  status     500 Internal Server Error
  sent by    http://localhost:4173/app.js:11 (request)
  served by  examples/demo/main.go:87 (main.main.func6)
  …
Backend
  demo-api   PATCH localhost:8089/api/profile → 500  120ms  [exact match]
  served by  examples/demo/main.go:87 (main.main.func6)
  response   {"error":"invalid date format, expected YYYY-MM-DD"}
  logs
    14:05:30.896 ERROR demo-api  UpdateProfile: invalid date format  dob=10-12-1995 expected=YYYY-MM-DD

$ devpeek trace 13
    +0ms ██████████████████████████████ browser     24ms  GET localhost:8089/api/export
    +8ms           ████████████         server       4ms    GET localhost:8089/api/export → 500
                                          panic: runtime error: index out of range [0] with length 0
    +8ms           ████████████         db           4ms      SELECT * FROM exports WHERE user_id = $1
```

### Live server and database time: `devpeek watch --backend`

Watch every request with the time spent in your server and its database, as you click through the app:

```text
$ devpeek watch --backend
Watching · backend: api (middleware) · Ctrl+C to stop
TIME      ID     METHOD STATUS   TOTAL  SERVER  DB            URL
10:02:31  #42    GET    200      1.42s   1.40s  1.05s · 3q    localhost:8080/api/transactions
          └─ slowest    980ms  SELECT id, amount, category FROM transactions WHERE org_id = $1
10:02:32  #43    PATCH  500      141ms   120ms  8ms · 1q      localhost:8080/api/profile
          └─ error     db: invalid input syntax for type date: "10-12-1995"   handlers.go:112 (main.updateProfile)
10:02:34  #45    GET    200      310ms   290ms  210ms · 25q   localhost:8080/api/categories
          └─ N+1       ×25 SELECT * FROM categories WHERE id = $1   210ms
10:02:36  #46    POST   200       95ms       —  —             localhost:8080/api/upload
^C
48 requests · 2 failed · backend linked: 41
Slowest server:  GET /api/transactions              1.40s (DB 1.05s)
Most DB time:    GET /api/transactions              3 queries · 1.05s
N+1:             GET /api/categories                ×25 same query
```

**TOTAL** is what the browser saw, **SERVER** the time inside your backend, **DB** the summed query time and number of queries. A line underneath appears only when it matters: the slowest query when it takes a large share of the time, a query repeated 5+ times (N+1), or the backend error. `—` means the backend reported nothing for that request. Colours: green under 200 ms, yellow under 1 s, red above.

| Option | |
|---|---|
| `--queries` | List every query and code section under each request (repeats collapsed to `×12`) |
| `--slow 500ms` | Only requests that took at least this long |
| `--wait 1s` | How long a line may wait for its backend data (the middleware sends every 0.2 s) |
| `--json` | One JSON object per request, with a `backend` field |

Scripts, styles and images are left out by default (they never reach your backend); `-t` and the other filters work as in `devpeek requests`. Server and database time need the Go middleware or OpenTelemetry; with only `devpeek run` you still see backend errors from the logs.

### Connecting a backend

There are three ways to connect a backend. Use any of them, or combine them.

#### 1. Any language: `devpeek run`

Start your server through Devpeek. Its output still appears in your terminal unchanged; Devpeek also records it:

```bash
devpeek run -- go run ./cmd/api
devpeek run --name web -- npm run dev
devpeek run -- python manage.py runserver
```

Devpeek reads JSON, logfmt and plain-text log lines (including access logs) and keeps panics and stack traces together as one entry. Errors and warnings written while a browser request was in flight show up in that request's `inspect`; access-log lines (`GET /api/users 200`) link to the matching request. See them all with `devpeek logs`.

`devpeek run` also sets `OTEL_EXPORTER_OTLP_ENDPOINT` and `OTEL_SERVICE_NAME` (only if you haven't set them), so an app that already uses OpenTelemetry sends its traces to Devpeek with no other change. It also shortens OpenTelemetry's batching delay to 0.2 s, so spans show up live instead of every 5 seconds.

#### 2. Go: the middleware

Two lines give server time and database time for every request:

```go
import devpeek "github.com/dineshanjana/devpeek/middleware"

db, err := devpeek.OpenDB("pgx", os.Getenv("DATABASE_URL")) // instead of sql.Open
// …
http.ListenAndServe(":8089", devpeek.Handler(mux))
```

`devpeek.OpenDB` returns a normal `*sql.DB` on the same driver (pgx, lib/pq, MySQL, SQLite…), so sqlx, sqlc, GORM, bun and ent work on top of it unchanged. Each query made with the request's context (`db.QueryContext(r.Context(), …)`, `gorm.WithContext(r.Context())`) is reported with its SQL, duration, error and the line of your code that ran it; its time runs until the rows are closed. Queries without a request context run normally and aren't recorded. If you open the database from a connector, use `devpeek.OpenDBConnector(connector)`.

The middleware reports each request's route, **the handler's file and line**, status, error response body and **panics with their stack**. It adds an `X-Devpeek-Span` response header, which gives Devpeek an *exact* link between the browser request and the server request. It uses only the standard library (Go 1.23+), never blocks or fails your requests, and does nothing when Devpeek isn't running. Set `DEVPEEK_DISABLE=1` to turn it off, for example in production.

Optional extras:

```go
// log lines tagged with the request they belong to
slog.SetDefault(slog.New(devpeek.SlogHandler(slog.NewTextHandler(os.Stderr, nil))))

// time a section of your own code, or a query made outside database/sql (pgxpool…)
sp := devpeek.StartSpan(ctx, devpeek.KindInternal, "build report")
defer sp.End(err)

// outgoing HTTP calls
client := &http.Client{Transport: devpeek.Transport(http.DefaultTransport)}
```

**Overhead.** Devpeek reads the clock before and after each query and sends the result in the background; your query never waits for Devpeek. Measured against a driver that answers instantly (so the share is as large as it can get), `OpenDB` adds about 1 µs to a query and 0.6 µs to an exec; finding the calling line costs about 2 µs more, at most once a second for each distinct SQL statement. Queries outside a request cost nothing measurable. Run `go test -run '^$' -bench . ./middleware` to measure it on your machine.

#### 3. OpenTelemetry (any language)

Devpeek runs an OTLP/HTTP receiver on `http://127.0.0.1:4318` (JSON and protobuf, traces and logs). Point your exporter at it:

```bash
OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318 OTEL_SERVICE_NAME=api  your-server
```

Server spans with `http.request.method`, `url.path`/`http.route` and `code.filepath`/`code.lineno` give "served by"; database spans (`db.system`, `db.query.text`) show up as queries; exception events give the error and stack.

### How requests are linked

| Match | Meaning |
|---|---|
| `exact` | Proven: the `X-Devpeek-Span` response header, or the same trace ID |
| `matched` | Same method, host and path, at the same time |
| `during` | Other backend work that ran while the browser request was in flight, such as the Go API calls made by a **Next.js server action** or BFF route. Likely related, not proven |

Log lines are linked by span or trace ID when the backend tags them (the middleware's `SlogHandler`, OpenTelemetry). Otherwise Devpeek uses access-log lines and errors written during the request.

Devpeek doesn't add trace headers to your browser's requests, because a new header on a cross-origin request triggers CORS preflights your API may not allow.

## Turn traffic into code

The traffic you just clicked through is a precise description of your API. Devpeek turns it into specs, types, tests and mocks. Everything is generated from the **redacted** capture on your machine, and works offline from a saved snapshot (`--snapshot <name>`).

```bash
devpeek spec -o openapi.yaml                    # OpenAPI 3.1: paths, params, bodies, statuses, auth, examples
devpeek types --lang ts -o src/api/types.ts     # or --lang zod, --lang go --package client
devpeek types "PATCH /api/profile" --lang zod   # one endpoint (or a request ID)
devpeek test 42                                 # Playwright API test (--format go|http|curl)
devpeek test --errors --format go -o api_test.go   # one regression test per failed call
devpeek fixtures -o testdata/fixtures           # real responses + index.json
devpeek mock --latency 300ms --fail "GET /api/stats=503"   # keep working while the backend is down
devpeek contract --go ./backend                 # what the frontend sends vs the Go structs
```

**What the inference does.** A field is required when every captured call had it. Formats (`date`, `date-time`, `email`, `uuid`, `uri`) are kept only when every value matched. `null` makes a field nullable, integers widen to numbers when decimals appear, and objects keyed by IDs become maps. Path parameters get names from the segment before them (`/users/{userId}`). Framework calls (Next.js server actions, RSC fetches, CORS preflights) are left out. Everything describes **only what was seen**, so review a spec before you publish it.

**Tests from failures.** A request that failed when it was captured becomes a test that expects success, so it fails until the bug is fixed and then guards against regressions. Redacted secrets become environment variables (`AUTHORIZATION`), never literals; `--reveal` puts the real values in (don't commit the result). Shape checks use the other captured successful calls to the same endpoint.

**The mock** serves the newest successful response per endpoint (exact path and query first, GraphQL by `operationName`), answers CORS preflights, and adds `X-Devpeek-Mock: request #id` to every response. Point your frontend at `http://localhost:4010`. It listens on `127.0.0.1` only and serves redacted data unless you pass `--reveal`.

**Contract checks** catch the bugs that are silent in Go:

```text
✗ POST /api/invites  main.createInvite (main.go:158) → Go InviteRequest (main.go:151)
  error   team_id  The frontend sends a string, but Go expects integer, so decoding fails.
          got "7" · expected integer · main.go:154 · #12
  error   sendEmail  The frontend sends "sendEmail", but Go expects "send_email": the value is silently dropped.
          got true · fix: send_email (Go field SendEmail) · main.go:151 · #12
```

Devpeek reads your Go source (no build needed) and finds routes for `net/http` (Go 1.22 patterns), chi, gin, echo, fiber and gorilla/mux, then the struct each handler decodes into (`json.NewDecoder(r.Body).Decode`, `json.Unmarshal`, `ShouldBindJSON`, `Bind`, `BodyParser`, and helpers that receive the request). It follows `encoding/json` rules: case-insensitive keys, unknown fields dropped (or rejected with `DisallowUnknownFields`), `,string`, embedded structs, pointers, `time.Time`, and `binding`/`validate` `required` tags. With a [connected backend](#see-the-backend-too), the "served by" location picks the exact handler. `--spec openapi.yaml` checks requests and responses against a spec instead, including undocumented endpoints and status codes. `--strict` exits with status 1 on errors, for CI.

## Share a bug: capsules

A bug report usually loses what matters: what was clicked, which call failed, what the server said. `devpeek capsule` saves the last minutes as one **redacted** file:

```bash
devpeek capsule --title "Saving profile fails" --note "Happens after changing the date"
```

```text
Saving profile fails 19:43:17 – 19:45:17
  32 requests · 4 failed · 8 console errors · 6 backend errors · 7 actions · 2 screenshots
  ✗ #8 PATCH /api/profile → 500 after clicked button "Save profile"
  ✗ #30 POST /api/invites → 400 after clicked button "Invite teammate"
```

A capsule holds the steps you took (clicks, form changes, submits, navigations), every API call with its bodies and the source line that sent it, console errors, connected backend logs and traces, screenshots and the browser version, merged into one timeline.

* `devpeek capsule view <file>` opens a self-contained viewer (no network access; the page's content security policy blocks it).
* `devpeek capsule md <file>` prints a GitHub-ready issue body: steps to reproduce, what failed and the errors. Attach the `.json` for the details.
* An agent reads it with `get_capsule` (or `devpeek capsule show <file> --json`).

**What's recorded about your clicks.** Devpeek describes what you clicked or changed (`changed date field "Date of birth" (typed 10 characters)`), never what you typed. A select records the chosen option and a checkbox its state. Turn it off with `capture.actions: false`.

**Screenshots** are taken when a request fails or the page throws, at most one every 5 seconds per tab, and kept in memory (the newest 8). `--no-screenshots` leaves them out of a capsule, and `capture.screenshots: false` turns them off. Screenshots show the page as it was, so **look at them before you share a capsule**: redaction can't hide text in an image. Agents get only their descriptions, never the images. The exception is a [browser moment](#ask-your-agent-from-the-browser): its screenshot is sent to your agent because you chose to send it.

## Ask your agent from the browser

The Chrome window Devpeek opens has a small **Ask Devpeek** button at the bottom of the page. When something looks wrong, you show your agent instead of describing it:

1. Click the button. A panel opens on the right; a red badge on the button counts failed requests and page errors (hover it to see them).
2. Click **Point**, then click the thing that's wrong (a total, a button, an empty list). Chrome highlights it and Devpeek finds the component and source line that rendered it. Or [draw on the page, or record your steps](#draw-record-your-steps-or-check-every-screen-size).
3. Write what's wrong and click **Send** (or Ctrl+Enter).

Devpeek saves a **moment**: your note, a screenshot, the element (React, Vue or Svelte component, `file:line`, props, parent components), the requests that fed it, failed requests with their server and database time, console errors and your last clicks. Before you send, the panel lists everything that will be attached, and you can leave any of it out.

Where it goes:

* **Chat here:** your agent answers in the panel (see [below](#chat-with-your-agent-in-the-panel)). This is the default when Claude Code or Codex is installed.
* **My terminal agent:** the moment waits for your agent. With the [prompt hook](#agents-prompt-hook-and-instructions), your next prompt in Claude Code tells the agent about it; any MCP agent can call `get_moment`. The panel also gives you a prompt to copy.
* **Bug report:** a [capsule](#share-a-bug-capsules) is written to `~/.devpeek/capsules`, and the panel shows a GitHub-ready Markdown summary.

```text
[Devpeek] The user sent browser moment m_f33599c5 from the Devpeek panel and wrote: "The total is wrong."
They pointed at <span> rendered by src/components/TotalCard.tsx:42. Call the devpeek MCP tool get_moment …
```

From the terminal:

```bash
devpeek moment --note "The total is wrong" --element ".total-value"   # same moment, without the panel
devpeek moment list                   # newest first, with what happened to each
devpeek moment show [id]              # the Markdown an agent sees (default: the latest)
devpeek moment screenshot [id] -o shot.jpg
```

**What's in the screenshot:** the Devpeek panel is hidden, password, card-number and one-time-code fields are covered (add `data-devpeek-mask` to any element to cover it too), and the element you pointed at is outlined. Other text on the page is shown as it is, and **screenshots go to your agent's AI provider**. So the first time, the panel leaves the screenshot out until you add it (`agent.screenshots: ask`); set `always` or `never` to change that.

**The page can't reach the panel.** The panel runs in a separate, isolated script context that only Devpeek can talk to, inside a closed shadow root, so the app's own scripts can't read it, click it or send messages to your agent through it. Clicks and typing in the panel aren't recorded as user actions. The panel is only added to the browser Devpeek launched, never to your own browser with `--attach`; `agent.panel: false` turns it off, and Ctrl+Shift+. hides the button.

Moments are kept in memory (the newest 50) and their screenshots in `~/.devpeek/moments`, which is emptied when Devpeek starts.

### Draw, record your steps, or check every screen size

Sometimes pointing at one element isn't enough. The panel has three more ways to show the problem:

* **Draw.** Click **Draw** and mark up the page itself: **Arrow**, **Box** or **Pen**, numbered in the order you draw them (Ctrl+Z undoes, Esc cancels). Click **Done** and your marks are drawn into the screenshot, and the agent also gets a list of them with the element under each one: `1 · arrow pointing at <button#save> "Save profile" in ProfileForm src/ProfileForm.tsx:58`. Your note can then say "1 should save, 2 should go away".
* **Watch me.** Click **Watch me** and use your app as usual. A bar at the top counts your steps; **Note** adds a line in your own words at that moment ("this should show 3 items"). Devpeek takes a screenshot after each burst of steps. Click **Done** and the agent gets a timeline: each click and page change, the requests and console errors that happened in between, your notes and the screenshots, all timed from the start. The recording keeps going when the page reloads. Limits: 10 minutes, 20 notes, 12 screenshots.
* **Screen sizes.** For layout bugs, add **Phone, tablet and desktop screenshots**. Devpeek briefly resizes the page to 390, 820 and 1280 pixels wide, takes a screenshot at each width and puts it back.

```text
## Recording: what the user did, step by step (0:06)
1. [0:02] clicked field "Date of birth"
2. [0:03] changed field "Date of birth" (typed 10 characters)
3. [0:03] clicked button "Save profile"
   - [0:03] request #3 PATCH /api/profile → 501 in 6ms ✗ failed
   - [0:03] console error `Saving profile failed: 501`
   - [0:05] user note: "Saving should work with this date"
```

**Fix with agent.** When requests fail or the page logs errors, a red **Fix with agent** button appears next to Ask Devpeek. One click sends the failures and errors to your agent, asking it to find the cause, fix it and check the fix. With chat turned off, it fills in the message for your terminal agent instead, so you can add to it before sending.

`get_moment` returns the extra images after the main screenshot, each with a label (`Recording at 0:03`, `Phone (390×844)`). In a panel chat, the agent can also take the three screen sizes itself with `browser_screen_sizes`, for example to check a CSS fix at every width.

### Chat with your agent in the panel

With **Chat here**, Devpeek runs the Claude Code or Codex you already have installed, with your own login, and the answer streams into the panel. Devpeek holds no API keys and adds no AI of its own.

* **The folder.** The agent works in your project folder, shown at the bottom of the panel. It's the folder you ran `devpeek start` in, unless you set one per site in the config (`agent.projects`) or click **change**.
* **Context.** The first message carries the moment: your note, the element, the screenshot, failed requests, server and database time, console errors. The agent can call Devpeek's MCP tools for more, and reads your project's `CLAUDE.md` or `AGENTS.md` as usual.
* **Keep going.** Enter sends, Shift+Enter adds a line. **Point** and **Screenshot** attach a new element or screenshot to the next message. Follow-ups continue the same agent session. The chat stays when the page reloads (for example after your dev server rebuilds) and is gone when Devpeek stops. **New chat** starts over.
* **Stop** ends the agent's reply at once.
* **Two agents installed?** Pick one in the panel; `agent.default` sets which one comes first.

**Claude Code asks before it changes anything.** When it wants to edit a file, the panel shows the diff with **Allow**, **Allow edits for this chat** and **Deny**; commands and other tools get the same card. Reading files and Devpeek's own tools need no approval. Edits outside the project folder are always denied, and a question nobody answers is denied after 10 minutes. Your Claude Code permission rules still apply on top: a `deny` rule in your settings blocks the action even if you click Allow. If the page is reloaded while a question is open, the panel opens again by itself.

You can also answer from the terminal:

```bash
devpeek agent approvals                  # open questions, with their diffs
devpeek agent approvals allow <id>       # or allow-chat, deny
```

**Codex can't ask before each change** when Devpeek runs it, so the first message of a Codex chat asks once: **Allow edits** lets it change files in the project folder for the rest of the chat (its sandbox, with no network for its commands), **Read only** lets it look and explain without changing anything.

### The agent checks its fix in your browser

In a panel chat, the agent can use the page itself: repeat what you did, fix the code, wait for the page to reload, do it again and show you whether it works now.

```text
you:    Saving my profile fails. Fix it and check it works.
agent:  repeats your last steps          → PATCH /api/profile → 500
        edits static/app.js              (you approve the diff)
        restarts the backend             (you approve; needs devpeek run)
        reloads, repeats the steps       → PATCH /api/profile → 200, "Profile saved."
        ✓ Verified · Changed: static/app.js · Before | After
```

* **What it can do:** read the page as a list of elements (`browser_snapshot`), take a screenshot, click, type, pick options, press keys, open or reload pages of your app, **repeat your last steps** (`browser_replay_actions`), wait until your dev server reloads the page after an edit (`wait_for_reload`), restart a backend you run with [`devpeek run`](#1-any-language-devpeek-run) (`restart_backend`), and finish with a **result card** (`show_result`): what it checked, ✓ or ✗ for each, the files it changed and screenshots from before and after. Clicks and key presses are real browser input, so your app reacts as it does for you.
* **It asks first.** The first time a chat wants to use the page, the panel shows what it wants to do (for a replay, the exact steps) with **Allow**, **Allow browser use for this chat** and **Deny**. A restart is asked like a command. `agent.browser.control: allow` skips the question; `off` turns browser use off.
* **You can see it and stop it.** While the agent acts, an amber bar across the top says "Claude Code is using this tab" with a **Stop** button, and a ring marks where it clicks. If you click or type in the tab yourself, the agent's next action waits for you.
* **It stays on your app.** The agent can only act on the site the chat started on (plus any you list in `agent.browser.origins`). It can't open other sites or `file:` URLs, and if a link takes the tab elsewhere, its actions are refused until it goes back.
* **Your steps, not its own.** `devpeek actions` marks the agent's clicks `[agent]`, and a replay repeats only yours. Typed text is never recorded, so a replay skips field edits: the fields keep what they hold now.
* **A limited number of tries.** The agent is told to check its fix and try again at most `agent.verify_rounds` times (default 3) before reporting what it found.
* **Restarts need `devpeek run`.** Devpeek stops the backend's whole process tree and runs the same command again, in the same terminal. A backend you started another way can't be restarted from the panel; the agent asks you instead.

Agents in your terminal don't get these tools by default: there is no panel there to ask you. `agent.browser.terminal_agents: true` together with `control: allow` gives them the same tools.

## Agents: prompt hook and instructions

```bash
devpeek agent setup claude          # this project only (.claude/settings.local.json); --scope project|user
devpeek agent snippet --write CLAUDE.md   # or AGENTS.md for Codex and others
```

The **Claude Code hook** runs before each prompt you send. When something failed since your last prompt, it adds one line of context, for example:

```text
[Devpeek] Browser runtime in the last 4m: 1 failed request: #8 PATCH /api/profile → 500; 2 console errors …
```

so the agent knows what broke before you explain it. It also tells the agent about [browser moments](#ask-your-agent-from-the-browser) you sent from the Devpeek panel, once each. It says nothing when Devpeek isn't running or nothing new failed, gives up after 2 seconds, ignores your prompt (Claude Code passes it in, but the hook never stores or sends it), and only adds a summary (the agent uses the MCP tools for details). `--dry-run` shows the change first, a `.bak` copy of the settings file is kept, and `--remove` takes it out again.

The **snippet** tells agents when to use Devpeek (failed requests first, `sent_by` and `served_by` to find code, `expect_request` to verify). `--write` adds or updates a marked section and leaves the rest of the file alone.

## History

Captured traffic is in memory and gone after `devpeek stop`. Turn history on to keep each run on disk:

```yaml
history:
  enabled: true
  max_days: 14     # delete older sessions
  max_mb: 500      # then the oldest, until under this
```

```bash
devpeek history                          # sessions: requests, errors, hosts
devpeek history search "invalid date"    # URLs and bodies across sessions (-m, -s, --since 7d)
devpeek history show last --errors       # or --id 8 for one request in full
devpeek history name "checkout bug"      # name the current session
devpeek spec --session "checkout bug"    # generators work on past sessions too
```

Each run of the daemon is one session: a compressed JSON Lines file in `~/.devpeek/history`. Requests, console entries and user actions are **redacted before they're written**, with bodies capped at 64 KB. Successful scripts, stylesheets, images and fonts are skipped unless `static: true`. `--reveal` doesn't work on history: the secrets were never saved.

## Your own rules

Extend redaction and `doctor` in `config.yaml`:

```yaml
redaction:
  patterns:                     # Go regular expressions, redacted everywhere
    - name: customer-id
      regex: 'CUS-[0-9]{8}'
doctor:
  rules:
    - name: Payments must be fast
      url: /api/payments/*      # substring, glob, or /regex/
      method: POST
      slower_ms: 800            # also: status (5xx, 400-499, failed), larger_kb, missing_header
      severity: error           # error, warning (default), info
      message: Checkout times out above 1s on mobile.
      fix: Check the payment provider call in payments.go.
```

A pattern that can't be compiled stops the daemon with an error, so secrets are never silently left in. A broken doctor rule is reported as a note.

## How it works

```text
Chrome (managed) ──CDP over WebSocket, 127.0.0.1──► devpeek daemon ──► local API (127.0.0.1, token)
                                                     │                    ├─ devpeek CLI
  connector → correlator → body fetcher → store      │                    └─ devpeek mcp ─► your agent
  (ring buffer) → redactor → API                     │
```

* Devpeek launches Chrome with remote debugging on a random loopback port and its own profile, attaches to every tab, iframe and worker, and listens to the same DevTools Protocol events as the Network tab.
* A **correlator** merges each request's events (including redirects, CORS failures and real sent headers) into one record.
* Response bodies of fetch/XHR/document requests are saved **as soon as they finish**, because Chrome discards them later.
* Records live in a **bounded in-memory ring buffer** (default 5,000 requests / 200 MB). Nothing is written to disk unless you export, save a snapshot or capsule, or turn on [history](#history), and all of those are redacted.

### Next.js apps

* **Server actions** are labelled `action` and named after their function. Devpeek reads the app's own build manifest (`.next/server/server-reference-manifest.json`) to show the function and where your code calls it:

  ```text
  #27  POST  200  action  localhost:3000/onboarding?step=account…  → createAccountStep()

  action     createAccountStep (…/src/features/onboarding/actions.ts:76)
  used in    …/src/features/onboarding/StepForms.tsx:63
  ```

  `inspect` shows the submitted form fields, and `--type action` lists only actions. Agents can wait for a fix with `expect_request` and `url: "action:createAccountStep"`.
* **Router fetches** (React Server Components payloads, `?_rsc=`) are labelled `rsc` and kept out of `endpoints`, because they're page navigations, not API calls.
* Start Devpeek in the app's folder or any folder above it (for example the folder holding both `frontend/` and `backend/`), so it can find the manifest. Devpeek also finds it from the project's resolved source maps.
* Calls that the Next.js server makes to your backend happen outside the browser. Run the backend with `devpeek run` (or the middleware) and they appear in the action's `inspect` and `trace` as `during` spans, with the backend's errors and logs.

## Privacy and security

* **Local only.** Devpeek talks only to the browser it launched (or the one you attached it to) and to clients on `127.0.0.1`. No telemetry, no update checks. `replay` is the one command that sends a request, and only when you run it.
* **Your own browser stays private.** With `--attach`, Devpeek connects only to local development tabs (see [above](#record-your-own-browser---attach)) and only to browsers on this computer.
* **Source maps are fetched from loopback hosts only** (your dev server), never from third-party domains.
* **Redaction on every output.** `Authorization`, `Cookie`, `Set-Cookie`, API-key headers, sensitive JSON/form fields (`password`, `token`, …), sensitive query parameters, JWTs and common API-key formats are redacted. Redaction keeps the useful clues, for example `Bearer ‹redacted JWT · aud api · exp 2026-12-10T09:00:00Z · EXPIRED›`, and every result lists which fields were hidden.
* **MCP is always redacted.** `--reveal` exists only in the local CLI.
* **Generators use redacted traffic.** `spec`, `types`, `test`, `fixtures` and `mock` read the same redacted export as `devpeek export`; secrets in generated tests become environment variables. The mock listens on `127.0.0.1` only.
* **Backend data is redacted too:** log lines (`password=…`, `token: …`, JWTs, API keys), span attributes, error bodies and SQL text go through the same redaction.
* **The OpenTelemetry receiver** listens on `127.0.0.1` only, checks the Host header and refuses browser requests. It needs no token, so any local process can send it data, just like any local process can write to your terminal. It only accepts data; it never returns captured traffic.
* **The API is locked down:** loopback only, random token in a user-only file (`~/.devpeek/daemon.json`), Host-header check (DNS rebinding) and rejection of browser-originated requests (CSRF).
* **Capsules, history and screenshots.** Capsules and history files contain redacted data and are saved with user-only permissions. Screenshots can't be redacted; check them before sharing a capsule, or use `--no-screenshots`. The MCP tools never return an unredacted capsule (`--reveal`) or a capsule's screenshots.
* **The Devpeek panel** runs in an isolated script context the page can't reach, and its screenshots hide the panel and cover password, card-number and one-time-code fields. A moment's screenshot goes to your agent only when you include it. With screenshots off (`agent.screenshots: never`), drawings and recordings keep their text but send no images, and screen sizes aren't taken. A recording's steps never include what you typed, only how many characters; your notes go through redaction like everything else.
* **The panel chat** runs your installed Claude Code or Codex as you, on this computer, in your project folder. What you send, including the screenshot, goes to that agent's AI provider, as it would from your terminal. Claude Code's edits, commands and other tools wait for your approval in the panel; Codex gets the sandbox you choose. The chat's settings files live in `~/.devpeek/agent` with user-only permissions and are deleted when Devpeek starts.
* **The agent using the page** acts only in the tab of its chat, only on your app's site, and only after you allow it (unless you set `agent.browser.control: allow`). Its view of the page never includes password values or the Devpeek panel, and it goes through the same redaction as everything else. While Devpeek hides the panel for a screenshot, clicks meant for the panel are caught instead of reaching your page.
* **The prompt hook** only asks the local daemon for a summary. It discards the prompt text Claude Code passes to it and never stores or sends it.
* **Be aware:** anything an agent reads through MCP becomes part of that agent's conversation and is sent to its model provider, unless you use a local model. Review redaction settings before debugging apps with real personal data.
* **Untrusted content:** captured bodies come from websites and APIs. Results are marked `untrusted_content` so agents treat them as data, not instructions.
* Chrome's debugging port is bound to `127.0.0.1`, but any local process can control a browser that has it enabled. That's why Devpeek uses a separate profile.

See [SECURITY.md](SECURITY.md) to report a vulnerability.

## Configuration

Optional: `~/.devpeek/config.yaml` (Windows: `%USERPROFILE%\.devpeek\config.yaml`).

```yaml
browser:
  path: auto              # or a full path to chrome.exe / msedge.exe
  headless: false
  local_hosts: ["*.dev.mycompany.com"]  # with --attach: also record these hosts
api:
  port: 7331              # falls back to a free port if taken
capture:
  max_requests: 5000
  max_memory_mb: 200
  max_body_kb: 1024
  body_types: [fetch, xhr, document]
  ignore_urls: ["*/@vite/*", "*hot-update*", "*/favicon.ico"]
redaction:                # these EXTEND the built-in lists
  headers: [x-my-secret]
  json_fields: [national_id]
  query_params: [session]
mcp:
  max_items: 50
  max_body_chars: 4000
source_maps:
  roots: ["C:/projects/myapp/frontend"]   # the folder you ran `devpeek start` in is added automatically
agent:
  panel: true             # the Devpeek button in the managed browser
  screenshots: ask        # ask | always | never: screenshots in moments
  chat: true              # "Chat here" in the panel (needs Claude Code or Codex installed)
  default: claude         # claude | codex: which agent the panel starts with
  projects:               # project folder per site; default: the folder you ran `devpeek start` in
    "localhost:5173": C:/projects/myapp
  max_budget_usd: 0       # Claude Code: stop a chat that costs more than this (0 = no limit)
  browser:
    control: ask          # ask | allow | off: the panel chat's agent using the page
    origins: []           # more sites it may open, e.g. ["http://localhost:8080"]
    terminal_agents: false  # give agents in your terminal the browser tools too (needs control: allow)
  verify_rounds: 3        # fix-and-check rounds before the agent reports (1-10)
backend:
  otlp_port: 4318         # OpenTelemetry receiver; -1 turns it off
  max_spans: 10000
  max_logs: 20000
```

`DEVPEEK_HOME` moves the whole data folder; `DEVPEEK_BROWSER` overrides the browser path.

## Limitations

* Sees only the browser Devpeek launched or attached to, and only from the moment it attached.
* Server-side work is visible only for backends you connect (`devpeek run`, the Go middleware or OpenTelemetry). Without trace IDs, `during` links are a best guess when several requests run at once.
* Some bodies are unavailable: streaming responses, very large responses, bodies Chrome discarded. Devpeek says why (`body.state`) instead of pretending they're empty.
* Chromium browsers only.
* Generated specs, types and tests describe only the calls, fields and statuses that were captured. Fields that never appeared are missing.
* `devpeek contract --go` reads source with `go/ast` and doesn't type-check, so routes built dynamically, handlers chosen at runtime or bodies decoded through `interface{}` can't be followed. Those endpoints are listed with the reason. Handlers that read the body in other languages need `--spec`.
* The mock doesn't replay WebSockets or streaming responses.
* User actions come from a script in the page, so clicks inside cross-origin iframes the browser doesn't let Devpeek reach, canvas apps and native dialogs are missing. "After clicked …" in a capsule is the latest action within 10 seconds, a strong hint rather than proof.
* The Devpeek panel finds components through development builds of React, Vue and Svelte; production builds have no source locations. On React 19 the location comes from a stack trace and is marked `likely`. Pages with a strict content security policy haven't been tested with the panel.
* **Screen sizes** use Chrome's device emulation, not real devices: fonts, scrollbars and touch behave like desktop Chrome. Pages without a `<meta name="viewport">` tag show at phone width the way a phone shows them, zoomed out.
* **Watch me** records what the page's own action script sees: the same limits as above apply (cross-origin iframes, canvas, native dialogs).
* In the panel chat, Codex can't ask before each change; you choose **Allow edits** or **Read only** once per chat instead. Its browser actions and restarts are still asked in the panel.
* The agent can't answer native dialogs (`alert`, `confirm`, file pickers) or reach into cross-origin iframes. On pages whose content security policy blocks `data:` images, the result card's screenshots don't show.
* Devpeek has no browser extension. To record your everyday Chrome, turn on remote debugging and use [`--attach`](#record-your-own-browser---attach).

## Try it with the demo app

```bash
go run ./examples/demo                         # frontend :4173, API :8089, with a bug
devpeek start --open http://localhost:4173
# click "Save profile" → 500. Then: devpeek errors, devpeek inspect <id>
# click "Load team", then: devpeek doctor        (duplicate calls, N+1, slow endpoint)
# the page keeps a WebSocket open:  devpeek ws
# the fixed version: http://localhost:4173/?fixed=1   (try: devpeek snapshot save before … devpeek diff before)
# the API uses the Go middleware: devpeek inspect <id> shows "served by", queries and logs
# click "Export" → the API panics:  devpeek trace <id>, devpeek logs --level error
# click "Invite teammate" → 400:  devpeek contract --go examples/demo   (team_id type, sendEmail vs send_email)
# then: devpeek spec, devpeek types --lang zod, devpeek test --errors, devpeek mock
# http://localhost:4173/?autosave=1 clicks through every bug by itself; then: devpeek capsule --open
```

Run the demo under `devpeek run -- go run ./examples/demo` to record its output as well.

## Development

The repository is a Go workspace (`go.work`) with three modules: the CLI (root), the Go middleware (`middleware/`, standard library only, so apps can import it without the CLI's dependencies) and the demo (`examples/demo`).

```bash
go test ./... ./middleware/...   # unit tests, including replay tests of recorded CDP event streams
go vet ./... ./middleware/... ./examples/demo/...
go run ./cmd/devpeek start --foreground --open http://localhost:4173
```

Capture bugs can be reproduced by adding a recorded CDP event stream to `testdata/cdp/*.jsonl`; see `internal/correlate/correlator_test.go`. See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[MIT](LICENSE)

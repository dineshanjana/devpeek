# Devpeek

**A local flight recorder for browser traffic, searchable by you and your AI agent.**

Devpeek opens a Chrome window, records what your app does while you use it (requests, response bodies, console errors, clicks, backend logs) and makes it available in the terminal and to AI coding agents over MCP.

```bash
npm install -g @devpeek/cli

devpeek start --open http://localhost:3000   # use your app in the window that opens
devpeek errors                               # failed requests
devpeek inspect 42                           # request, response and the line of code that sent it
```

Use it from Claude Code (or any MCP client):

```bash
claude mcp add --scope user devpeek -- npx -y @devpeek/cli mcp
```

Works with Chrome, Edge, Brave and Chromium on Windows, macOS and Linux (x64 and arm64). This package installs a small launcher plus the prebuilt binary for your system; nothing is downloaded at install time.

Full documentation: https://github.com/dineshanjana/devpeek

MIT License

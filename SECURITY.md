# Security policy

Devpeek handles sensitive data: browser traffic can contain credentials, session cookies and personal information. We treat these as security bugs:

* A secret that is **not redacted** in CLI output, MCP results or exports (a redaction false negative).
* Any way for a **website, another user, or a remote machine** to read captured data or reach the local API.
* Devpeek making **network requests to anything other than** the browser it launched, loopback dev servers (for source maps) and its own clients.
* Ways for captured content to make Devpeek **change** requests, files or browser state.

## Supported versions

Security fixes go into the latest release. Please update before reporting.

## Reporting

Please **do not open a public issue** for security problems. Report privately through GitHub's "Report a vulnerability" (Security → Advisories) on this repository. Include steps to reproduce and, if possible, a redacted CDP event fixture (`testdata/cdp/*.jsonl`).

We aim to acknowledge reports within 3 working days.

## Design safeguards

* Local API bound to `127.0.0.1`, protected by a random token stored in a user-only file, with Host-header and browser-origin checks.
* Chrome's debugging port bound to loopback on a random port, using a dedicated profile.
* Redaction applied to every response leaving the daemon; MCP output is always redacted.
* MCP tools are read-only, except the browser tools of panel chats: they act only in the chat's tab, only on the app's own site, and only after the user allows it.
* In-memory storage by default. Exports, snapshots, capsules and the opt-in history are redacted before they're written, and saved with user-only permissions.
* Screenshots can't be redacted, so MCP returns one only when the user sends a moment with a screenshot or allows a panel chat's agent to use the page. Devpeek's screenshots hide its panel and cover password, card-number and one-time-code fields.

#!/usr/bin/env node
// Launcher for the devpeek binary. npm installs exactly one platform package
// (@devpeek/<os>-<arch>) through optionalDependencies; this runs its binary.
"use strict";

const { spawnSync } = require("child_process");
const fs = require("fs");

const OS = { win32: "windows", darwin: "darwin", linux: "linux" };
const ARCH = { x64: "x64", arm64: "arm64" };

function binaryPath() {
  const os = OS[process.platform];
  const arch = ARCH[process.arch];
  if (!os || !arch) {
    fail(`devpeek has no prebuilt binary for ${process.platform}/${process.arch}.\n` +
      "Install it with Go instead: go install github.com/dineshanjana/devpeek/cmd/devpeek@latest");
  }
  const pkg = `@devpeek/${os}-${arch}`;
  const file = os === "windows" ? "devpeek.exe" : "devpeek";
  try {
    return require.resolve(`${pkg}/bin/${file}`);
  } catch {
    fail(`The devpeek binary for your system (${pkg}) isn't installed.\n` +
      "It's an optional dependency: reinstall without --no-optional / --omit=optional,\n" +
      "for example: npm install -g @devpeek/cli");
  }
}

function fail(msg) {
  process.stderr.write(`devpeek: ${msg}\n`);
  process.exit(1);
}

const bin = binaryPath();
if (process.platform !== "win32") {
  try {
    fs.accessSync(bin, fs.constants.X_OK);
  } catch {
    try { fs.chmodSync(bin, 0o755); } catch { /* reported by spawn below */ }
  }
}

const r = spawnSync(bin, process.argv.slice(2), { stdio: "inherit" });
if (r.error) {
  fail(`couldn't run ${bin}: ${r.error.message}`);
}
if (r.signal) {
  process.kill(process.pid, r.signal);
}
process.exit(r.status === null ? 1 : r.status);

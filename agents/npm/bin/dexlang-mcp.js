#!/usr/bin/env node
// stdout carries the MCP protocol, so everything this script says goes to stderr.

const { spawn, spawnSync } = require("node:child_process");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");

const version = require("../package.json").version;

function log(msg) {
  process.stderr.write(`dexlang-mcp: ${msg}\n`);
}

function platform() {
  const osName = { darwin: "darwin", linux: "linux" }[process.platform];
  const arch = { x64: "amd64", arm64: "arm64" }[process.arch];
  if (!osName || !arch) {
    throw new Error(`dex has no release for ${process.platform}/${process.arch}; it runs on macOS and Linux, amd64 or arm64`);
  }
  return `${osName}-${arch}`;
}

async function download(dest) {
  const url = `https://github.com/ensamuel7/dex/releases/download/v${version}/dex-${platform()}.tar.gz`;
  log(`downloading dex ${version} from ${url}`);
  const res = await fetch(url);
  if (!res.ok) {
    throw new Error(`downloading ${url}: HTTP ${res.status}`);
  }

  // Unpacked beside the destination and renamed into place, so two agents
  // starting at once never run a half-written binary.
  fs.mkdirSync(path.dirname(dest), { recursive: true });
  const tmp = fs.mkdtempSync(path.join(path.dirname(dest), ".download-"));
  try {
    const tarball = path.join(tmp, "dex.tar.gz");
    fs.writeFileSync(tarball, Buffer.from(await res.arrayBuffer()));
    const tar = spawnSync("tar", ["xzf", tarball, "-C", tmp], { stdio: ["ignore", "ignore", "inherit"] });
    if (tar.status !== 0) {
      throw new Error("unpacking the dex release failed");
    }
    fs.chmodSync(path.join(tmp, "dex"), 0o755);
    fs.renameSync(path.join(tmp, "dex"), dest);
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
}

async function dexBinary() {
  if (process.env.DEX_PATH) {
    return process.env.DEX_PATH;
  }

  const dest = path.join(os.homedir(), ".dex", "mcp", version, "dex");
  if (!fs.existsSync(dest)) {
    await download(dest);
  }
  return dest;
}

async function main() {
  const dex = await dexBinary();
  const child = spawn(dex, ["mcp", ...process.argv.slice(2)], { stdio: "inherit" });
  for (const sig of ["SIGINT", "SIGTERM", "SIGHUP"]) {
    process.on(sig, () => child.kill(sig));
  }
  child.on("error", (err) => {
    log(`starting ${dex}: ${err.message}`);
    process.exit(1);
  });
  child.on("exit", (code, signal) => process.exit(signal ? 1 : code));
}

main().catch((err) => {
  log(err.message);
  process.exit(1);
});

// Copies the compiled editor UI (public/) into desktop/assets/ before Wails embeds it.
// Pass --build to run `npm run build` first (used by wails.json `frontend:build`).
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const desktopDir = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(desktopDir, "..");
const srcDir = path.join(repoRoot, "public");
const dstDir = path.join(desktopDir, "assets");

if (process.argv.includes("--build")) {
  const npm = process.platform === "win32" ? "npm.cmd" : "npm";
  execFileSync(npm, ["run", "build"], { cwd: repoRoot, stdio: "inherit" });
}

if (!fs.existsSync(path.join(srcDir, "index.html"))) {
  throw new Error(`Missing built UI at ${srcDir}; run \`npm run build\` first.`);
}

fs.rmSync(dstDir, { recursive: true, force: true });
fs.cpSync(srcDir, dstDir, { recursive: true });
fs.writeFileSync(path.join(dstDir, ".gitkeep"), "");

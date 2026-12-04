// Builds the native Wails v2 desktop binary from desktop/.
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const desktopDir = path.dirname(fileURLToPath(import.meta.url));

function resolveWails() {
  try {
    const goBin = path.join(execFileSync("go", ["env", "GOPATH"], { encoding: "utf8" }).trim(), "bin");
    const ext = process.platform === "win32" ? ".exe" : "";
    const candidate = path.join(goBin, `wails${ext}`);
    if (fs.existsSync(candidate)) return candidate;
  } catch {
    // Fall back to PATH lookup below.
  }
  return "wails";
}

function extraTags() {
  if (process.platform !== "linux") return [];
  try {
    execFileSync("pkg-config", ["--exists", "webkit2gtk-4.0"], { stdio: "ignore" });
    return [];
  } catch {
    try {
      execFileSync("pkg-config", ["--exists", "webkit2gtk-4.1"], { stdio: "ignore" });
      return ["-tags", "webkit2_41"];
    } catch {
      return [];
    }
  }
}

const wails = resolveWails();
execFileSync(wails, ["build", ...extraTags()], { cwd: desktopDir, stdio: "inherit" });

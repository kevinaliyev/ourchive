import { spawnSync } from "node:child_process";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const webDir = resolve(dirname(fileURLToPath(import.meta.url)), "..", "..", "web");
const env = Object.fromEntries(
  Object.entries(process.env).filter(([k]) => !k.toLowerCase().startsWith("npm_"))
);

const res = spawnSync("npm", process.argv.slice(2), {
  cwd: webDir,
  env,
  stdio: "inherit",
  shell: process.platform === "win32",
});

process.exit(res.status ?? 1);

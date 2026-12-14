import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { defineConfig, type Plugin } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const outDir = path.resolve(__dirname, "../internal/hub/webui/dist");

function preserveGitkeep(targetDir: string): Plugin {
  return {
    name: "preserve-gitkeep",
    closeBundle() {
      fs.mkdirSync(targetDir, { recursive: true });
      const gitkeepPath = path.join(targetDir, ".gitkeep");
      if (!fs.existsSync(gitkeepPath)) {
        fs.writeFileSync(gitkeepPath, "");
      }
    },
  };
}

export default defineConfig({
  plugins: [react(), tailwindcss(), preserveGitkeep(outDir)],
  resolve: {
    alias: {
      "@actrls/protocol": path.resolve(__dirname, "../packages/protocol-ts/src/index.ts"),
    },
  },
  build: {
    outDir,
    emptyOutDir: true,
  },
  server: {
    proxy: {
      "/api": "http://127.0.0.1:8080",
      "/ws": { target: "ws://127.0.0.1:8080", ws: true },
    },
  },
});

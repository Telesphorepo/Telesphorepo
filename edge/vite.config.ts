import { existsSync, readFileSync } from "node:fs";
import { cloudflare } from "@cloudflare/vite-plugin";
import { defineConfig } from "vite";

const configURL = new URL("./cloudflare.config.ts", import.meta.url);
const hasConfig = existsSync(configURL);

// The server's checkout cloudflare.config.ts exports `telesphorepoVersion` so a deploy from a
// checkout bakes the same version into the Worker as `go tool task edge`.
function checkoutVersion(): string | undefined {
  if (!hasConfig) return undefined;
  const m = readFileSync(configURL, "utf8").match(/export const telesphorepoVersion\s*=\s*"([^"]+)"/);
  return m?.[1];
}

const version = process.env.TELESPHOREPO_VERSION ?? checkoutVersion();

export default defineConfig({
  define: version !== undefined ? { TELESPHOREPO_VERSION: JSON.stringify(version) } : undefined,
  plugins: hasConfig ? [cloudflare({ types: { generate: false } })] : [],
  ...(hasConfig
    ? {}
    : {
        build: {
          outDir: process.env.TELESPHOREPO_OUTDIR || "dist",
          emptyOutDir: true,
          target: "es2022",
          lib: {
            entry: "src/index.ts",
            formats: ["es"],
            fileName: () => "index.js",
          },
        },
      }),
});

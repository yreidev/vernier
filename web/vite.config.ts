import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

export default defineConfig(({ command, mode }) => {
  // React 19 omits React.act in its production CJS entry. If the outer shell
  // exports NODE_ENV=production, Vitest preserves it (process.env.NODE_ENV ??= "test"),
  // causing Vite's isProduction flag and test workers to load React's production
  // build. Normalize to "test" before Vite/plugins resolve config and spawn workers.
  if (
    command === "serve" &&
    (mode === "test" || process.env.VITEST === "true") &&
    process.env.NODE_ENV === "production"
  ) {
    process.env.NODE_ENV = "test";
  }

  return {
    plugins: [react(), tailwindcss()],
    test: {
      environment: "jsdom",
      setupFiles: ["./src/__tests__/setup.ts"],
      env: {
        NODE_ENV: "test",
      },
    },
    css: {
      transformer: "lightningcss",
      lightningcss: {
        targets: {
          chrome: 110 << 16,
        },
      },
    },
    server: {
      port: 5173,
      proxy: {
        "/api": "http://127.0.0.1:8080",
        "/v1": "http://127.0.0.1:8080",
        "/v1beta": "http://127.0.0.1:8080",
      },
    },
    build: {
      outDir: "dist",
      emptyOutDir: true,
      cssMinify: "lightningcss",
    },
  };
});

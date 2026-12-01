import { defineConfig } from 'vite';

// During `npm run dev` the Go web adapter (`splitshift serve`) runs on :8080.
const backend = process.env.SPLITSHIFT_BACKEND || 'http://localhost:8080';

export default defineConfig({
  server: {
    proxy: {
      '/api': backend,
      '/healthz': backend,
    },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    sourcemap: false,
    chunkSizeWarningLimit: 700,
  },
});

import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// The dashboard talks to the API on the same origin: nginx proxies /v1 inside
// Compose, and this dev proxy mirrors it for `npm run dev`.
export default defineConfig({
  plugins: [react()],
  server: {
    port: 5173,
    proxy: { '/v1': { target: process.env.VITE_DEV_API ?? 'http://localhost:8088', changeOrigin: true } },
  },
  build: { outDir: 'dist', sourcemap: false },
});

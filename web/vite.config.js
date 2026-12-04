import { defineConfig } from 'vite';
import preact from '@preact/preset-vite';

// `npm run dev` serves the dashboard on :5173 with hot reload and forwards
// API calls to a ulm-server running on :8080 (`make run-server`).
// `npm run build` writes web/dist, which the Go server embeds.
export default defineConfig({
  plugins: [preact()],
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    target: 'es2022',
  },
  server: {
    proxy: { '/api': 'http://localhost:8080' },
  },
});

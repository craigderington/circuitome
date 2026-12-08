import { defineConfig } from 'vite';

export default defineConfig({
  base: './',
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    sourcemap: false,
    target: 'es2022',
  },
  server: {
    proxy: {
      '/api': 'http://127.0.0.1:7777',
      '/ws': {
        target: 'ws://127.0.0.1:7777',
        ws: true,
      },
    },
  },
});

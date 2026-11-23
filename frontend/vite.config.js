import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

export default defineConfig({
  base: '/_console/',
  plugins: [vue()],
  build: {
    outDir: '../internal/console/dist',
    emptyOutDir: true,
  },
  server: {
    proxy: {
      '/_console/api': 'http://127.0.0.1:8080',
    },
  },
})

import { defineConfig } from 'vite'

export default defineConfig({
  build: {
    outDir: 'dist',
    emptyOutDir: false,
    copyPublicDir: false,
    minify: false,
    lib: {
      entry: 'src/content.ts',
      formats: ['iife'],
      name: 'pikoIndicator',
      fileName: () => 'content.js',
    },
  },
})

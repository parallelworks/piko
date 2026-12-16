import { defineConfig } from 'vite'

// The service worker and the pages load as modules, so they may share chunks.
// vite.content.config.ts builds the content script on its own, because the
// browser injects it as a classic script.
export default defineConfig({
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    minify: false,
    modulePreload: false,
    rollupOptions: {
      input: {
        background: 'src/background.ts',
        popup: 'popup.html',
        picker: 'picker.html',
        offscreen: 'offscreen.html',
      },
      output: {
        entryFileNames: '[name].js',
        chunkFileNames: 'chunks/[name].js',
        assetFileNames: 'assets/[name][extname]',
      },
    },
  },
})

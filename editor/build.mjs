// Builds the editor bundle into the Go admin's static folder (committed, so
// `go build` needs no Node). Run: npm run build
import { build } from 'esbuild'
import { copyFileSync } from 'node:fs'

const out = '../internal/admin/static/'
await build({
  entryPoints: ['src/editor.js'],
  bundle: true,
  minify: true,
  format: 'iife',
  target: ['es2020'],
  legalComments: 'none',
  outfile: out + 'editor.js',
  metafile: true,
  alias: {
    '@tiptap/y-tiptap': './src/stubs/yjs-free.js',
    '@tiptap/extension-collaboration': './src/stubs/yjs-free.js',
  },
}).then(r => {
  const bytes = Object.values(r.metafile.outputs).reduce((n, o) => n + o.bytes, 0)
  console.log('editor.js', (bytes / 1024).toFixed(1), 'KiB')
})
copyFileSync('node_modules/htmx.org/dist/htmx.min.js', out + 'htmx.min.js')
console.log('htmx.min.js copied')

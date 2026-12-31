import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { build } from 'vite'
import { expect, test } from 'vitest'
import { licences, packageOf, read } from './licences'

test('the package of a module', () => {
  expect(packageOf('/x/ui/node_modules/react/cjs/react.production.js')).toBe('/x/ui/node_modules/react')
  expect(packageOf('\0/x/ui/node_modules/react/index.js?commonjs-module')).toBe('/x/ui/node_modules/react')
  expect(packageOf('/x/node_modules/a/node_modules/@scope/b/index.js')).toBe('/x/node_modules/a/node_modules/@scope/b')
  expect(packageOf('C:\\x\\node_modules\\react\\index.js')).toBe('C:/x/node_modules/react')
  expect(packageOf('\0vite/modulepreload-polyfill.js')).toMatch(/node_modules[\\/]vite$/)
  expect(packageOf('/x/ui/src/main.tsx')).toBeUndefined()
})

test('a package without a known licence stops the build', () => {
  const folder = mkdtempSync(join(tmpdir(), 'licences-'))
  const write = (license: unknown) => writeFileSync(join(folder, 'package.json'), JSON.stringify({ name: 'a', version: '1.0.0', license }))
  try {
    write('MIT')
    expect(() => read(folder)).toThrow('no file with its text')
    writeFileSync(join(folder, 'NOTICE'), 'a notice\n')
    expect(() => read(folder)).toThrow('no file with its text')
    writeFileSync(join(folder, 'LICENSE'), 'the terms\n# Licenses of bundled dependencies\nothers\n')
    expect(read(folder)).toEqual({ name: 'a', version: '1.0.0', licence: 'MIT', text: 'the terms\n# Licenses of bundled dependencies\nothers\n\na notice\n' })
    writeFileSync(join(folder, 'package.json'), JSON.stringify({ name: 'vite', version: '1.0.0', license: 'MIT' }))
    expect(read(folder).text).toBe('the terms\n') // the others are only in the builder
    for (const other of ['GPL-3.0', undefined, { type: 'MIT' }]) {
      write(other)
      expect(() => read(folder)).toThrow('Only the owner of the project can allow that')
    }
  } finally {
    rmSync(folder, { recursive: true })
  }
})

test('a package that gives only styles or a font is in the list too', async () => {
  const root = mkdtempSync(join(tmpdir(), 'licences-'))
  const files = {
    'index.html': '<!doctype html><script type="module" src="./main.js"></script>',
    'main.js': "import 'styles/all.css'; import { unused } from 'unused'; document.title = 'x'",
    'node_modules/styles/all.css': '@import "colours/red.css"; @font-face { font-family: f; src: url(letters/f.woff2) } p { font-family: f }',
    'node_modules/colours/red.css': 'p { color: red }',
    'node_modules/letters/f.woff2': 'x'.repeat(9000),
    'node_modules/unused/index.js': 'export const unused = 1',
  }
  const write = (name: string, text: string) => {
    mkdirSync(dirname(join(root, name)), { recursive: true })
    writeFileSync(join(root, name), text)
  }
  try {
    for (const [name, text] of Object.entries(files)) write(name, text)
    for (const name of ['styles', 'colours', 'letters', 'unused']) {
      write(`node_modules/${name}/package.json`, JSON.stringify({ name, version: '1.0.0', license: 'MIT' }))
      write(`node_modules/${name}/LICENSE`, `the terms of ${name}`)
    }
    const built = await build({ root, configFile: false, logLevel: 'silent', plugins: [licences()], build: { write: false } })
    const output = 'output' in built ? built.output : []
    const list = output.find((file) => file.fileName === 'licences.json')
    const parts: { name: string }[] = JSON.parse(list?.type === 'asset' ? String(list.source) : '[]')
    expect(parts.map((part) => part.name).toSorted()).toEqual(['colours', 'letters', 'styles', 'vite'])
  } finally {
    rmSync(root, { recursive: true })
  }
})

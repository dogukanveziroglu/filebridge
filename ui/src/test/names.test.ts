import { expect, test } from 'vitest'

// For a Mac and for Windows, Entries.tsx and entries.ts are one module, and nobody could build the screens there.
test('no two modules of a folder have names that differ only in capital letters', () => {
  const modules = Object.keys(import.meta.glob('../**/*.{ts,tsx}')).map((path) => path.replace(/\.tsx?$/, '').toLowerCase())
  expect(modules.length).toBeGreaterThan(100)
  expect(modules.filter((name, index) => modules.indexOf(name) !== index)).toEqual([])
})

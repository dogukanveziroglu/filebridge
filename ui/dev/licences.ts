import { readdirSync, readFileSync } from 'node:fs'
import { join, resolve } from 'node:path'
import type { Plugin } from 'vite'

/** A package of others in the built screens. internal/licences/linked reads this. */
interface Part {
  name: string
  version: string
  licence: string
  text: string
}

/** The licences that a package may have. The Go part has the same list, with a few more. */
const permissive = new Set(['0BSD', 'Apache-2.0', 'BSD-2-Clause', 'BSD-3-Clause', 'ISC', 'MIT'])

/** The files that become a part of the styles. The builder takes their text away from the module, so it says that nothing of it is left. */
const style = /\.(?:css|scss|sass|less|styl|pcss)$/

/**
 * Writes the licences of all packages that are really in the built screens into licences.json. The build fails if one of
 * them has none of the known licences: the owner of the project has to decide about it.
 */
export function licences(): Plugin {
  let root = ''
  return {
    name: 'filebridge-licences',
    apply: 'build',
    configResolved(config) {
      root = config.root
    },
    generateBundle(_, bundle) {
      const used = this.getWatchFiles().filter((file) => style.test(file)) // also what a style has imported
      for (const file of Object.values(bundle)) {
        if (file.type === 'asset') used.push(...file.originalFileNames.map((name) => resolve(root, name))) // such as a font
        else used.push(...Object.entries(file.modules).flatMap(([id, module]) => (module.renderedLength > 0 ? [id] : [])))
      }
      const folders = new Set(used.flatMap((id) => packageOf(id) ?? []))
      const parts = [...folders].toSorted().map(read)
      this.emitFile({ type: 'asset', fileName: 'licences.json', source: JSON.stringify(parts, null, 1) + '\n' })
    },
  }
}

/** The folder of the package that a module is from, or undefined for our own. */
export function packageOf(id: string): string | undefined {
  // Some small functions come from the builder itself, such as the one that loads a part of the screens later.
  if (id.startsWith('\0vite/')) return join(import.meta.dirname, '../node_modules/vite')
  return /^\0?(.*\/node_modules\/(?:@[^/]+\/)?[^/]+)\//.exec(id.replaceAll('\\', '/'))?.[1]
}

/** Reads the name and the licence of a package, and throws an error if that is not one of the known ones. */
export function read(folder: string): Part {
  const about: { name: string; version: string; license?: unknown } = JSON.parse(readFileSync(join(folder, 'package.json'), 'utf8'))
  const licence = typeof about.license === 'string' ? about.license : 'none'
  const files = readdirSync(folder)
    .filter((name) => /^(licen[cs]e|copying|copyright|notice)/i.test(name))
    .toSorted() // the order of the disk is another one on each computer
  const hasTerms = files.some((name) => /^(licen[cs]e|copying)/i.test(name))
  if (!permissive.has(licence) || !hasTerms) {
    throw new Error(`The package ${about.name} has the licence "${licence}"${hasTerms ? '' : ' and no file with its text'}. Only the owner of the project can allow that.`)
  }
  let text = files.map((name) => readFileSync(join(folder, name), 'utf8')).join('\n')
  // The builder has the licences of what it is made of in the same file. None of that is in the screens. In any other package it can be.
  if (about.name === 'vite') text = text.split(/^# Licenses of bundled dependencies/m)[0] ?? ''
  return { name: about.name, version: about.version, licence, text }
}

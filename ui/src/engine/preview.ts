import type { Preview } from './types'

/** What a page may show of a file, and the bytes for that. */
export interface Glance extends Preview {
  content: Uint8Array<ArrayBuffer>
}

/**
 * Takes the answer of the engine apart: a line that says what it is, and then the bytes. Without the line, a browser could take the answer
 * itself for a picture, a page or a script. The result is null if something of it is missing.
 */
export function readGlance(answer: ArrayBuffer): Glance | null {
  const all = new Uint8Array(answer)
  const end = all.indexOf(10)
  if (end < 0) return null
  try {
    const head: Preview = JSON.parse(new TextDecoder().decode(all.subarray(0, end)))
    const content = all.subarray(end + 1)
    return content.length === head.bytes ? { ...head, content } : null
  } catch {
    return null
  }
}

/** The kinds of pictures that a browser gets, and the only names for them. Nothing in a file or of a server ever gets here. */
const types: Partial<Record<string, string>> = { png: 'image/png', jpeg: 'image/jpeg', gif: 'image/gif', webp: 'image/webp' }

/** Ends with the picture that is unpacked now, or with the last one that waits for that. */
let last: Promise<unknown> = Promise.resolve()

/**
 * Unpacks a picture. It never gets an address: one of these ("blob:…") can be opened in a window of its own, and that belongs to this page. The
 * engine has seen to it that the picture is not too large for this. But it can need 700 MB for a second, and nothing stops a browser that has
 * begun. So one goes after the other, and the result is null for one that nobody wants to see any more when its turn comes.
 */
export function pictureOf({ format, content }: Pick<Glance, 'format' | 'content'>, isWanted: () => boolean): Promise<ImageBitmap | null> {
  const picture = last.then(() => {
    if (!isWanted()) return null
    const type = types[format]
    if (type === undefined) throw new Error(`${format} is no kind of picture`)
    return createImageBitmap(new Blob([content], { type }))
  })
  last = picture.catch(() => null)
  return picture
}

/** The engine sends every text in UTF-8. */
export const textOf = ({ content }: Pick<Glance, 'content'>): string => new TextDecoder('utf-8', { ignoreBOM: true }).decode(content)

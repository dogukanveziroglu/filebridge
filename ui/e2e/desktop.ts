import { mkdirSync, symlinkSync, utimesSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import type { Locator, Page } from '@playwright/test'

// What the tests need to act like a file manager beside the browser: files on the disk, and a drag of them into the page.

/** Makes files in a folder, and an empty folder for a path that ends with a slash. "-> x" makes a link. All of them are from 2024. */
export function put(folder: string, files: Record<string, string | Buffer>): void {
  for (const [name, content] of Object.entries(files)) {
    const path = join(folder, name)
    mkdirSync(name.endsWith('/') ? path : dirname(path), { recursive: true })
    if (name.endsWith('/')) continue
    if (typeof content === 'string' && content.startsWith('-> ')) symlinkSync(content.slice(3), path)
    else {
      writeFileSync(path, content)
      utimesSync(path, 1_714_564_800, 1_714_564_800)
    }
  }
}

/** Takes files in the file manager. The result carries them over the middle of something, drops them there, or gives up. */
export async function takeFiles(page: Page, files: string[]) {
  const browser = await page.context().newCDPSession(page)
  let at = { x: 0, y: 0 }
  let isOver = false
  const send = (type: 'dragEnter' | 'dragOver' | 'drop') =>
    browser.send('Input.dispatchDragEvent', { type, ...at, data: { items: [], files, dragOperationsMask: 1 } })
  return {
    async over(target: Locator) {
      const box = await target.boundingBox()
      if (!box) throw new Error('nothing to drop on')
      at = { x: box.x + 60, y: box.y + box.height / 2 }
      if (!isOver) await send('dragEnter')
      isOver = true
      await send('dragOver')
      at.x++
      await send('dragOver')
    },
    drop: () => send('drop'),
    /** Nothing can send this from outside, so it only looks like the event of a browser whose window the pointer has left. */
    leave: () => page.evaluate(() => document.querySelector('main')?.dispatchEvent(new DragEvent('dragleave', { bubbles: true }))),
  }
}

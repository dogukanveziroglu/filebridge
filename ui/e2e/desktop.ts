import { mkdirSync, symlinkSync, utimesSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import type { BrowserContext, Locator, Page } from '@playwright/test'

// What the tests need from the desktop around the browser: files on the disk, a drag of them into the page, the clipboard, and the keys.

/**
 * The key for a click that adds a row to the selection. WebKit says on every system that it runs on a Mac, where a click with Ctrl is the one
 * for the menu.
 */
export const addKey = (page: Page) => (page.context().browser()?.browserType().name() === 'webkit' ? 'Meta' : 'ControlOrMeta')

/** All of it is in sight. WebKit scrolls by whole pixels, and can leave out the last quarter of one. */
export const whole = { ratio: 0.98 }

/**
 * What another program would get from the clipboard now. The page does not notice it. The way without a key needs a permission that WebKit does
 * not give to a test.
 */
export async function clipboard(page: Page): Promise<string> {
  const pasted = await page.evaluateHandle(() => ({
    text: new Promise<string>((resolve) => {
      const take = (event: ClipboardEvent) => {
        event.preventDefault()
        event.stopImmediatePropagation()
        resolve(event.clipboardData?.getData('text/plain') ?? '')
      }
      window.addEventListener('paste', take, { capture: true, once: true })
    }),
  }))
  await page.keyboard.press('ControlOrMeta+v')
  return pasted.evaluate(({ text }) => text)
}

/** Lets the page use the clipboard with a button. Chromium asks the user, and without a window it says no. WebKit asks nobody after a click. */
export async function letCopy(context: BrowserContext): Promise<void> {
  if (context.browser()?.browserType().name() === 'chromium') await context.grantPermissions(['clipboard-read', 'clipboard-write'])
}

/** Another program puts a text into the clipboard. */
export async function fillClipboard(page: Page, text: string): Promise<void> {
  await page.evaluate((what) => {
    const give = (event: ClipboardEvent) => {
      event.preventDefault()
      event.stopImmediatePropagation()
      event.clipboardData?.setData('text/plain', what)
    }
    window.addEventListener('copy', give, { capture: true, once: true })
  }, text)
  await page.keyboard.press('ControlOrMeta+c')
}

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

type Step = 'dragEnter' | 'dragOver' | 'drop'
type Send = (type: Step, at: { x: number; y: number }) => Promise<unknown>

/** Takes files in the file manager. The result carries them over the middle of something, drops them there, or gives up. */
export async function takeFiles(page: Page, files: string[]) {
  const sendTo = page.context().browser()?.browserType().name() === 'chromium' ? await fromOutside(page, files) : await fromInside(page, files)
  let at = { x: 0, y: 0 }
  let isOver = false
  const send = (type: Step) => sendTo(type, at)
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

async function fromOutside(page: Page, files: string[]): Promise<Send> {
  const browser = await page.context().newCDPSession(page)
  return (type, at) => browser.send('Input.dispatchDragEvent', { type, ...at, data: { items: [], files, dragOperationsMask: 1 } })
}

/** Only Chromium can be told that something comes from outside. Elsewhere the page gets the same events with the same files of the disk, but no folders. */
async function fromInside(page: Page, files: string[]): Promise<Send> {
  const field = await page.evaluateHandle(() => Object.assign(document.createElement('input'), { type: 'file', multiple: true }))
  await field.setInputFiles(files)
  const data = await field.evaluateHandle((input) => {
    const all = new DataTransfer()
    for (const file of input.files ?? []) all.items.add(file)
    return all
  })
  return (type, { x, y }) =>
    data.evaluate(
      (dataTransfer, [name, clientX, clientY]) => {
        const event = new DragEvent(name, { dataTransfer, clientX, clientY, bubbles: true, cancelable: true, composed: true })
        document.elementFromPoint(clientX, clientY)?.dispatchEvent(event)
      },
      [type.toLowerCase(), x, y] as const,
    )
}

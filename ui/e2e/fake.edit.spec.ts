import { expect, type Page, test } from '@playwright/test'

// Files of servers that are open in programs, with the fake engine: the keys alone, and that each state and question has room in every window.

interface Edit {
  id: string
  path: string
}
declare const fake: {
  edits: {
    list: () => Edit[]
    step: () => void
    save: (id: string) => void
    change: (id: string, what: object) => void
    end: (id: string, keep: string | null) => unknown
    create: (what: object) => Edit
    left: string[]
    strays: string[]
  }
}

const server = 'c_k3v7m2q9ab4x'
const garden = 'photos/2023 Garden'
const rows = (page: Page) => page.getByRole('region', { name: 'Left pane' }).getByRole('row').filter({ hasText: /\.jpg/i })
const line = (page: Page) => page.getByRole('group', { name: /^Open file / })
const status = (page: Page) => page.getByRole('contentinfo').getByRole('link', { name: / open$|at the server$/ })

/** What is wider than the window, but for what only screen readers find. */
const tooWide = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll('header *, main *, footer *, dialog[open], dialog[open] *')]
      .filter((each) => each.getBoundingClientRect().right > innerWidth + 1 && each.getBoundingClientRect().width > 1 && !each.closest('.visually-hidden'))
      .map((each) => `${each.tagName} ${each.textContent?.slice(0, 40)}`),
  )

test('with the keys alone: open, save, stop', async ({ page }) => {
  await page.goto(`/files?left=${server}:${garden}`)
  await rows(page).first().click()
  await page.keyboard.press('F4')
  await expect(line(page)).toContainText('is open. Each save goes to the server')
  await expect(status(page)).toHaveText('1 file is open')
  await page.evaluate(() => fake.edits.save(fake.edits.list()[0]?.id ?? ''))
  await expect(line(page)).toContainText('is at the server')
  await line(page).getByRole('button', { name: /^Stop editing/ }).press('Enter')
  await expect(line(page)).toHaveCount(0)
  // The focus is not at the top of the page.
  expect(await page.evaluate(() => document.activeElement?.closest('main') !== null)).toBe(true)
})

const sizes = [
  { width: 1280, height: 800 },
  { width: 400, height: 760 },
]
for (const viewport of sizes) {
  for (const colorScheme of ['light', 'dark'] as const) {
    test(`every state has room with ${viewport.width} pixels, ${colorScheme}`, async ({ page }) => {
      await page.setViewportSize(viewport)
      await page.emulateMedia({ colorScheme })
      await page.goto(`/files?left=${server}:${garden}`)
      await expect(rows(page).first()).toBeVisible()
      const names = (await rows(page).evaluateAll((all) => all.map((each) => /^.*?\.jpg/i.exec(each.textContent ?? '')?.[0] ?? ''))).slice(0, 4)
      await page.evaluate(
        ({ names: found, connection, folder }) => {
          const states = [
            { sent_at: '2026-12-26T18:04:00Z' },
            { state: 'waiting', saved_at: '2026-12-26T18:04:00Z', reason: { code: 'remote_unreachable', message: 'no answer', retryable: true } },
            { question: 'changed', theirs: { name: 'x', path: 'x', kind: 'file', size: 5_204_311, mtime: '2026-12-26T18:02:00Z' }, mine: { name: 'x', path: 'x', kind: 'file', size: 5_198_020, mtime: '2026-12-26T18:04:00Z' } },
            { question: 'refused', reason: { code: 'remote_denied', message: 'the server does not let you change this file: permission denied', retryable: false } },
          ]
          const beside = '/home/ada/filebridge/Open files/e_9d1f3c52_5mxk2v7qh3ta/A name that somebody has chosen without a thought of narrow windows.docx'
          fake.edits.left = Array.from({ length: 12 }, (_, n) => `${beside}.${n}.bak`)
          fake.edits.strays = ['/home/ada/filebridge/Open files/e_9d1f3c52_aaaaaaaaaaaa']
          for (const [index, what] of states.entries()) {
            const { id } = fake.edits.create({ connection, path: `${folder}/${found[index]}` })
            fake.edits.step()
            fake.edits.change(id, what)
          }
        },
        { names, connection: server, folder: garden },
      )
      await expect(line(page)).toHaveCount(4)
      await expect(status(page)).toHaveText('3 saves are not at the server')
      await page.evaluate(() => fake.edits.end(fake.edits.create({ connection: 'c_k3v7m2q9ab4x', path: 'links/dataset-1.csv' }).id, null)) // then the page looks what is left
      const last = page.getByRole('list', { name: /12 files are still on this computer/ }).getByRole('button').last()
      await last.scrollIntoViewIfNeeded()
      await expect(last).toBeInViewport()
      // The questions come first, and their buttons can be reached.
      const first = line(page).first()
      for (const button of await first.getByRole('button').all()) {
        await button.scrollIntoViewIfNeeded()
        await expect(button).toBeInViewport()
      }
      expect(await tooWide(page)).toEqual([])
      const folder = process.env['FILEBRIDGE_PICTURES']
      if (folder) await page.screenshot({ path: `${folder}/edits-${viewport.width}-${colorScheme}.png` })
      await first.getByRole('button', { name: /^Keep it only here/ }).click()
      await expect(page.getByRole('dialog')).toBeVisible()
      expect(await tooWide(page)).toEqual([])
      if (folder) await page.screenshot({ path: `${folder}/keep-${viewport.width}-${colorScheme}.png` })
    })
  }
}

for (const viewport of sizes) {
  test(`what is left from files that are not open any more leaves the last action in sight with ${viewport.width} pixels`, async ({ page }) => {
    await page.setViewportSize(viewport)
    await page.goto(`/files?left=${server}:${garden}`)
    await expect(rows(page).first()).toBeVisible()
    await page.evaluate(() => {
      fake.edits.left = Array.from({ length: 6 }, (_, n) => `/home/ada/filebridge/Open files/e_9d1f3c52_5mxk2v7qh3ta/report.docx.${n}.bak`)
      fake.edits.end(fake.edits.create({ connection: 'c_k3v7m2q9ab4x', path: 'links/dataset-1.csv' }).id, null) // then the page looks what is left
    })
    await expect(page.getByRole('list', { name: /6 files are still on this computer/ })).toBeAttached()
    await rows(page).first().click()
    await page.keyboard.press('Delete')
    const deletion = page.getByRole('group', { name: 'Last deletion' })
    await expect(deletion).toContainText('1 entry moved to the trash')
    await expect(deletion.getByRole('button', { name: 'Put back' })).toBeInViewport({ ratio: 1 })
  })
}

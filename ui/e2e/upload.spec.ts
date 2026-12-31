import { expect, test } from '@playwright/test'
import { takeFiles } from './desktop'
import { ask, lastCopy, left, open, right, watch } from './engine'

// Files from the disk that are dropped into a pane or chosen with "Upload…", with the real engine, and go to an SSH server.
// TestUploadInBrowser in internal/acceptance runs this file, makes the files, and compares them in the end.

const row = (pane: ReturnType<typeof left>, name: string) => pane.getByRole('row', { name: new RegExp(`^${name.replaceAll(/[.()]/g, String.raw`\$&`)}`) })

test('a folder is dropped, a file replaces the one at the server, and two of the same name are chosen', async ({ page }) => {
  test.setTimeout(120_000)
  const problems = watch(page)
  await open(page)
  await expect(right(page).getByRole('grid')).toBeVisible()
  const { home, server, files } = await ask<{ home: string; server: string; files: string }>('places')
  await page.goto(`${new URL(page.url()).origin}/files?${new URLSearchParams({ left: `local:${home}`, right: `${server}:web` })}`)
  await expect(row(right(page), 'index.html')).toBeVisible()

  await test.step('a folder with 250 small files, a large one, an empty one, an empty folder and a link', async () => {
    const held = await takeFiles(page, [`${files}/Çalışma`])
    await held.over(row(right(page), 'img'))
    await held.drop()
    await expect(page.getByText(/^A browser leaves out links/).first()).toBeVisible({ timeout: 60_000 })
    await expect(lastCopy(page)).toContainText(/^253 files copied/, { timeout: 60_000 })
    await expect(lastCopy(page)).not.toContainText('warning')
  })

  await test.step('a new version of a page', async () => {
    const held = await takeFiles(page, [`${files}/index.html`, `${files}/new.css`])
    await held.over(row(right(page), 'index.html'))
    await held.drop()
    const question = page.getByRole('dialog', { name: '1 of 2 names is there already' })
    await expect(question).toContainText(/"index\.html" is in ".*: web" already\./)
    await question.getByRole('button', { name: 'Replace' }).press('Enter')
    await expect(lastCopy(page)).toContainText('2 files copied, 1 replaced', { timeout: 30_000 })
    await expect(row(right(page), 'new.css')).toBeVisible()
  })

  await test.step('two files of one name, chosen in the browser', async () => {
    const chooser = page.waitForEvent('filechooser')
    await right(page).getByRole('button', { name: 'Upload…' }).press('Enter')
    await page.getByRole('menuitem', { name: 'Files…' }).press('Enter')
    await (await chooser).setFiles([`${files}/one/report.pdf`, `${files}/two/report.pdf`])
    await expect(page.getByText('There were two files called "report.pdf", so one is called "report (2).pdf".').first()).toBeVisible({ timeout: 30_000 })
    await expect(row(right(page), 'report (2).pdf')).toBeVisible({ timeout: 30_000 })
  })

  await test.step('the engine has nothing left of them, and says where they come from', async () => {
    await expect.poll(() => ask<string[]>('incoming')).toEqual([])
    await lastCopy(page).getByRole('link', { name: 'Show details' }).click()
    await expect(page.getByRole('heading', { level: 1, name: '2 files' })).toBeVisible()
    await expect(page.getByLabel('State', { exact: true })).toContainText('a browser')
  })
  expect(problems).toEqual([])
})

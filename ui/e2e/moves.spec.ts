import { expect, type Page, test } from '@playwright/test'
import { addKey } from './desktop'
import { ask, left, open, right, watch } from './engine'

// New names, moves, new folders and the trash with the real engine, on this computer and at an SSH server.
// TestMovesInBrowser in internal/acceptance runs this file and looks at both disks in the end.

const row = (pane: ReturnType<typeof left>, name: string) => pane.getByRole('row', { name: new RegExp(`^${name}`) })
const last = (page: Page, what: string) => page.getByRole('group', { name: `Last ${what}` })
const taken = 'There is already something with this name here.'

/** Shows two folders, as a bookmark does. */
async function show(page: Page, panes: { left: string; right: string }): Promise<void> {
  await page.goto(`${new URL(page.url()).origin}/files?${new URLSearchParams(panes)}`)
}

test('rename, move, delete and put back, here and at a server', async ({ page }) => {
  test.setTimeout(120_000)
  const problems = watch(page)
  await open(page)
  // Only now has the page given itself an address. With WebKit, that has once won over the next one, for which the test had asked at the same time.
  for (const pane of [left(page), right(page)]) await expect(pane.getByText(/^\d+ entries$/)).toBeVisible()
  const { home, server } = await ask<{ home: string; server: string }>('places')

  await test.step('names and folders on this computer', async () => {
    await show(page, { left: `local:${home}`, right: `local:${home}/Incoming` })
    await row(left(page), 'draft\\.txt').click()
    await page.keyboard.press('F2')
    const field = page.getByRole('dialog', { name: 'Rename "draft.txt"' }).getByRole('textbox')
    await field.fill('notes.txt')
    await page.keyboard.press('Enter')
    await expect(page.getByText(taken)).toBeVisible()
    await field.fill('Çalışma planı.txt')
    await page.keyboard.press('Enter')
    await expect(row(left(page), 'Çalışma planı\\.txt')).toHaveAttribute('aria-selected', 'true')
    await expect(row(left(page), 'draft\\.txt')).toHaveCount(0)

    await page.keyboard.press('F7')
    await page.keyboard.type('Yeni klasör')
    await page.keyboard.press('Enter')
    await expect(row(left(page), 'Yeni klasör')).toHaveAttribute('aria-selected', 'true')
  })

  await test.step('a folder and a file whose name is taken go to the other pane', async () => {
    await row(left(page), 'Photos').click()
    await row(left(page), 'notes\\.txt').click({ modifiers: [addKey(page)] })
    await left(page).getByRole('button', { name: 'Move to This computer: Incoming' }).click()
    await expect(row(right(page), 'Photos')).toBeVisible()
    await expect(row(right(page), 'notes \\(2\\)\\.txt')).toBeVisible()
    await expect(row(left(page), 'Photos')).toHaveCount(0)
    await expect(row(left(page), 'notes\\.txt')).toHaveCount(0)
    await expect(last(page, 'move')).toContainText('2 entries moved')
  })

  await test.step('at the server, somebody has just taken the new name', async () => {
    await show(page, { left: `${server}:`, right: `${server}:Archive` })
    await expect(row(left(page), 'report\\.txt')).toBeVisible()
    await ask('take-the-name')
    await row(left(page), 'report\\.txt').click()
    await page.keyboard.press('F2')
    const field = page.getByRole('dialog', { name: 'Rename "report.txt"' }).getByRole('textbox')
    await field.fill('summary.txt')
    await page.keyboard.press('Enter')
    await expect(page.getByText(taken)).toBeVisible()
    await field.fill('report 2026.txt')
    await page.keyboard.press('Enter')
    await expect(row(left(page), 'report 2026\\.txt')).toHaveAttribute('aria-selected', 'true')
    await left(page).getByRole('button', { name: /^Move to .*: Archive$/ }).click()
    await expect(row(right(page), 'report 2026\\.txt')).toBeVisible()
    await expect(row(left(page), 'report 2026\\.txt')).toHaveCount(0)
  })

  await test.step('a deleted folder comes back with one key', async () => {
    await row(left(page), 'Reports').click()
    await page.keyboard.press('Delete')
    await expect(row(left(page), 'Reports')).toHaveCount(0)
    await expect(last(page, 'deletion')).toContainText('1 entry moved to the trash')
    await page.keyboard.press('ControlOrMeta+z')
    await expect(row(left(page), 'Reports')).toBeVisible()
    await expect(last(page, 'restore')).toContainText('1 entry put back')
  })

  await test.step('the trash has the things of all places, also after the page was loaded again', async () => {
    await row(left(page), 'old\\.txt').click()
    await left(page).getByRole('button', { name: 'Delete' }).click()
    await expect(row(left(page), 'old\\.txt')).toHaveCount(0)
    await show(page, { left: `local:${home}`, right: `${server}:` })
    await row(left(page), 'Çalışma planı\\.txt').click()
    await page.keyboard.press('Delete')
    await expect(row(left(page), 'Çalışma planı\\.txt')).toHaveCount(0)

    await page.getByRole('link', { name: 'Trash', exact: true }).click()
    const trash = page.getByRole('grid', { name: 'Trash' })
    await expect(trash.getByRole('row').nth(1)).toContainText('Çalışma planı.txt')
    await expect(trash.getByRole('row').nth(2)).toContainText('old.txt')
    await page.reload()
    await trash.getByRole('row', { name: /^Çalışma planı\.txt/ }).click()
    await page.getByRole('button', { name: 'Put back' }).click()
    await expect(trash.getByRole('row', { name: /^Çalışma planı\.txt/ })).toHaveCount(0)
    await expect(trash.getByRole('row', { name: /^old\.txt/ })).toBeVisible()
    await page.getByRole('link', { name: 'Files', exact: true }).click()
    await expect(row(left(page), 'Çalışma planı\\.txt')).toBeVisible()
  })

  expect(problems).toEqual([])
})

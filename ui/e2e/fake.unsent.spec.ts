import { expect, type Page, test } from '@playwright/test'

// Files that programs have saved in a folder and that no server has, with the fake engine: that a real browser gets there with the
// keys alone, that nothing goes without a question, and that everything has room in a narrow window.

interface Change {
  id: string
  path: string
  state: string
  version: number
}
declare const fake: {
  changes: { list: () => Change[]; add: (connection: string, path: string, more?: object) => Change; edit: (id: string, what: object) => void }
}

const dialog = (page: Page) => page.getByRole('dialog')
const line = (page: Page, name: string) => page.getByRole('listitem', { name, exact: true })
const status = (page: Page) => page.getByRole('contentinfo').getByRole('link', { name: /not sent yet/ })
const all = (page: Page) => page.evaluate(() => fake.changes.list().map(({ path, state }) => `${path} ${state}`))

async function open(page: Page) {
  await page.goto('/unsent')
  await expect(line(page, 'Week 52.md')).toBeVisible()
}

/** What is wider than the window. */
const tooWide = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll('header *, main *, footer *, dialog[open], dialog[open] *')]
      .filter((each) => each.getBoundingClientRect().right > innerWidth + 1 && each.getBoundingClientRect().width > 1)
      .map((each) => `${each.tagName} ${each.textContent?.slice(0, 40)}`),
  )

test('with the keys alone: from the bar at the bottom to a file, and to its end', async ({ page }) => {
  await page.goto('/files')
  await expect(status(page)).toHaveText('4 files not sent yet2 need you')
  await status(page).press('Enter')
  const file = line(page, 'Week 52.md')
  await expect(file).toContainText('The server has refused the file: the quota of this account is exceeded.')

  const again = file.getByRole('button', { name: 'Try again' })
  await again.press('Enter')
  await expect(line(page, 'Week 52.md')).toHaveCount(0) // sent
  await expect(status(page)).toHaveText('3 files not sent yet1 needs you')

  const half = line(page, 'Budget of the whole team.ods')
  await half.getByRole('button', { name: 'Give up…' }).press('Enter')
  await expect(dialog(page).getByRole('button', { name: 'Cancel' })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(half.getByRole('button', { name: 'Give up…' })).toBeFocused()
  await page.keyboard.press('Enter')
  await dialog(page).getByRole('button', { name: 'Delete it for good' }).press('Enter')
  await expect(half).toHaveCount(0)
  expect(await all(page)).not.toContain('Minutes/Budget of the whole team.ods interrupted')
  // The focus is not at the top of the page.
  expect(await page.evaluate(() => document.activeElement?.closest('main') !== null)).toBe(true)
})

test('the second half of a double click deletes nothing', async ({ page }) => {
  await open(page)
  const before = await all(page)
  const give = line(page, 'Week 52.md').getByRole('button', { name: 'Give up…' })
  await give.click()
  const yes = await dialog(page).getByRole('button', { name: 'Delete it for good' }).boundingBox()
  await page.keyboard.press('Escape')
  await expect(dialog(page)).toHaveCount(0)
  // As if the button were under the pointer when the question comes.
  await give.press('Enter')
  await page.mouse.click((yes?.x ?? 0) + 5, (yes?.y ?? 0) + 5)
  await expect(dialog(page)).toBeVisible()
  expect(await all(page)).toEqual(before)
})

test('a copy is saved in a folder of this computer', async ({ page }) => {
  await open(page)
  await line(page, 'tasks.db').getByRole('button', { name: 'Save a copy…' }).click()
  const folder = dialog(page).getByRole('textbox', { name: 'Folder' })
  await expect(folder).toHaveValue('/home/user')
  await folder.fill('/home/user/Desktop')
  await folder.press('Enter') // opens it
  await expect(dialog(page).getByRole('group', { name: 'Folders in home/user/Desktop' })).toBeVisible()
  await folder.press('Enter') // and only this one ends the form
  await expect(page.getByText('Saved as /home/user/Desktop/tasks.db.')).toBeVisible()
  await expect(line(page, 'tasks.db')).toContainText('Being written')
})

test('what was deleted before it was sent comes back', async ({ page }) => {
  await open(page)
  await line(page, 'draft.md').getByRole('button', { name: 'Put back' }).click()
  await expect(line(page, 'draft.md')).toHaveCount(0) // sent
})

test('a list that grows all the time keeps the place and the focus', async ({ page }) => {
  await open(page)
  const button = line(page, 'tasks.db').getByRole('button', { name: 'Save a copy…' })
  await button.focus()
  await page.evaluate(() => {
    for (let n = 0; n < 2_000; n++) fake.changes.add('c_z3m5x7c2h6fq', `Photos/${n}.jpg`)
  })
  await expect(status(page)).toContainText('2,004 files not sent yet')
  await expect(button).toBeFocused()
  await expect(page.getByRole('list', { name: 'These are sent by themselves' }).getByRole('listitem')).toHaveCount(100)
})

for (const width of [1280, 900, 640, 400]) {
  test(`the list, its questions and the bar have room at ${width} pixels`, async ({ page }) => {
    await page.setViewportSize({ width, height: 700 })
    await open(page)
    await page.evaluate(() => {
      fake.changes.add('c_7yq4d2xj5mce', `Minutes/${'long name '.repeat(20)}.odt`, { state: 'failed', reason: { code: 'remote_error', message: 'x'.repeat(5_000), retryable: false } })
      fake.changes.add('c_7yq4d2xj5mce', 'nowhere/a.odt', { state: 'queued', reason: { code: 'path_not_found', message: 'the folder "nowhere" is not there', retryable: false } })
    })
    await expect(line(page, 'a.odt')).toContainText('Its folder is missing')
    expect(await tooWide(page)).toEqual([])
    for (const name of ['Another place…', 'Save a copy…', 'Give up…']) {
      await line(page, 'Week 52.md').getByRole('button', { name }).click()
      await expect(dialog(page)).toBeVisible()
      expect(await tooWide(page)).toEqual([])
      await page.keyboard.press('Escape')
      await expect(dialog(page)).toHaveCount(0)
    }
  })
}

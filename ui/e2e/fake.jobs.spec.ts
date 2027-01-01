import { expect, type Page, test } from '@playwright/test'

// The tenth of the questions in internal/jobs/join_test.go: can a person compare two folders, see what would happen before it does, and begin it with one
// button that says so? The words are those of docs/design/sync.md, section 9, and the engine is the fake one of src/fake/jobs.ts.

test('two folders are compared, and the plan says what the button does', async ({ page }) => {
  await page.goto('/?jobs=on')
  await page.getByRole('button', { name: 'Compare…' }).click()

  const dialog = page.getByRole('dialog', { name: /^Compare/ })
  await expect(dialog.getByRole('radio', { name: /gets what is new and changed\. Nothing is deleted there\.$/ })).toBeChecked()
  await dialog.getByRole('radio', { name: /^.+ becomes like .+\. What is only in .+ goes to the trash there\.$/ }).check()
  await expect(dialog.getByRole('group', { name: 'Which one is the original?' })).toBeVisible()
  await dialog.getByRole('button', { name: 'Compare', exact: true }).click()

  // The plan. Nothing has happened yet, and no button says less than what it does.
  await expect(page.getByText(/^\d+ new files?: copy (it|them) to /)).toBeVisible()
  const gone = page.getByText(/^\d+ files? (is|are) only in .+: delete (it|them) there$/)
  await expect(gone).toBeVisible()
  await expect(page.getByRole('button', { name: /^(Sync|OK|Go on anyway)$/ })).toHaveCount(0)
  const begin = page.getByRole('button', { name: /^Copy \d+ files? to .+, replace \d+ there and delete \d+ there$/ })
  await expect(begin).toBeEnabled()

  // Whoever leaves something out reads another number on the button.
  const before = await begin.textContent()
  await gone.click()
  await expect(page.getByRole('grid').getByRole('checkbox').first()).toBeVisible() // the rows are read when somebody opens them
  await page.getByRole('checkbox').last().uncheck()
  await expect(begin).not.toHaveText(before ?? '')

  await begin.click()
  await expect(page.getByRole('heading', { name: /^Done|need you$/ })).toBeVisible()
  await expect(page.getByRole('button', { name: /^Put back the \d+ deleted files? in / })).toBeVisible()
  await expect(page.getByRole('link', { name: /^Jobs/ })).toBeVisible()
})

// The rest is about real browsers: that the keys alone are enough, that the focus is never lost, that everything has room in a narrow window, and that a
// plan with very many rows stays quick.

interface Folder {
  children: Map<string, unknown>
}
declare const fake: {
  connections: { id: string; label: string; fails?: unknown; tree: Folder }[]
  jobs: { add: (asked: object) => unknown; addMany: (n: number, asked: object) => { shown: { job: string } }; pace: { folders: number; things: number; bytes: number } }
}

const backup = 'c_k3v7m2q9ab4x'

/** Files with two folders that differ. The engine is there by then. */
async function open(page: Page): Promise<void> {
  await page.goto('/?jobs=on')
  await expect(page.getByRole('row', { name: /^cover\.png/ }).first()).toBeVisible()
}

/** What is wider than the window, or than the dialog that it is in. A bar without a number has something in it that moves through its edge. */
const tooWide = (page: Page) =>
  page.evaluate(() => {
    const dialog = document.querySelector('dialog[open]')
    const edge = dialog?.getBoundingClientRect().right ?? innerWidth
    return [...(dialog ?? document.querySelector('main') ?? document).querySelectorAll('*')]
      .filter((each) => !each.closest('[role="grid"], [role="progressbar"]') && each.checkVisibility() && each.getBoundingClientRect().right > Math.min(edge, innerWidth) + 1 && each.getBoundingClientRect().width > 1)
      .map((each) => `${each.tagName} ${each.textContent?.slice(0, 40)}`)
  })

test('with the keys alone: two folders are compared, a file is left out, and the work begins', async ({ page }) => {
  await open(page)
  await page.getByRole('button', { name: 'Compare…' }).press('Enter')
  const dialog = page.getByRole('dialog', { name: /^Compare/ })
  await expect(dialog.getByRole('radio', { name: 'Album', exact: true })).toBeFocused()
  await page.keyboard.press('Tab')
  await expect(dialog.getByRole('radio', { name: /Nothing is deleted there\.$/ })).toBeFocused()
  await page.keyboard.press('ArrowDown')
  await expect(dialog.getByRole('radio', { name: /becomes like/ })).toBeChecked()
  await page.keyboard.press('Enter')

  // The page begins at its title, because the button that led here is gone.
  await expect(page.getByRole('heading', { level: 1, name: 'Album and Album (Backup server)' })).toBeFocused()
  const begin = page.getByRole('button', { name: 'Copy 9 files to Album (Backup server), replace 1 there and delete 4 there' })
  await expect(begin).toBeVisible()
  await page.getByRole('button', { name: /^4 files are only in/ }).press('Enter')
  const list = page.getByRole('grid', { name: /only in/ })
  await expect(list).toBeVisible()
  await page.keyboard.press('Tab') // “Get files back from …” is in the same line
  await page.keyboard.press('Tab')
  await expect(list).toBeFocused()
  await page.keyboard.press('ArrowDown')
  await page.keyboard.press('Space')
  await expect(page.getByRole('button', { name: 'Copy 9 files to Album (Backup server), replace 1 there and delete 3 there' })).toBeVisible()
  await expect(list).toBeFocused()
  await page.keyboard.press('Shift+F10')
  await page.getByRole('menuitem', { name: 'Take it in again' }).press('Enter')
  await expect(begin).toBeVisible()
  await expect(list).toBeFocused()

  await begin.press('Enter')
  await expect(page.getByRole('heading', { level: 1 })).toBeFocused()
  await expect(page.getByRole('heading', { name: 'Done', exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Put back the 4 deleted files in Album (Backup server)' }).press('Enter')
  await expect(page.getByText('4 things are on the way back.')).toBeVisible()
})

test('the arrow keys in a question choose an answer, and nothing happens before the button', async ({ page }) => {
  await open(page)
  await page.evaluate((id) => {
    const server = fake.connections.find((each) => each.id === id)?.tree
    const here = fake.connections.find((each) => each.id === 'local')?.tree
    for (const [tree, name, n] of [[here, 'few', 1], [server, 'many', 40]] as const) {
      const children = new Map(Array.from({ length: n }, (_, i) => [`f ${i}`, { kind: 'file', size: 5, mtime: '2026-01-02T03:04:05Z' }]))
      tree?.children.set(name, { kind: 'folder', mtime: null, trouble: {}, children })
    }
    fake.jobs.add({ name: 'Much', a: { connection: 'local', path: 'few' }, b: { connection: id, path: 'many' }, mode: 'mirror', leave_out: [], with_system_files: false, keep_both: false, may_delete: null, schedule: null, keep: null })
  }, backup)
  await page.getByRole('link', { name: 'Jobs' }).click()
  await page.getByRole('link', { name: 'Much' }).click()
  await page.getByRole('button', { name: 'Compare', exact: true }).click()
  const question = page.getByRole('region', { name: 'Very many files would be deleted' })
  await question.getByRole('radio', { name: /^Delete these 39 files/ }).focus()
  for (let n = 0; n < 3; n++) await page.keyboard.press('ArrowDown')
  await expect(question).toBeVisible()
  await expect(page.getByText(/^39 files are only in .+: delete them there$/)).toBeVisible()
  await question.getByRole('button', { name: /^Leave them in / }).press('Enter')
  await expect(question).toBeHidden()
  await expect(page.getByText(/^39 files are only in .+: they stay$/)).toBeVisible()
})

test('a run that waits for a password goes on by itself after the sign-in works', async ({ page }) => {
  await open(page)
  const fails = (why: unknown) =>
    page.evaluate(([id, next]) => {
      const server = fake.connections.find((each) => each.id === id)
      if (server) server.fails = next ?? undefined
    }, [backup, why])
  await fails(['remote_auth_failed', 'the server refused the password'])
  await page.getByRole('button', { name: 'Compare…' }).click()
  await page.getByRole('dialog').getByRole('button', { name: 'Compare', exact: true }).click()
  await expect(page.getByRole('heading', { name: 'The server refused the sign-in' })).toBeVisible()
  await expect(page.getByRole('link', { name: 'Jobs (1)' })).toBeVisible()
  await expect(page.getByRole('link', { name: 'Change the sign-in of “Backup server”' })).toBeVisible()
  await fails(null)
  await expect(page.getByRole('button', { name: 'Copy 9 files to Album (Backup server) and replace 1 there' })).toBeVisible()
  await expect(page.getByRole('link', { name: 'Jobs', exact: true })).toBeVisible()
})

/** Gives a server a name for which no button has room in one line, also with narrow letters, and that has a word without a place to break. */
const nameItLong = (page: Page) =>
  page.addInitScript((id) => {
    let made: typeof fake
    Object.defineProperty(window, 'fake', {
      configurable: true,
      get: () => made,
      set(value: typeof fake) {
        made = value
        for (const each of made.connections) if (each.id === id) each.label = 'Backup server of the whole family at nas-in-the-cellar.behind-the-washing-machine.example.com'
      },
    })
  }, backup)

for (const width of [320, 420, 760]) {
  test(`everything has room in a window of ${width} pixels`, async ({ page }) => {
    await page.setViewportSize({ width, height: 700 })
    await nameItLong(page)
    await open(page)
    await page.getByRole('button', { name: 'Compare…' }).click()
    expect(await tooWide(page)).toEqual([])
    const dialog = page.getByRole('dialog', { name: /^Compare/ })
    await dialog.getByRole('radio', { name: /becomes like/ }).check()
    await dialog.getByRole('button', { name: 'Compare', exact: true }).click()
    const begin = page.getByRole('button', { name: /^Copy 9 files/ })
    await expect(begin).toBeInViewport()
    await page.getByRole('button', { name: /^4 files are only in/ }).click()
    await expect(page.getByRole('row', { name: /^old 1/ })).toBeVisible()
    expect(await tooWide(page)).toEqual([])
    await page.getByRole('button', { name: 'Save as a job…' }).click()
    await expect(page.getByRole('dialog').getByText('Rights, owners and links are not copied.')).toBeVisible()
    await page.getByRole('dialog').getByText('More', { exact: true }).click()
    expect(await tooWide(page)).toEqual([])
    await page.getByRole('dialog').getByRole('textbox', { name: /^Name/ }).fill('Album')
    await page.getByRole('dialog').getByRole('button', { name: 'Save' }).click()
    await begin.click()
    await expect(page.getByRole('heading', { name: 'Done', exact: true })).toBeVisible()
    expect(await tooWide(page)).toEqual([])
    await page.getByRole('link', { name: 'All jobs' }).click()
    await expect(page.getByRole('list', { name: 'Jobs' }).getByRole('listitem')).toHaveCount(3)
    await expect(page.getByRole('link', { name: 'Album', exact: true })).toBeFocused()
    expect(await tooWide(page)).toEqual([])
  })
}

for (const width of [320, 760]) {
  test(`a question, the work, the report and the list have room for a long name in a window of ${width} pixels`, async ({ page }) => {
    await page.setViewportSize({ width, height: 700 })
    await nameItLong(page)
    await open(page)
    await page.evaluate((id) => {
      const children = new Map(Array.from({ length: 30 }, (_, i) => [`f ${i}`, { kind: 'file', size: 5, mtime: '2026-01-02T03:04:05Z' }]))
      fake.connections.find((each) => each.id === 'local')?.tree.children.set('none', { kind: 'folder', mtime: null, trouble: {}, children: new Map() })
      fake.connections.find((each) => each.id === id)?.tree.children.set('many', { kind: 'folder', mtime: null, trouble: {}, children })
      fake.jobs.add({ name: 'Empty', a: { connection: 'local', path: 'none' }, b: { connection: id, path: 'many' }, mode: 'mirror', leave_out: [], with_system_files: false, keep_both: false, may_delete: null, schedule: null, keep: null })
      fake.jobs.pace.things = 1
    }, backup)
    await page.getByRole('link', { name: 'Jobs' }).click()
    await page.getByRole('link', { name: 'Empty' }).click()
    await page.getByRole('button', { name: 'Compare', exact: true }).click()
    const question = page.getByRole('region', { name: 'The original is empty' })
    await expect(question.getByRole('button', { name: /^Get files back from many/ })).toBeVisible()
    await expect(question.getByRole('button', { name: /^Leave them in many/ })).toBeVisible()
    expect(await tooWide(page)).toEqual([])
    await question.getByRole('radio', { name: /^Delete these 30 files in many/ }).check()
    await page.getByRole('button', { name: /^Delete 30 files in many/ }).click()
    await expect(page.getByRole('list', { name: 'What it does now' }).getByText(/^Deletes in many/)).toBeVisible()
    expect(await tooWide(page)).toEqual([])
    await page.evaluate(() => (fake.jobs.pace.things = 1000))
    await expect(page.getByRole('button', { name: /^Put back the 30 deleted files in many/ })).toBeVisible()
    expect(await tooWide(page)).toEqual([])
    await page.getByRole('link', { name: 'All jobs' }).click()
    await expect(page.getByText(/^30 files deleted in many .+ on /)).toBeVisible()
    expect(await tooWide(page)).toEqual([])
  })
}

test('a plan with a million rows opens at once, and only its rows in sight are there', async ({ page }) => {
  await open(page)
  const job = await page.evaluate(
    (id) =>
      fake.jobs.addMany(1_000_000, { name: 'Everything', a: { connection: 'local', path: 'srv' }, b: { connection: id, path: 'all' }, mode: 'copy', leave_out: [], with_system_files: false, keep_both: false, may_delete: null, schedule: null, keep: null }).shown.job,
    backup,
  )
  await page.getByRole('link', { name: 'Jobs' }).click()
  await page.getByRole('link', { name: 'Everything' }).click()
  await expect(page).toHaveURL(new RegExp(`id=${job}`))
  await expect(page.getByRole('button', { name: 'Copy 1,000,000 files to all (Backup server)' })).toBeEnabled()
  await page.getByRole('button', { name: /^1,000,000 new files/ }).click()
  const list = page.getByRole('grid')
  await expect(list.getByRole('row', { name: /^file 000/ })).toBeVisible()
  await list.focus()
  for (let n = 0; n < 5; n++) await page.keyboard.press('End')
  expect(await list.getByRole('row').count()).toBeLessThan(80)
  await page.keyboard.press('Home')
  await list.getByRole('checkbox', { name: 'file 001.raw' }).first().uncheck()
  await expect(page.getByRole('button', { name: 'Copy 999,999 files to all (Backup server)' })).toBeVisible()
})

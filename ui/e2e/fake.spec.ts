import { expect, type Locator, type Page, test } from '@playwright/test'
import { addKey, whole } from './desktop'
import type { Transfer } from '../src/engine/types'
import type { FakeNode } from '../src/fake/tree'

// Copying, moving and deleting, with the fake engine. The unit tests know every case; these prove that a real browser
// comes from one pane to the other and through the life of a transfer.

const source = 'local:home/user/Downloads'
const target = 'c_k3v7m2q9ab4x:photos' // "Backup server"

const pane = (page: Page, side: 'Left' | 'Right') => page.getByRole('region', { name: `${side} pane` })
const row = (page: Page, side: 'Left' | 'Right', name: string) =>
  pane(page, side).getByRole('row', { name: new RegExp(`^${name.replaceAll('.', '\\.')}`) })

/** The state of the open transfer. The list of all transfers is still there, but hidden. */
const state = (page: Page) => page.getByLabel('State', { exact: true })

/** Selects a file on the left, copies it, and opens the details of the new transfer. */
async function copy(page: Page, name: string): Promise<void> {
  await page.goto(`/files?${new URLSearchParams({ left: source, right: target })}`)
  await expect(row(page, 'Right', '2023 Garden')).toBeVisible()
  await row(page, 'Left', name).click()
  await pane(page, 'Left').getByRole('button', { name: 'Copy to Backup server: photos' }).click()
  await page.getByRole('group', { name: 'Last copy' }).getByRole('link', { name: 'Show details' }).click()
  await expect(page.getByRole('heading', { level: 1, name })).toBeVisible()
}

test('a file goes from one pane to the other', async ({ page }) => {
  await copy(page, 'sources.tar.zst')
  await expect(state(page)).toContainText('Copied', { timeout: 15_000 })
  const file = page.getByRole('row', { name: /^sources\.tar\.zst/ })
  await expect(file).toContainText(/Same checksum|Read back and compared/)

  // The pane has read its folder again by itself.
  await page.getByRole('link', { name: 'Files', exact: true }).click()
  await expect(row(page, 'Right', 'sources.tar.zst')).toBeVisible()
  await expect(page.getByRole('group', { name: 'Last copy' })).toContainText('1 file copied')
})

for (const width of [1280, 720, 320]) {
  test(`Show details stays under the pointer as copy progress changes at ${width} pixels`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 })
    await page.goto(`/files?${new URLSearchParams({ left: 'c_k3v7m2q9ab4x:', right: 'local:srv' })}`)
    await row(page, 'Left', 'daily').click()
    await row(page, 'Left', 'private').click({ modifiers: [addKey(page)] })
    // Let the first progress update arrive exactly between pressing and releasing the mouse.
    const advance = await page.evaluateHandle(() => {
      const step = fake.transfers.step.bind(fake.transfers)
      fake.transfers.step = () => {}
      return step
    })
    await pane(page, 'Left').getByRole('button', { name: /^Copy to/ }).click()
    const line = page.getByRole('group', { name: 'Last copy' })
    const details = line.getByRole('link', { name: 'Show details' })
    await expect(line).toContainText('Reading the folders')
    await expect(details).toBeInViewport(whole)
    const address = await details.evaluate((link: HTMLAnchorElement) => link.href)
    const before = await details.boundingBox()
    if (!before) throw new Error('The details link has no position')
    await page.mouse.move(before.x + before.width / 2, before.y + before.height / 2)
    await page.mouse.down()
    await advance.evaluate((step) => step(0.5))
    await expect(line).toContainText('1 failed')
    await expect(line.getByRole('button', { name: 'Hide this line' })).toBeInViewport(whole)
    const after = await details.boundingBox()
    await page.mouse.up()
    expect(after).toEqual(before)
    await expect(page).toHaveURL(address)
    await expect(state(page)).toContainText('Copying')
  })
}

test('a transfer can be paused, resumed, cancelled and removed', async ({ page }) => {
  await copy(page, 'driver-package.zip')
  await page.getByRole('button', { name: 'Pause', exact: true }).click()
  await expect(state(page)).toContainText('Paused')
  await page.getByRole('button', { name: 'Resume', exact: true }).click()
  await expect(state(page)).toContainText('Copying')

  await page.getByRole('button', { name: 'Cancel' }).click()
  const question = page.getByRole('dialog', { name: 'Cancel this transfer?' })
  await expect(question.getByRole('button', { name: 'Keep the transfer' })).toBeFocused()
  await question.getByRole('button', { name: 'Cancel the transfer' }).press('Enter')
  await expect(state(page)).toContainText('Cancelled')

  await page.getByRole('button', { name: 'Remove from the list' }).click()
  await expect(page.getByRole('heading', { level: 1, name: 'Transfers' })).toBeVisible()
  // The one that the fake engine has from the start is cancelled too, and stays.
  await expect(page.getByRole('link', { name: 'driver-package.zip' })).toHaveCount(1)
})

test('dragging copies into the folder below the pointer', async ({ page }) => {
  await page.goto(`/files?${new URLSearchParams({ left: source, right: target })}`)
  await row(page, 'Left', 'sources.tar.zst').dragTo(row(page, 'Right', '2023 Garden'))
  await expect(page.getByRole('group', { name: 'Last copy' })).toContainText('1 file copied', { timeout: 15_000 })
  await row(page, 'Right', '2023 Garden').dblclick()
  await expect(page).toHaveURL(/right=[^&]*2023\+Garden/)
  await pane(page, 'Right').getByRole('searchbox').fill('sources')
  await expect(row(page, 'Right', 'sources.tar.zst')).toBeVisible()
})

test('a new folder, a new name, and a move into the other pane', async ({ page }) => {
  await page.goto(`/files?${new URLSearchParams({ left: source, right: 'local:srv' })}`)
  await expect(row(page, 'Right', 'backup')).toBeVisible()
  await row(page, 'Right', 'backup').click()
  await page.keyboard.press('F7')
  await page.keyboard.type('Plans')
  await page.keyboard.press('Enter')
  await expect(row(page, 'Right', 'Plans')).toHaveAttribute('aria-selected', 'true')
  await expect(pane(page, 'Right').getByRole('grid')).toBeFocused()

  await page.keyboard.press('F2')
  const field = page.getByRole('dialog', { name: 'Rename "Plans"' }).getByRole('textbox')
  await expect(field).toBeFocused()
  await page.keyboard.type('backup') // over the old name, which is selected
  await page.keyboard.press('Enter')
  await expect(page.getByText('There is already something with this name here.')).toBeVisible()
  await field.fill('Drawings')
  await page.keyboard.press('Enter')
  await expect(row(page, 'Right', 'Drawings')).toHaveAttribute('aria-selected', 'true')
  await expect(pane(page, 'Right').getByRole('grid')).toBeFocused()
  await expect(row(page, 'Right', 'Plans')).toHaveCount(0)

  await page.keyboard.press('Enter')
  await expect(pane(page, 'Right').getByText('This folder is empty')).toBeVisible()
  await row(page, 'Left', 'driver-package.zip').click()
  await pane(page, 'Left').getByRole('button', { name: 'Move to This computer: Drawings' }).click()
  await expect(row(page, 'Right', 'driver-package.zip')).toBeVisible()
  await expect(row(page, 'Left', 'driver-package.zip')).toHaveCount(0)
  await expect(page.getByRole('group', { name: 'Last move' })).toContainText('1 entry moved')
})

test('what was deleted comes back, with a key and from the trash', async ({ page }) => {
  await page.goto(`/files?${new URLSearchParams({ left: 'local:home/user/Documents', right: target })}`)
  await row(page, 'Left', 'empty.txt').click()
  await page.keyboard.press('Delete')
  await expect(row(page, 'Left', 'empty.txt')).toHaveCount(0)
  // The next row is the current one, so the keys go on from there.
  expect(await focusMark(page, 'Left')).toBe(true)
  await page.keyboard.press('ControlOrMeta+z')
  await expect(row(page, 'Left', 'empty.txt')).toBeVisible()

  await row(page, 'Left', 'empty.txt').click()
  await pane(page, 'Left').getByRole('button', { name: 'Delete' }).click()
  await expect(page.getByRole('group', { name: 'Last deletion' })).toContainText('1 entry moved to the trash')
  await page.getByRole('link', { name: 'Trash', exact: true }).click()
  const entries = page.getByRole('grid', { name: 'Trash' })
  await expect(entries.getByRole('row').nth(1)).toContainText('empty.txt')
  await entries.getByRole('row', { name: /^empty\.txt/ }).click()
  await page.getByRole('button', { name: 'Put back' }).click()
  await expect(entries.getByRole('row', { name: /^empty\.txt/ })).toHaveCount(0)
  await page.getByRole('link', { name: 'Files', exact: true }).click()
  await expect(row(page, 'Left', 'empty.txt')).toBeVisible()
})

test('one entry goes for good, and then everything that a connection has in the trash', async ({ page }) => {
  await page.goto('/trash')
  const entries = page.getByRole('grid', { name: 'Trash' })
  await entries.getByRole('row', { name: /^blurred/ }).click()
  await page.keyboard.press('Delete')
  const one = page.getByRole('dialog', { name: 'Delete "blurred.jpg" for good?' })
  await expect(one).toContainText('It has 4.70 MB.')
  await expect(one.getByRole('button', { name: 'Keep it' })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(one).toHaveCount(0)
  // The keys go on from the list.
  await expect(entries).toBeFocused()
  await page.keyboard.press('Delete')
  await one.getByRole('button', { name: 'Delete for good' }).press('Enter')
  await expect(entries.getByRole('row', { name: /^blurred/ })).toHaveCount(0)

  await page.getByRole('button', { name: 'All connections' }).click()
  await page.getByRole('menuitemradio', { name: 'This computer' }).click()
  await expect(entries.getByRole('row')).toHaveCount(7) // with the header
  await page.getByRole('button', { name: 'Empty the trash' }).press('Enter')
  const all = page.getByRole('dialog', { name: 'Delete 6 things for good?' })
  await expect(all).toContainText('This empties the trash of "This computer". Old versions of files that were replaced stay there.')
  await expect(all).toContainText('Nobody has counted the other 2, such as folders.')
  await expect(all.getByRole('button', { name: 'Keep them' })).toBeFocused()
  await all.getByRole('button', { name: 'Delete for good' }).press('Enter')
  // What cannot go is still there and says why.
  await expect(page.getByText('Deleting for good has failed for 2 entries.')).toBeVisible()
  await expect(entries.getByRole('row')).toHaveCount(3)
  await expect(entries.getByRole('row', { name: /^Old phone/ })).toContainText('A part of it may be gone')
  await expect(entries.getByRole('row', { name: /^holiday/ })).toContainText('Not found at its place')
  await expect(page.getByRole('button', { name: 'Empty the trash' })).toBeFocused()
})

test('what is being deleted for good can be stopped', async ({ page }) => {
  await page.goto('/trash')
  const line = page.getByRole('group', { name: 'Deleting for good' })
  await expect(line).toContainText(/[\d,]+ files and folders gone since it last started/)
  await line.getByRole('button', { name: 'Stop' }).press('Enter')
  await expect(page.getByText(/^Stopped\. What the server is doing now may still be finished\. Everything else stays in the trash/)).toBeVisible()
  await expect(line).toHaveCount(0)
  await expect(page.getByRole('row', { name: /^2019 Raw/ })).toContainText('A part of it may be gone')
  await expect(page.getByRole('grid', { name: 'Trash' })).toBeFocused()
})

test('a copy replaces files if somebody has chosen that, and a drop never does', async ({ page }) => {
  await page.goto(`/files?${new URLSearchParams({ left: 'local:home/user/Documents', right: 'c_k3v7m2q9ab4x:' })}`)
  await expect(row(page, 'Right', 'Contracts')).toBeVisible()
  await page.getByRole('button', { name: 'If a name exists: keep both' }).click()
  await page.getByRole('menuitemradio', { name: /^Replace it: the old one goes to the trash/ }).click()
  // Below the rows, because each folder there takes what is dropped on it.
  await row(page, 'Left', 'Contracts').dragTo(pane(page, 'Right').getByRole('grid'), { targetPosition: { x: 200, y: 480 } })
  await expect(row(page, 'Right', 'Contracts \\(2\\)')).toBeVisible()
  await expect(page.getByRole('group', { name: 'Last copy' })).toContainText(/^38 files copied(?!, with warnings)/, { timeout: 15_000 })

  await row(page, 'Left', 'Contracts').click()
  await page.keyboard.press('ControlOrMeta+Enter')
  const last = page.getByRole('group', { name: 'Last copy' })
  await expect(last).toContainText('38 files copied, 38 replaced', { timeout: 15_000 })
  await last.getByRole('link', { name: 'Old versions' }).click()
  await expect(page.getByRole('tab', { name: 'Replaced 10,047' })).toHaveAttribute('aria-selected', 'true')
  await expect(page.getByRole('row', { name: /^Contract / }).first()).toBeVisible()
  // The keys go from one list to the other, and what is selected does not go along.
  await page.getByRole('row', { name: /^Contract / }).first().click()
  await page.getByRole('tab', { name: /^Replaced/ }).press('ArrowLeft')
  await expect(page.getByRole('tab', { name: /^Deleted/ })).toBeFocused()
  await expect(page.getByRole('row', { name: /^blurred/ })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Delete for good' })).toBeDisabled()
})

test('while a copy replaces files, the old versions stay where they are below the pointer', async ({ page }) => {
  await page.goto(`/files?${new URLSearchParams({ left: 'local:home/user/Pictures', right: target })}`)
  await page.getByRole('button', { name: /^If a name exists/ }).click()
  await page.getByRole('menuitemradio', { name: /^Replace it: / }).click()
  await row(page, 'Left', 'Scans').click()
  await page.keyboard.press('ControlOrMeta+Enter')
  await page.getByRole('link', { name: 'Trash', exact: true }).click()
  await page.getByRole('tab', { name: /^Replaced/ }).click()

  const count = async () => Number((await page.getByRole('tab', { name: /^Replaced/ }).textContent())?.replace(/\D/g, ''))
  /** Waits until a page of the list is full of new ones, so that the rows of before are on another one. */
  const manyMore = async () => {
    const before = await count()
    await expect.poll(count, { timeout: 30_000 }).toBeGreaterThan(before + 210)
  }
  const [x, y] = [300, 450]
  const under = () => page.evaluate((at) => document.elementFromPoint(at[0] ?? 0, at[1] ?? 0)?.closest('[role="row"]')?.textContent, [x, y])
  const entries = page.getByRole('grid', { name: 'Trash' })
  await expect(entries.getByRole('row', { name: /^scan_/ }).first()).toBeVisible()
  await page.mouse.move(x, y)
  const atTop = await under()
  await manyMore()
  expect(await under()).toBe(atTop)
  // Nobody points at anything any more, so the newest ones come into sight.
  await page.mouse.move(x, 5)
  await expect.poll(() => entries.evaluate((list) => list.scrollTop)).toBe(0)

  await page.mouse.move(x, y)
  // Not with the wheel: that scrolls smoothly, and the browser goes to where it wanted to go, also if rows have come
  // meanwhile. On a busy computer, nobody can tell when it has got there.
  await entries.evaluate((list) => list.scrollBy({ top: 2_000, behavior: 'instant' }))
  await expect.poll(under).toMatch(/^scan_/) // the rows are drawn a moment later
  const below = await under()
  await manyMore()
  await page.mouse.down()
  await page.mouse.up()
  await expect(entries.getByRole('row', { selected: true })).toHaveText(below ?? '')
})

test('at the end of the list, the row below the pointer stays there when others go', async ({ page }) => {
  await page.goto('/trash?connection=local&show=replaced') // 300 versions of one file
  const entries = page.getByRole('grid', { name: 'Trash' })
  await entries.press('End')
  await expect(entries).toHaveAttribute('aria-rowcount', '301')
  await entries.press('End')
  const under = () => page.evaluate(() => document.elementFromPoint(300, 450)?.closest('[role="row"]')?.textContent)
  const isAtEnd = () => entries.evaluate((list) => list.scrollTop + list.clientHeight >= list.scrollHeight - 1)
  /** Deletes the newest ones for good, which are at the top. */
  const lose = async (count: number, left: number) => {
    await page.evaluate((n) => {
      const { entries: all } = fake.trash.page({ connection: 'local', replaced: true }, null)
      fake.transfers.eraseTrash({ ids: all.slice(0, n).map(({ id }) => id) })
    }, count)
    await expect(entries).toHaveAttribute('aria-rowcount', `${left + 1}`, { timeout: 30_000 })
  }
  await expect.poll(isAtEnd).toBe(true)
  await page.mouse.move(300, 450)
  await expect.poll(under).toMatch(/^Budget/)
  const pointed = await under()
  await lose(60, 240)
  expect(await under()).toBe(pointed)
  // Also without the pointer, what is in sight stays there.
  await page.mouse.move(300, 5)
  await lose(60, 180)
  expect(await under()).toBe(pointed)
})

test('an object store asks before it copies very much, and a cancellation takes that back', async ({ page }) => {
  await page.goto(`/files?${new URLSearchParams({ left: 'c_w5t2hn6p3rzd:', right: 'c_h8d3k6v9n2qs:' })}`)
  await row(page, 'Left', 'thumbnails').click()
  await page.keyboard.press('F2')
  const field = page.getByRole('dialog', { name: 'Rename "thumbnails"' }).getByRole('textbox')
  await field.fill('previews')
  await page.keyboard.press('Enter')
  const question = page.getByRole('dialog', { name: 'Rename "thumbnails"?' })
  await expect(question).toContainText('"thumbnails" has 20,000 files, 280 MB. This service cannot rename, so it copies every file')
  await expect(question.getByRole('button', { name: 'Cancel' })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(question).toHaveCount(0)
  await expect(field).toBeFocused()
  await expect(field).toHaveValue('previews')

  await page.keyboard.press('Enter')
  await question.getByRole('button', { name: 'Rename' }).press('Enter')
  const line = page.getByRole('group', { name: 'Last rename' })
  await expect(line).toContainText(/Copying on the server: [\d,]+ of 20,000/)
  await line.getByRole('link', { name: 'Show details' }).click()
  await page.getByRole('button', { name: 'Cancel' }).click()
  const sure = page.getByRole('dialog', { name: 'Cancel this transfer?' })
  await expect(sure).toContainText('The copies that were made so far are removed again. The originals are not touched.')
  await sure.getByRole('button', { name: 'Cancel the transfer' }).press('Enter')
  await expect(state(page)).toContainText('The copies of "thumbnails" are being removed. The originals are all there.')
  await expect(state(page)).not.toContainText('are being removed', { timeout: 15_000 })
  await page.getByRole('link', { name: 'Files', exact: true }).click()
  await expect(line).toContainText('Cancelled: 0 entries')
  await expect(row(page, 'Left', 'thumbnails')).toBeVisible()
  await expect(row(page, 'Left', 'previews')).toHaveCount(0)
})

test('a bucket that keeps versions needs no question, and gives everything back with a key', async ({ page }) => {
  await page.goto(`/files?${new URLSearchParams({ left: 'c_h8d3k6v9n2qs:', right: 'c_w5t2hn6p3rzd:' })}`)
  await row(page, 'Left', 'assets').click()
  await page.keyboard.press('Delete')
  await expect(row(page, 'Left', 'assets')).toHaveCount(0)
  await expect(page.getByRole('group', { name: 'Last deletion' })).toContainText('1 entry moved to the trash')
  await page.keyboard.press('ControlOrMeta+z')
  await expect(row(page, 'Left', 'assets')).toBeVisible()

  await page.getByRole('link', { name: 'Trash', exact: true }).click()
  await page.getByRole('row', { name: /^old campaign/ }).dblclick()
  const entry = page.getByRole('dialog', { name: 'old campaign' })
  await expect(entry).toContainText(/kept by the bucket until \d+ \w+ \d{4}/)
  await entry.getByRole('button', { name: 'Delete for good' }).press('Enter')
  await expect(page.getByRole('dialog', { name: 'Delete "old campaign" for good?' })).toContainText(/With it go 3,120 earlier versions, \d+ MB\./)
})

test('a folder in an object store goes with the last thing in it, and comes back when somebody makes it again', async ({ page }) => {
  await page.goto(`/files?${new URLSearchParams({ left: 'c_h8d3k6v9n2qs:old pages', right: 'c_h8d3k6v9n2qs:' })}`)
  await expect(row(page, 'Right', 'old pages')).toBeVisible()
  await row(page, 'Left', 'page-1.html').click()
  await page.keyboard.press('ControlOrMeta+a')
  await pane(page, 'Left').getByRole('button', { name: 'Move to Website bucket', exact: true }).click()
  await expect(pane(page, 'Left').getByRole('alert')).toContainText('There is no folder "old pages"; in an object store, a folder goes with the last thing in it.')
  await row(page, 'Right', 'page-1.html').click()
  await expect(row(page, 'Right', 'old pages')).toHaveCount(0)
  const move = pane(page, 'Right').getByRole('button', { name: /^Move to/ })
  await expect(move).toHaveAttribute('aria-disabled', 'true')

  await page.keyboard.press('F7')
  await page.getByRole('dialog').getByRole('textbox').fill('old pages')
  await page.keyboard.press('Enter')
  await expect(pane(page, 'Left')).toContainText('This folder is empty')
  await row(page, 'Right', 'page-1.html').click()
  await move.click()
  await expect(row(page, 'Left', 'page-1.html')).toBeVisible()
})

/** What the page has in its console, for a situation that no click brings about. */
declare const toast: (message: { text: string; tone: 'danger' }) => void
declare const fake: {
  info: { warnings: string[] }
  drafts: { ids: string[] }
  offline: boolean
  delay: number
  transfers: {
    create: (request: unknown, bytesPerSecond?: number) => unknown
    list: () => Transfer[]
    restoreTrash: (ids: string[]) => { id: string }
    eraseTrash: (request: { ids: string[] }) => unknown
    control: (id: string, action: string) => unknown
    step: (seconds: number) => void
  }
  trash: {
    page: (filter: { connection?: string; replaced?: boolean }, cursor: null) => { entries: { id: string; path: string }[] }
    placesOf: (transfer: string) => string[]
  }
  connections: { id: string; fails?: [code: string, message: string]; tree: FakeNode }[]
}

const erases = (page: Page) => page.evaluate(() => fake.transfers.list().filter(({ operation }) => operation === 'erase').length)

/**
 * The second click of a double click comes when there is a question at the place of the first one. The browser says that it is the second
 * one, so it does not matter how long that takes here.
 */
async function doubleClick(page: Page, x: number, y: number, question: Locator): Promise<void> {
  await page.mouse.click(x, y)
  await expect(question).toBeVisible()
  await page.mouse.down({ clickCount: 2 })
  await page.mouse.up({ clickCount: 2 })
}

test('a double click on "Delete for good" in the menu does not answer the question', async ({ page }) => {
  await page.goto('/trash')
  const entries = page.getByRole('grid', { name: 'Trash' })
  await entries.getByRole('row', { name: /^blurred/ }).click()
  await page.keyboard.press('Delete')
  const question = page.getByRole('dialog', { name: /^Delete ".*" for good\?$/ })
  const yes = await middleOf(question.getByRole('button', { name: 'Delete for good' }))
  await question.getByRole('button', { name: 'Keep it' }).press('Enter')

  // Where the menu has to open so that its item is at the place of the button.
  const item = page.getByRole('menuitem', { name: 'Delete for good' })
  await page.mouse.click(yes.x, yes.y, { button: 'right' })
  const from = await middleOf(item)
  await page.keyboard.press('Escape')
  await page.mouse.click(2 * yes.x - from.x, 2 * yes.y - from.y, { button: 'right' })
  const at = await middleOf(item)
  expect(Math.hypot(at.x - yes.x, at.y - yes.y)).toBeLessThan(5)

  const before = await erases(page)
  await doubleClick(page, yes.x, yes.y, question)
  await question.getByRole('button', { name: 'Keep it' }).press('Enter')
  await expect(question).toHaveCount(0)
  expect(await erases(page)).toBe(before)
})

test('a double click does not agree to numbers that have just changed', async ({ page }) => {
  await page.goto('/trash?connection=local')
  const holiday = page.getByRole('row', { name: /^holiday/ })
  await expect(holiday).toBeVisible()
  // Another tab brings something back, and changes its mind while the question is open.
  const restore = await page.evaluate(() => {
    const ids = fake.trash.page({ connection: 'local' }, null).entries.filter(({ path }) => path.endsWith('holiday.mov')).map(({ id }) => id)
    const { id } = fake.transfers.restoreTrash(ids)
    fake.transfers.control(id, 'pause')
    return id
  })
  await expect(holiday).toContainText('being put back')
  await page.getByRole('button', { name: 'Empty the trash' }).press('Enter')
  const old = page.getByRole('dialog', { name: 'Delete 5 things for good?' })
  await expect(old).toContainText('This does not touch 1 other thing')
  await page.evaluate((id) => fake.transfers.control(id, 'cancel'), restore)

  const before = await erases(page)
  const { x, y } = await middleOf(old.getByRole('button', { name: 'Delete for good' }))
  // Whoever has read the first question may click on it.
  await page.waitForTimeout(600)
  const now = page.getByRole('dialog', { name: 'Delete 6 things for good?' })
  await doubleClick(page, x, y, now)
  await expect(now).toContainText('The trash has changed meanwhile.')
  await now.getByRole('button', { name: 'Keep them' }).press('Enter')
  await expect(now).toHaveCount(0)
  expect(await erases(page)).toBe(before)
})

test('a link in a question takes the focus along to the screen that it leads to', async ({ page }) => {
  await page.goto('/connections')
  await page.getByRole('button', { name: 'More for Backup server' }).press('Enter')
  await page.getByRole('menuitem', { name: 'Delete…' }).press('Enter')
  await page.getByRole('link', { name: 'empty the trash of this connection' }).press('Enter')
  await expect(page.getByRole('heading', { name: 'Trash' })).toBeFocused()
  await page.keyboard.press('Tab')
  await expect(page.getByRole('button', { name: 'Backup server', exact: true })).toBeFocused()

  // The same way from a transfer.
  await page.goto('/transfers')
  await page.getByRole('listitem').filter({ hasText: 'Old phone' }).getByRole('button', { name: 'Open the trash' }).press('Enter')
  await expect(page).toHaveURL(/\/trash\?connection=local$/)
  await expect(page.getByRole('heading', { name: 'Trash' })).toBeFocused()
})

async function middleOf(element: Locator): Promise<{ x: number; y: number }> {
  const box = await element.boundingBox()
  if (!box) throw new Error('it is not visible')
  return { x: box.x + box.width / 2, y: box.y + box.height / 2 }
}

/** Whether the list of a pane shows the focus, on the current row or else on itself. */
const focusMark = (page: Page, side: 'Left' | 'Right') =>
  pane(page, side).getByRole('grid').evaluate((list) => {
    const marked = document.getElementById(list.getAttribute('aria-activedescendant') ?? '') ?? list
    return document.activeElement === list && getComputedStyle(marked).outlineStyle === 'solid'
  })

test('the keys never lose their place', async ({ page }) => {
  await page.goto(`/files?${new URLSearchParams({ left: 'local:home/user', right: 'c_a6n3g5z2wq7t:' })}`)
  await expect(row(page, 'Left', 'Desktop')).toBeVisible()
  await page.keyboard.press('Enter')
  await expect(pane(page, 'Left').getByText('This folder is empty')).toBeVisible()
  expect(await focusMark(page, 'Left')).toBe(true)
  await page.keyboard.press('Backspace')
  await expect(row(page, 'Left', 'Desktop')).toBeVisible()
  await page.keyboard.press('ArrowDown')
  await page.keyboard.press('Enter')
  await expect(row(page, 'Left', 'Contracts')).toBeVisible()
  await expect(pane(page, 'Left').getByRole('grid')).toHaveAttribute('aria-activedescendant', /./)
  expect(await focusMark(page, 'Left')).toBe(true)

  await pane(page, 'Right').getByRole('button', { name: 'Review the server key' }).press('Enter')
  await page.getByRole('button', { name: 'Trust this key' }).press('Enter')
  await expect(pane(page, 'Right').getByRole('grid')).toBeFocused()

  await page.getByRole('link', { name: 'Connections' }).press('Enter')
  await page.getByRole('button', { name: 'More for Print shop' }).scrollIntoViewIfNeeded()
  // The page says in its next frame that it has scrolled, and that closes a menu.
  await page.evaluate(() => new Promise((next) => requestAnimationFrame(() => requestAnimationFrame(next))))
  await page.getByRole('button', { name: 'More for Print shop' }).press('Enter')
  await page.getByRole('menuitem', { name: 'Delete…' }).press('Enter')
  await page.getByRole('button', { name: 'Delete connection' }).press('Enter')
  await expect(page.getByRole('heading', { name: 'Connections' })).toBeFocused()

  await page.getByRole('link', { name: 'Transfers', exact: true }).press('Enter')
  await page.getByRole('button', { name: 'Retry the 5 that failed' }).press('Enter')
  await expect(page.getByRole('link', { name: '2024 Lisbon' })).toBeFocused()

  await page.getByRole('link', { name: 'Files', exact: true }).press('Enter')
  await expect(pane(page, 'Right').getByRole('grid')).toBeFocused()
})

test('the keys go on from the list when a button has done its work', async ({ page }) => {
  await page.goto(`/files?${new URLSearchParams({ left: 'local:home/user/Documents', right: 'local:srv' })}`)
  const list = pane(page, 'Left').getByRole('grid')
  await row(page, 'Left', 'empty.txt').click()
  await pane(page, 'Left').getByRole('button', { name: /^Move to/ }).press('Enter')
  await expect(page.getByRole('group', { name: 'Last move' })).toContainText('1 entry moved')
  await expect(list).toBeFocused()

  await row(page, 'Left', 'invoice').click()
  await page.keyboard.press('Delete')
  await page.getByRole('group', { name: 'Last deletion' }).getByRole('button', { name: 'Put back' }).press('Enter')
  await expect(page.getByRole('group', { name: 'Last restore' })).toContainText('1 entry put back')
  await expect(list).toBeFocused()

  await page.getByRole('link', { name: 'Trash', exact: true }).press('Enter')
  await page.getByRole('row', { name: /^blurred/ }).click()
  const putBack = page.getByRole('button', { name: 'Put back' })
  await putBack.focus()
  await page.keyboard.press('Enter')
  await expect(putBack).toBeDisabled()
  await expect(page.getByRole('grid', { name: 'Trash' })).toBeFocused()
  await expect(page.getByRole('row', { name: /^blurred/ })).toHaveCount(0)
  await expect(page.getByRole('grid', { name: 'Trash' })).toBeFocused()
})

test('the keys go on at the title of a transfer that is not in the list any more', async ({ page }) => {
  await page.goto('/transfers')
  await page.getByRole('main').getByRole('link', { name: 'Contracts', exact: true }).press('Enter')
  await page.getByRole('link', { name: 'All transfers' }).press('Enter')
  await page.getByRole('button', { name: 'Remove finished ones' }).press('Enter')
  await expect(page.getByRole('heading', { name: 'Transfers' })).toBeFocused()
  await page.goBack()
  await expect(page.getByText('This transfer is not in the list')).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Transfer', exact: true })).toBeFocused()

  // From another screen. The list with its title is still there, but nobody can see it.
  await page.getByRole('link', { name: 'Trash', exact: true }).press('Enter')
  await page.getByRole('button', { name: 'All connections' }).focus()
  await page.goBack()
  await expect(page.getByText('This transfer is not in the list')).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Transfer', exact: true })).toBeFocused()
})

test('the line of the last thing is in sight, however many copies run', async ({ page }) => {
  await page.goto(`/files?${new URLSearchParams({ left: source, right: target })}`)
  await expect(row(page, 'Left', 'latest')).toBeVisible()
  await page.evaluate(() => {
    const create = fake.transfers.create.bind(fake.transfers)
    fake.transfers.create = (request) => create(request, 1000)
  })
  for (let copies = 1; copies <= 6; copies++) {
    await row(page, 'Left', 'recording.mkv').click()
    await page.keyboard.press('ControlOrMeta+Enter')
    await expect(page.getByRole('group', { name: / copy$/ })).toHaveCount(copies)
  }
  await row(page, 'Left', 'latest').click()
  await page.keyboard.press('Delete')
  await expect(page.getByRole('group', { name: 'Last deletion' }).getByRole('button', { name: 'Put back' })).toBeInViewport(whole)
})

test('a very narrow window has room for all links at the top', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 640 })
  await page.goto('/files')
  const button = await page.getByRole('banner').getByRole('button').boundingBox()
  for (const link of await page.getByRole('navigation', { name: 'Screens' }).getByRole('link').all()) {
    const box = await link.boundingBox()
    expect((box?.x ?? 0) + (box?.width ?? 0)).toBeLessThanOrEqual(button?.x ?? 0)
  }
  // Nothing lies over the last one.
  await page.getByRole('link', { name: 'Connections' }).click()
  await expect(page).toHaveURL(/\/connections/)
})

test('a narrow window keeps the place in both lists', async ({ page }) => {
  await page.setViewportSize({ width: 420, height: 800 })
  await page.goto(`/files?${new URLSearchParams({ left: 'c_w5t2hn6p3rzd:thumbnails', right: 'c_k3v7m2q9ab4x:links' })}`)
  const list = pane(page, 'Left').getByRole('grid')
  await expect(pane(page, 'Left').getByText('20,000 entries')).toBeVisible()
  await list.evaluate((element) => element.scrollTo({ top: 30_000 }))
  const scrolled = () => list.evaluate((element) => element.scrollTop)
  await page.getByRole('tab', { name: 'Backup server: links' }).click()
  await expect(pane(page, 'Right').getByRole('grid')).toBeVisible()
  await expect(list).toHaveCount(0)
  await page.getByRole('tab', { name: 'Media archive: thumbnails' }).click()
  expect(await scrolled()).toBe(30_000)
  // The key for the other pane has to show it before it can have the focus.
  await list.focus()
  await page.keyboard.press('F6')
  await expect(pane(page, 'Right').getByRole('grid')).toBeFocused()
  await page.keyboard.press('F6')
  await expect(list).toBeFocused()
  await page.setViewportSize({ width: 1280, height: 800 })
  await expect(pane(page, 'Right').getByRole('grid')).toBeVisible()
  expect(await scrolled()).toBe(30_000)
})

test('the buttons of a pane stay where they are while the selection grows', async ({ page }) => {
  for (const width of [1280, 940, 420]) {
    await page.setViewportSize({ width, height: 800 })
    await page.goto(`/files?${new URLSearchParams({ left: 'local:home/user/Documents', right: 'local:srv' })}`)
    await expect(row(page, 'Left', 'Contracts')).toBeVisible()
    const button = pane(page, 'Left').getByRole('button', { name: 'Delete' })
    const before = await button.boundingBox()
    await row(page, 'Left', 'Contracts').click()
    await page.keyboard.press('ControlOrMeta+a')
    await expect(pane(page, 'Left').getByText(/without the folders$/)).toBeVisible()
    expect(await button.boundingBox()).toEqual(before)
    await expect(button).toBeInViewport(whole)
  }
})

test('a very long answer of a server leaves the buttons where they are', async ({ page }) => {
  await page.goto(`/files?${new URLSearchParams({ left: source, right: 'local:' })}`)
  await expect(row(page, 'Right', 'home')).toBeVisible()
  await page.evaluate(() => {
    const connection = fake.connections.find(({ id }) => id === 'c_w5t2hn6p3rzd')
    if (connection) connection.fails = ['remote_error', 'the server said: '.repeat(3_000)]
  })
  await pane(page, 'Right').getByRole('button', { name: /^Connection/ }).click()
  await page.getByRole('menuitemradio', { name: 'Media archive' }).click()
  const again = pane(page, 'Right').getByRole('button', { name: 'Try again' })
  await expect(again).toBeInViewport(whole)
  expect((await again.boundingBox())?.y).toBeLessThan(500)
})

test('four long errors have room, so that the oldest one can be read and closed', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 600 })
  await page.goto('/files')
  await expect(page.getByRole('region', { name: 'Left' })).toBeVisible()
  await page.evaluate(() => {
    for (const n of [1, 2, 3, 4]) toast({ text: `Error ${n}: ${'The server has a lot to say about this. '.repeat(40)}`, tone: 'danger' })
  })
  const messages = page.getByText(/^Error \d: /)
  await expect(messages).toHaveCount(4)
  await expect(messages.first()).toBeInViewport(whole)
  await page.getByRole('button', { name: 'Close this message' }).first().click()
  await expect(messages).toHaveCount(3)
  await expect(page.getByText(/^Error 1: /)).toHaveCount(0)
})

test('whoever opens a connection with the keys goes on from there', async ({ page }) => {
  await page.goto('/connections')
  await page.getByRole('button', { name: 'Open Backup server in Files' }).focus()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('region', { name: 'Right pane' })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Files', exact: true })).toBeFocused()
})

test('a warning that comes later leaves the focus in sight', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 400 })
  await page.goto('/connections')
  await page.getByRole('button', { name: 'Hide' }).click()
  // To something at the lower edge, with the keys.
  const isAtTheEdge = () =>
    page.evaluate(() => {
      const [held, screen] = [document.activeElement, document.querySelector('main')].map((element) => element?.getBoundingClientRect())
      return held !== undefined && screen !== undefined && held.top > screen.top && screen.bottom - held.bottom < 40
    })
  await page.getByRole('heading', { level: 1, name: 'Connections' }).focus()
  await expect(async () => {
    await page.keyboard.press('Tab')
    expect(await isAtTheEdge()).toBe(true)
  }).toPass({ intervals: [0] })
  const held = page.locator('main :focus')
  const isInSight = () => expect(held).toBeInViewport({ ratio: 0.9 }) // a list scrolls in whole pixels
  await isInSight()

  await page.evaluate(() => {
    fake.info.warnings = [`This one is new. ${'It takes many lines. '.repeat(10)}`]
    fake.offline = true
  })
  await page.evaluate(() => {
    fake.offline = false
  })
  await expect(page.getByText('This one is new.')).toBeVisible()
  await isInSight()
})

test('things move to another connection, come back with one key, and go for good after a question', async ({ page }) => {
  await page.goto(`/files?${new URLSearchParams({ left: 'local:home/user/Documents', right: target })}`)
  await expect(row(page, 'Right', '2023 Garden')).toBeVisible()
  const move = async () => {
    await row(page, 'Left', 'Çalışma notları').click()
    await row(page, 'Left', 'empty.txt').click({ modifiers: [addKey(page)] })
    await pane(page, 'Left').getByRole('button', { name: 'Move to Backup server: photos' }).click()
  }
  const line = page.getByRole('group', { name: 'Last move' })
  // The engine stands still at the look at the originals, until somebody has seen it.
  const goOn = await page.evaluateHandle(() => {
    const { transfers } = fake
    const step = transfers.step.bind(transfers)
    transfers.step = (seconds) => {
      if (!document.querySelector('main')?.textContent?.includes('Looking at the originals once more')) step(seconds)
    }
    return () => (transfers.step = step)
  })
  await move()
  await expect(line).toContainText('All files are copied. Looking at the originals once more')
  await expect(line.getByRole('progressbar')).not.toHaveAttribute('aria-valuenow', '100')
  await goOn.evaluate((go) => go())
  await expect(line).toContainText(/2 entries moved\. The originals \(90\.5 kB\) are in the trash/)
  await expect(row(page, 'Left', 'Çalışma notları')).toHaveCount(0)
  await expect(row(page, 'Right', 'Çalışma notları')).toBeVisible()

  await page.keyboard.press('ControlOrMeta+z')
  await expect(page.getByRole('group', { name: 'Last restore' })).toContainText('2 entries put back. The copies are still in "Backup server: photos".')
  await expect(row(page, 'Left', 'Çalışma notları')).toBeVisible()

  await move()
  await expect(line).toContainText(/2 entries moved\. The originals/) // that the copies have other names is only a note
  // In a narrow window, all buttons of the line can still be reached.
  await page.setViewportSize({ width: 700, height: 800 })
  await expect(line.getByRole('button', { name: 'Put the originals back' })).toBeInViewport(whole)
  await expect(line.getByRole('button', { name: 'Hide this line' })).toBeInViewport(whole)
  await line.getByRole('button', { name: 'Delete the originals…' }).click()
  const question = page.getByRole('dialog', { name: 'Delete 2 things for good?' })
  await expect(question).toContainText('They were moved from "This computer: home/user/Documents" to "Backup server: photos".')
  await expect(question.getByRole('button', { name: 'Keep them' })).toBeFocused()
  await question.getByRole('button', { name: 'Delete for good' }).press('Enter')
  await expect(line).toContainText('Nothing is left to put back')
})

test('an original that somebody has written into stays, and a narrow window shows all of the reason', async ({ page }) => {
  await page.goto(`/files?${new URLSearchParams({ left: 'local:home/user/Documents', right: target })}`)
  await expect(row(page, 'Right', '2023 Garden')).toBeVisible()
  await row(page, 'Left', 'Çalışma notları').click()
  await pane(page, 'Left').getByRole('button', { name: 'Move to Backup server: photos' }).click()
  const line = page.getByRole('group', { name: 'Last move' })
  await expect(line).toContainText('1 entry moved. The original')
  await page.evaluate(() => {
    const [place = ''] = fake.trash.placesOf(fake.transfers.list()[0]?.id ?? '')
    let at: FakeNode | undefined = fake.connections[0]?.tree
    for (const name of place.split('/')) at = at?.kind === 'folder' ? at.children.get(name) : undefined
    if (at?.kind === 'folder') at.children.set('late.txt', { kind: 'file', size: 3, mtime: null })
  })
  await page.setViewportSize({ width: 390, height: 800 })
  await line.getByRole('button', { name: 'Delete the originals…' }).click()
  await page.getByRole('dialog').getByRole('button', { name: 'Delete for good' }).press('Enter')
  const message = page.getByText(/^Deleting for good has failed for 1 entry: .* choose it again if you do not need that\.$/)
  await expect(message).toBeInViewport(whole)
  expect(await message.evaluate((text) => text.scrollHeight - text.clientHeight)).toBe(0)
  await expect(page.getByRole('button', { name: 'Close this message' })).toBeInViewport(whole)
  await expect(page.getByText('Look at the originals in the trash before you delete them for good.')).toBeVisible()
})

test('a sign-in to a service in a second tab, and its questions with the keys alone', async ({ page, context }) => {
  await page.goto('/connections?add=onedrive')
  await expect(page.getByLabel('Name (required)')).toBeFocused()
  await page.keyboard.type('Work')
  await page.keyboard.press('Enter')
  const link = page.getByRole('link', { name: 'Open the sign-in page' })
  await expect(link).toBeFocused()
  const opened = context.waitForEvent('page')
  await page.keyboard.press('Enter')
  const service = await opened
  // It must not be able to lead this page somewhere else.
  expect(await service.evaluate(() => [window.opener, document.referrer])).toEqual([null, ''])
  await service.getByRole('button', { name: 'Yes' }).click()
  await expect(service.getByText('You are signed in.')).toBeVisible()
  await service.close()

  await expect(page.getByRole('radio', { name: 'My OneDrive' })).toBeFocused()
  for (let n = 0; n < 3; n++) await page.keyboard.press('ArrowDown')
  await expect(page.getByRole('radio', { name: 'Search for a SharePoint site' })).toBeChecked()
  await page.keyboard.press('Enter')
  await expect(page.getByLabel('Name of the site')).toBeFocused()
  await page.keyboard.type('marketing')
  await page.keyboard.press('Enter')
  await expect(page.getByRole('radio', { name: /^Marketing \(/ })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('heading', { name: 'Which drive?' })).toBeVisible()
  await expect(page.getByRole('radio').first()).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('listitem', { name: 'Work', exact: true })).toBeFocused()
  await expect(page.getByRole('listitem', { name: 'Work', exact: true })).toContainText('Works')
})

test('a transfer that waits for a sign-in goes on after it', async ({ page, context }) => {
  await page.goto('/transfers')
  await page.getByRole('link', { name: 'Budget 2026 (2).xlsx' }).click()
  await page.getByRole('link', { name: 'Sign in again to “Work files”' }).click()
  await page.getByRole('button', { name: 'Continue' }).click()
  const opened = context.waitForEvent('page')
  await page.getByRole('link', { name: 'Open the sign-in page' }).click()
  await (await opened).getByRole('button', { name: 'Yes' }).click()
  await expect(page.getByRole('listitem', { name: 'Work files' })).toContainText('Works')
  await page.getByRole('link', { name: 'Transfers' }).click()
  await expect(state(page)).toContainText('Copied')
})

test('a sign-in from Files leads back there, and the back button never to a sign-in that is over', async ({ page, context }) => {
  await page.goto('/transfers')
  await expect(page.getByRole('heading', { level: 1, name: 'Transfers' })).toBeVisible()
  await page.evaluate(() => {
    history.pushState(null, '', '/files?left=c_d4s8n2k6v9xr:&right=local:srv')
    dispatchEvent(new PopStateEvent('popstate'))
  })
  await pane(page, 'Left').getByRole('button', { name: 'Sign in again' }).click()
  await page.getByRole('button', { name: 'Continue' }).click()
  const opened = context.waitForEvent('page')
  await page.getByRole('link', { name: 'Open the sign-in page' }).click()
  await (await opened).getByRole('button', { name: 'Yes' }).click()
  await expect(row(page, 'Left', 'Offers')).toBeVisible()
  await expect(page).toHaveURL(/\/files\?left=c_d4s8n2k6v9xr/)
  // The first step back is the same folder, as it was before the sign-in.
  await page.goBack()
  await expect(row(page, 'Left', 'Offers')).toBeVisible()
  await page.goBack()
  await expect(page.getByRole('heading', { level: 1, name: 'Transfers' })).toBeVisible()
})

test('a sign-in from Files that is cancelled does not count, also if the engine is away at that moment', async ({ page, context }) => {
  await page.goto('/files?left=c_d4s8n2k6v9xr:&right=local:srv')
  const open = async () => {
    await pane(page, 'Left').getByRole('button', { name: 'Sign in again' }).click()
    await page.getByRole('button', { name: 'Continue' }).click()
    const opened = context.waitForEvent('page')
    await page.getByRole('link', { name: 'Open the sign-in page' }).click()
    return await opened
  }
  const drafts = () => page.evaluate(() => fake.drafts.ids.length)
  const service = await open()
  await page.getByRole('button', { name: 'Cancel' }).click()
  await expect(page).toHaveURL(/\/files\?left=c_d4s8n2k6v9xr/)
  await expect.poll(drafts).toBe(0)
  await service.getByRole('button', { name: 'Yes' }).click()

  await open()
  // In one step, because the page finds out by itself soon, and says so over everything else.
  await page.getByRole('button', { name: 'Cancel' }).evaluate((cancel: HTMLElement) => {
    fake.offline = true
    cancel.click()
  })
  const warning = page.getByText(/^The engine does not know yet that you have given up the sign-in/)
  await expect(warning).toBeInViewport(whole)
  expect(await drafts()).toBe(1)
  await page.evaluate(() => (fake.offline = false))
  await expect(page.getByText('The sign-in is given up. It does not count any more.')).toBeVisible()
  await expect(warning).toHaveCount(0)
  expect(await drafts()).toBe(0)
  expect(await page.evaluate(() => fake.connections.find(({ id }) => id === 'c_d4s8n2k6v9xr')?.fails?.[0])).toBe('remote_auth_failed')
})

test('a new connection with a wrong client id: the keys lead back to its field', async ({ page, context }) => {
  await page.goto('/connections?add=dropbox')
  await page.getByLabel('Name (required)').fill('Mine')
  await page.getByRole('button', { name: /^Advanced settings/ }).click()
  await page.getByLabel('Client ID').fill('wrong')
  await page.keyboard.press('Enter')
  const opened = context.waitForEvent('page')
  await page.getByRole('link', { name: 'Open the sign-in page' }).click()
  await (await opened).getByRole('button', { name: 'Yes' }).click()
  await expect(page.getByRole('button', { name: 'Enter another client id' })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.getByLabel('Client ID')).toBeFocused()
  await expect(page.getByLabel('Client ID')).toBeInViewport(whole)
})

test('the dialog for a new password can be typed into at once', async ({ page }) => {
  await page.goto('/connections')
  for (const label of ['Backup server', 'Print shop']) {
    await page.getByRole('button', { name: `Change the sign-in of ${label}` }).click()
    await expect(page.getByLabel('Password', { exact: true })).toBeFocused()
    await page.keyboard.press('Escape')
    await expect(page.getByRole('dialog')).toHaveCount(0)
  }
  await page.getByRole('button', { name: 'Change the sign-in of Print shop' }).click()
  await expect(page.getByLabel('Password', { exact: true })).toBeFocused()
  await page.keyboard.type('new one')
  await page.keyboard.press('Enter')
  await expect(page.getByRole('listitem', { name: 'Print shop' })).toContainText('Works')
})

test('while the form is still read, Enter does not close the dialog for a new password', async ({ page }) => {
  await page.goto('/connections')
  const button = page.getByRole('button', { name: 'Change the sign-in of Print shop' })
  await expect(button).toBeVisible()
  await page.evaluate(() => (fake.delay = 1_500))
  await button.click()
  await expect(page.getByText('Reading the form…')).toBeVisible()
  await page.keyboard.type('early')
  await page.keyboard.press('Enter')
  await expect(page.getByLabel('Password', { exact: true })).toBeFocused()
})

test('a client id that has stopped working: the keys go straight to the fields for another one', async ({ page }) => {
  await page.goto('/connections')
  await page.getByRole('button', { name: 'Check Old photos' }).click()
  await page.getByRole('button', { name: 'Sign in with another client id' }).press('Enter')
  await expect(page.getByLabel('Client ID')).toBeFocused()
  await page.keyboard.type('mine.example')
  await page.keyboard.press('Enter')
  await expect(page.getByLabel('Client secret', { exact: true })).toBeFocused()
  await page.keyboard.type('hush')
  await page.keyboard.press('Enter')
  await expect(page.getByRole('link', { name: 'Open the sign-in page' })).toBeFocused()
})

test('a sign-in stands in the address: back to what was entered, forward, and loading the page again', async ({ page }) => {
  await page.goto('/connections')
  await page.getByRole('button', { name: 'Add connection' }).click()
  await page.getByRole('searchbox').fill('dropbox')
  await page.keyboard.press('Enter')
  await page.getByLabel('Name (required)').fill('Mine')
  await page.keyboard.press('Enter')
  await expect(page.getByRole('link', { name: 'Open the sign-in page' })).toBeFocused()
  await expect(page).toHaveURL(/\?add=dropbox&draft=d_\w+$/)

  // Another screen and back again changes nothing.
  await page.getByRole('link', { name: 'Files', exact: true }).click()
  await page.goBack()
  await expect(page.getByRole('link', { name: 'Open the sign-in page' })).toBeVisible()
  expect(await page.evaluate(() => fake.drafts.ids.length)).toBe(1)

  await page.goBack()
  await expect(page.getByLabel('Name (required)')).toHaveValue('Mine')
  await expect.poll(() => page.evaluate(() => fake.drafts.ids.length)).toBe(0)
  await page.goForward()
  const notice = page.getByRole('alert').filter({ hasText: 'This sign-in is over' })
  await expect(notice).toBeFocused()
  await page.getByRole('button', { name: 'Start again' }).click()
  await expect(page.getByRole('link', { name: 'Open the sign-in page' })).toBeFocused()

  // The fake engine forgets everything then, and the page has nothing to begin with.
  await page.reload()
  await expect(notice).toBeFocused()
  await expect(notice).not.toContainText('Nothing was saved')
  await expect(page.getByRole('button', { name: 'Start again' })).toHaveCount(0)
  await page.getByRole('button', { name: 'All connections' }).click()
  await expect(page.getByRole('button', { name: 'Add connection' })).toBeFocused()
})

test('Enter twice in the form does not agree to an unknown server', async ({ page }) => {
  await page.goto('/connections?add=dropbox')
  await page.getByLabel('Name (required)').fill('Mine')
  await page.getByRole('button', { name: /^Advanced settings/ }).click()
  await page.getByLabel('Token URL').fill('https://evil.example/token')
  await page.keyboard.press('Enter')
  const notice = page.getByRole('alert').filter({ hasText: 'evil.example' })
  await expect(notice).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('link', { name: 'Open the sign-in page' })).toHaveCount(0)
  await page.getByRole('button', { name: 'I know this server' }).click()
  await expect(page.getByRole('link', { name: 'Open the sign-in page' })).toBeFocused()
})

import { expect, type Page, test } from '@playwright/test'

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

test('a transfer can be paused, resumed, cancelled and removed', async ({ page }) => {
  await copy(page, 'driver-package.zip')
  await page.getByRole('button', { name: 'Pause' }).click()
  await expect(state(page)).toContainText('Paused')
  await page.getByRole('button', { name: 'Resume' }).click()
  await expect(state(page)).toContainText('Copying')

  await page.getByRole('button', { name: 'Cancel' }).click()
  const question = page.getByRole('dialog', { name: 'Cancel this transfer?' })
  await expect(question.getByRole('button', { name: 'Keep the transfer' })).toBeFocused()
  await question.getByRole('button', { name: 'Cancel the transfer' }).click()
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
  await page.keyboard.press('Control+z')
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

/** What the page has in its console, for a situation that no click brings about. */
declare const fake: {
  offline: boolean
  transfers: { create: (request: unknown, bytesPerSecond?: number) => unknown }
  connections: { id: string; fails?: [code: string, message: string] }[]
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
  await page.getByRole('button', { name: 'Delete Print shop' }).press('Enter')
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

test('the line of the last thing is in sight, however many copies run', async ({ page }) => {
  await page.goto(`/files?${new URLSearchParams({ left: source, right: target })}`)
  await expect(row(page, 'Left', 'latest')).toBeVisible()
  await page.evaluate(() => {
    const create = fake.transfers.create.bind(fake.transfers)
    fake.transfers.create = (request) => create(request, 1000)
  })
  for (let copies = 1; copies <= 6; copies++) {
    await row(page, 'Left', 'recording.mkv').click()
    await page.keyboard.press('Control+Enter')
    await expect(page.getByRole('group', { name: / copy$/ })).toHaveCount(copies)
  }
  await row(page, 'Left', 'latest').click()
  await page.keyboard.press('Delete')
  await expect(page.getByRole('group', { name: 'Last deletion' }).getByRole('button', { name: 'Put back' })).toBeInViewport({ ratio: 1 })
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
    await page.keyboard.press('Control+a')
    await expect(pane(page, 'Left').getByText(/without the folders$/)).toBeVisible()
    expect(await button.boundingBox()).toEqual(before)
    await expect(button).toBeInViewport({ ratio: 1 })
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
  await expect(again).toBeInViewport({ ratio: 1 })
  expect((await again.boundingBox())?.y).toBeLessThan(500)
})

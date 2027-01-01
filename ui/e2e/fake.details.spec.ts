import { expect, type Page, test } from '@playwright/test'

// Names, notes, groups, servers and duplicates of saved connections, and the list above them, with the fake engine: that a real
// browser gets there with the keys alone, that the focus stays where the work is, and that all of it has room.

declare const fake: {
  connections: { id: string; label: string; note: string; groups: string[]; start: string; download_to: string }[]
}

const server = (page: Page, name: string) => page.getByRole('listitem', { name, exact: true })
const search = (page: Page) => page.getByRole('searchbox', { name: 'Search, or enter an address' })

/** Another program has changed something, also the note. A look at another order reads the list again. */
async function change(page: Page, label: string, details: { note: string; [name: string]: unknown }) {
  await expect(server(page, label)).toBeVisible()
  await page.evaluate(([name, rest]) => void Object.assign(fake.connections.find((each) => each.label === name) ?? {}, rest), [label, details] as const)
  for (const order of ['Name', 'Last used']) await page.getByRole('combobox', { name: 'Sort by' }).selectOption(order)
  await expect(page.getByText(details.note.slice(0, 10))).toBeVisible()
}

/** What is wider than the window, or than the screen that it is on. */
const tooWide = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll('main *, dialog[open], dialog[open] *')]
      .filter((each) => each.getBoundingClientRect().right > innerWidth + 1 && each.getBoundingClientRect().width > 1 && !each.closest('[role=tablist], [role=progressbar]'))
      .map((each) => `${each.tagName} ${each.textContent?.slice(0, 40)}`),
  )

test('with the keys alone: find a connection, change its note and groups, and make a second one', async ({ page }) => {
  await page.goto('/connections')
  await search(page).press('c')
  await page.keyboard.type('ellar')
  await expect(page.getByText('1 of 17 connections')).toBeVisible()
  await expect(search(page)).toBeFocused()

  const more = page.getByRole('button', { name: 'More for Backup server', exact: true })
  await more.press('Enter')
  await expect(page.getByRole('menuitem', { name: 'Change…' })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('textbox', { name: 'Name (required)' })).toBeFocused()
  await page.keyboard.press('Tab')
  await page.keyboard.press('ControlOrMeta+A')
  await page.keyboard.type('On the shelf')
  await page.keyboard.press('Enter')
  await page.keyboard.type('Two lines')
  await page.getByRole('textbox', { name: 'New group' }).press('A')
  await page.keyboard.type('ttic')
  // The first Enter makes the group, and the second one saves.
  await page.keyboard.press('Enter')
  await expect(page.getByRole('checkbox', { name: 'Attic' })).toBeChecked()
  await expect(page.getByRole('textbox', { name: 'New group' })).toBeFocused()
  await page.keyboard.press('Enter')
  // The search would hide it by now.
  await expect(server(page, 'Backup server')).toBeFocused()
  await expect(server(page, 'Backup server')).toContainText('On the shelf')
  await expect(search(page)).toHaveValue('')

  await more.press('Enter')
  await page.keyboard.press('ArrowDown')
  await page.keyboard.press('Enter')
  // The whole name is selected, so the first letter begins another one.
  await expect(page.getByRole('dialog', { name: 'Duplicate “Backup server”' })).toBeVisible()
  await page.keyboard.type('Attic')
  await page.keyboard.press('Enter')
  await expect(server(page, 'Attic')).toBeFocused()
  await expect(server(page, 'Attic').getByText('Works', { exact: true })).toBeVisible()

  // Escape gives the focus back to where it came from.
  await more.press('Enter')
  await page.keyboard.press('Escape')
  await expect(more).toBeFocused()
  await more.press('Enter')
  await page.keyboard.press('ArrowDown')
  await page.keyboard.press('Enter')
  await expect(page.getByRole('dialog')).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(more).toBeFocused()
})

test('with the keys alone: another server, its password, and the question about the files', async ({ page }) => {
  await page.goto('/connections?change=c_k3v7m2q9ab4x')
  await page.getByRole('textbox', { name: 'Server (required)' }).press('ControlOrMeta+A')
  await page.keyboard.type('nas.example.com')
  await page.keyboard.press('Enter')
  const password = page.getByLabel('Password', { exact: true })
  await expect(password).toBeFocused()
  await expect(page.getByText('This is another server, or another way to it. Enter the password again, so that it does not go to a stranger.')).toBeInViewport()
  await page.keyboard.type('secret one')
  await page.keyboard.press('Enter')
  const question = page.getByRole('dialog', { name: 'Are the same files there?' })
  await expect(question).toContainText('belong to this connection.')
  // Another Enter says nothing yet, and nothing that was typed is lost.
  await expect(question.getByRole('button', { name: 'Cancel' })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(question).toHaveCount(0)
  await expect(password).toBeFocused()
  await expect(password).toHaveValue('secret one')
  await page.keyboard.press('Enter')
  await question.getByRole('button', { name: 'Yes, the same files' }).press('Enter')
  await expect(page.getByRole('dialog', { name: 'Is this nas.example.com:22?' })).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(server(page, 'Backup server')).toContainText('backup@nas.example.com:22')
})

test('what was typed is still there after a look at another screen', async ({ page }) => {
  await page.goto('/connections?change=c_k3v7m2q9ab4x')
  const note = page.getByRole('textbox', { name: 'Note' })
  await note.fill('A long note')
  await page.getByRole('link', { name: 'Files', exact: true }).press('Enter')
  await expect(page.getByRole('region', { name: 'Right pane' })).toBeVisible()
  await page.getByRole('link', { name: 'Connections' }).press('Enter')
  await expect(note).toHaveValue('A long note')
})

test('a connection opens at its first folder, and at its beginning if that is gone', async ({ page }) => {
  await page.goto('/connections')
  await change(page, 'Backup server', { note: 'First folder', start: 'photos', download_to: '/home/user/Documents' })
  await change(page, 'Team documents', { note: 'Nowhere to go', start: 'gone' })
  const pane = (side: 'Left' | 'Right') => page.getByRole('region', { name: `${side} pane` })
  await page.getByRole('button', { name: 'Open Backup server in Files' }).click()
  await expect(pane('Right').getByRole('row', { name: /^2023 Garden/ })).toBeVisible()
  await expect(pane('Left').getByRole('row', { name: /^Contracts/ })).toBeVisible()

  await page.getByRole('link', { name: 'Connections' }).click()
  await page.getByRole('button', { name: 'Open Team documents in Files' }).click()
  await expect(pane('Right')).toContainText('The folder that should be shown first does not exist: gone.')
  await expect(pane('Right').getByRole('row', { name: /^Shared/ })).toBeVisible()
  await expect(pane('Left').getByRole('row', { name: /^Contracts/ })).toBeVisible()
  // The back button of the browser leads to the list, and not to the folder that is gone.
  await page.goBack()
  await expect(page.getByRole('heading', { name: 'Connections' })).toBeVisible()
  await page.goForward()

  // The list of the folder that is gone has the keys, and they go along to the one that is there.
  await pane('Right').getByRole('grid').focus()
  await page.keyboard.press('/')
  await page.keyboard.press('ControlOrMeta+A')
  await page.keyboard.type('gone')
  await page.keyboard.press('Enter')
  await expect(pane('Right')).toContainText('The folder that should be shown first does not exist: gone.')
  await expect(pane('Right').getByRole('row', { name: /^Shared/ })).toBeVisible()
  await expect(pane('Right').getByRole('grid')).toBeFocused()
})

test('a narrow window shows the connection that was opened, and not the folder for downloads', async ({ page }) => {
  await page.setViewportSize({ width: 500, height: 700 })
  await page.goto('/connections')
  await change(page, 'Backup server', { note: 'First folder', start: 'photos', download_to: '/home/user/Documents' })
  await page.getByRole('button', { name: 'Open Backup server in Files' }).click()
  await expect(page.getByRole('tab', { selected: true })).toHaveText('Backup server: photos')
  await expect(page.getByRole('row', { name: /^2023 Garden/ })).toBeVisible()
  await page.getByRole('tab', { name: 'This computer: Documents' }).click()
  await expect(page.getByRole('row', { name: /^Contracts/ })).toBeVisible()
})

for (const width of [360, 600, 900, 1280]) {
  test(`the list, the page and the dialog have room at ${width} pixels`, async ({ page }) => {
    await page.setViewportSize({ width, height: 700 })
    await page.goto('/connections')
    await change(page, 'Backup server', {
      label: `Backup ${'of everything '.repeat(6)}`.trim(),
      note: `${'word '.repeat(200)}\n${'x'.repeat(500)}`,
      groups: ['W'.repeat(50), 'Home', ...Array.from({ length: 8 }, (_, n) => `A group with a long name ${n}`)],
      start: 'p'.repeat(200),
    })
    const row = page.getByRole('listitem', { name: /^Backup of everything/ })
    await expect(row).toContainText('word word')
    expect(await tooWide(page)).toEqual([])
    await page.getByRole('switch', { name: 'Short rows' }).check()
    await expect(row).not.toContainText('word word')
    expect(await tooWide(page)).toEqual([])

    await row.getByRole('button', { name: /^More for/ }).click()
    expect(await tooWide(page)).toEqual([])
    await page.getByRole('menuitem', { name: 'Duplicate…' }).click()
    await page.getByRole('textbox', { name: 'Folder' }).fill('/')
    await expect(page.getByRole('dialog')).toContainText('the folder that is shown first')
    expect(await tooWide(page)).toEqual([])
    await page.keyboard.press('Escape')
    await row.getByRole('button', { name: /^More for/ }).click()
    await page.getByRole('menuitem', { name: 'Change…' }).click()
    await expect(page.getByRole('checkbox', { name: 'W'.repeat(50) })).toBeChecked()
    await page.getByRole('button', { name: /^More settings/ }).click()
    expect(await tooWide(page)).toEqual([])
    await page.getByRole('textbox', { name: 'Folder', exact: true }).fill('/')
    await page.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(page.getByRole('dialog', { name: 'Are the same files there?' })).toBeVisible()
    expect(await tooWide(page)).toEqual([])
  })
}

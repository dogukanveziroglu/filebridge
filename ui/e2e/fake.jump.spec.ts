import { expect, type Page, test } from '@playwright/test'

// Servers behind another SSH server, with the fake engine: that a real browser gets there with the keys alone, and that
// everything has room in a narrow window.

type Fake = { connections: { label: string; fails?: unknown }[] }
declare const fake: Fake

const through = (page: Page) => page.getByRole('combobox', { name: 'Reach it through' })

/** What is wider than the window, or than the screen that it is on. Tabs that have no room can be scrolled. */
const tooWide = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll('main *, dialog[open], dialog[open] *')]
      .filter((each) => each.getBoundingClientRect().right > innerWidth + 1 && each.getBoundingClientRect().width > 1 && !each.closest('[role=tablist]'))
      .map((each) => `${each.tagName} ${each.textContent?.slice(0, 40)}`),
  )

test('with the keys alone: a new server behind a new one, and both keys', async ({ page }) => {
  await page.goto('/connections?add=sftp')
  await expect(page.getByRole('textbox', { name: 'Name (required)' })).toBeFocused()
  await page.keyboard.type('Mail store')
  await page.getByRole('textbox', { name: 'Server (required)' }).focus()
  await page.keyboard.type('mail.internal.example')
  await through(page).focus()
  await page.keyboard.press('A') // for “Another server”; the focus goes on at once, and more letters would end up there
  const box = page.getByRole('group', { name: 'Server in between' })
  await expect(box.getByRole('textbox', { name: 'Server (required)' })).toBeFocused()
  await page.keyboard.type('bastion.example.com')
  await page.keyboard.press('Enter')
  await expect(box).toHaveCount(0)
  // The focus is where it goes on, and nothing was saved but the server in between.
  await expect(through(page)).toBeFocused()
  await expect(through(page).locator('option:checked')).toContainText('bastion.example.com')
  await expect(page.getByRole('list', { name: 'The way to this server' })).toContainText('bastion.example.com')

  await page.getByRole('button', { name: 'Save and check' }).press('Enter')
  const first = page.getByRole('dialog', { name: 'Is this bastion.example.com:22?' })
  await expect(first.getByRole('button', { name: 'Do not connect' })).toBeFocused()
  await first.getByRole('button', { name: 'Trust this key' }).press('Enter')
  const second = page.getByRole('dialog', { name: 'Is this mail.internal.example:22?' })
  // Enter twice does not approve the second server.
  await expect(second.getByRole('button', { name: 'Do not connect' })).toBeFocused()
  await expect(second).toContainText('through “bastion.example.com”')
  await second.getByRole('button', { name: 'Trust this key' }).press('Enter')
  const added = page.getByRole('listitem', { name: 'Mail store' })
  await expect(added).toContainText('Works')
  await expect(added).toBeFocused()
})

// A browser reports no change if somebody chooses what a list shows already.
test('instead of a way that was deleted meanwhile, the direct one can be chosen', async ({ page }) => {
  await page.goto('/connections?add=sftp')
  await page.getByRole('textbox', { name: 'Name (required)' }).fill('Inner')
  await page.getByRole('textbox', { name: 'Server (required)' }).fill('inner.example.com')
  await through(page).selectOption({ label: 'Backup server (backup@192.0.2.10:22)' })
  await page.evaluate(() => {
    fake.connections.splice(fake.connections.findIndex(({ label }) => label === 'Backup server'), 1)
    document.dispatchEvent(new Event('visibilitychange')) // the user comes back from another window
  })
  const deleted = page.getByText('This connection was deleted meanwhile.')
  await expect(deleted).toBeVisible()
  await through(page).focus()
  await page.keyboard.press('Home') // to the first one, which is the direct one
  await expect(deleted).toHaveCount(0)
  await expect(through(page).locator('option:checked')).toHaveText('Directly')
  await page.getByRole('button', { name: 'Save and check' }).click()
  await expect(page.getByRole('dialog', { name: 'Is this inner.example.com:22?' })).toBeVisible()
})

test('the way to the password of a jump server, and the focus afterwards', async ({ page }) => {
  await page.goto('/connections')
  const row = page.getByRole('listitem', { name: 'Customer files' })
  await row.getByRole('button', { name: 'Check Customer files' }).press('Enter')
  await expect(row).toContainText('The jump server “Old gateway” refused the sign-in')
  await row.getByRole('button', { name: 'Enter the password of “Old gateway”' }).press('Enter')
  await expect(page.getByRole('textbox', { name: 'Password' })).toBeFocused()
  await page.keyboard.type('right')
  await page.keyboard.press('Enter')
  await expect(row).toContainText('Works')
  await expect(row).toBeFocused()
})

/** Gives a connection another name before the page has read it. */
const rename = (page: Page, before: string, label: string) =>
  page.addInitScript(
    ([old, name]) => {
      let known: Fake
      Object.defineProperty(window, 'fake', {
        get: () => known,
        set: (made: Fake) => {
          known = made
          for (const each of made.connections) if (each.label === old && name !== undefined) each.label = name
        },
      })
    },
    [before, label],
  )

async function askToDelete(page: Page, name: string) {
  const more = page.getByRole('button', { name: `More for ${name}` })
  // A menu closes when the list below it is scrolled, so that comes first.
  await more.scrollIntoViewIfNeeded()
  await more.click()
  await page.getByRole('menuitem', { name: 'Delete…' }).click()
}

for (const width of [360, 320]) {
  // An import names a jump server after its address.
  for (const name of ['deploy@bastion.eu-west-1.corp.example.com:2222', 'a'.repeat(90)]) {
    test(`a long name has room in a window of ${width} pixels: ${name.slice(0, 12)}`, async ({ page }) => {
      await page.setViewportSize({ width, height: 640 })
      await rename(page, 'Old gateway', name)
      await page.goto('/connections')
      const repair = `Enter the password of “${name}”`
      for (const label of ['Customer files', name]) await page.getByRole('button', { name: `Check ${label}` }).click()
      await expect(page.getByRole('button', { name: 'Enter a new password' })).toBeVisible()
      await expect(page.getByRole('button', { name: repair })).toBeVisible()
      expect(await tooWide(page)).toEqual([])
      await askToDelete(page, name)
      await expect(page.getByRole('dialog', { name: `“${name}” is still needed` })).toBeVisible()
      expect(await tooWide(page)).toEqual([])
      await page.keyboard.press('Escape')
      await page.getByRole('button', { name: repair }).click()
      await expect(page.getByRole('dialog', { name: `Change the sign-in of “${name}”` }).getByLabel('Password', { exact: true })).toBeFocused()
      expect(await tooWide(page)).toEqual([])
      await page.keyboard.press('Escape')

      // The same button in a pane, and the link of a transfer.
      await page.getByRole('button', { name: 'Open Customer files in Files' }).click()
      await expect(page.getByRole('button', { name: repair })).toBeVisible()
      expect(await tooWide(page)).toEqual([])
      await page.getByRole('link', { name: 'Transfers', exact: true }).click()
      await page.getByRole('link', { name: 'Budget 2026.xlsx', exact: true }).click()
      await expect(page.getByRole('link', { name: repair })).toBeVisible()
      expect(await tooWide(page)).toEqual([])

      // Above a list that is there, the same button has a place of its own. The pane reads the folder by itself when it is shown.
      const refuse = (fails: unknown) =>
        page.evaluate(([label, reason]) => {
          for (const each of fake.connections) if (each.label === label) each.fails = reason
        }, [name, fails] as const)
      await refuse(undefined)
      await page.getByRole('link', { name: 'Files', exact: true }).click()
      const pane = page.getByRole('region', { name: 'Right pane' })
      await expect(pane.getByRole('row', { name: /^Orders/ })).toBeVisible()
      await expect(page.getByRole('button', { name: repair })).toHaveCount(0)
      await refuse(['remote_auth_failed', 'unable to authenticate'])
      await pane.getByRole('button', { name: 'Reload' }).click()
      await expect(pane.getByRole('heading', { name: 'This list is old or not complete' })).toBeVisible()
      await expect(page.getByRole('button', { name: repair })).toBeVisible()
      expect(await tooWide(page)).toEqual([])
    })
  }

  test(`nothing is wider than a window of ${width} pixels`, async ({ page }) => {
    await page.setViewportSize({ width, height: 640 })
    await page.goto('/connections')
    for (const name of ['Customer files', 'Measurements', 'Database server']) {
      await page.getByRole('button', { name: `Check ${name}` }).click()
    }
    await expect(page.getByRole('listitem', { name: 'Database server' }).getByRole('button', { name: 'Review the key' })).toBeVisible()
    await expect(page.getByRole('button', { name: 'Enter the password of “Old gateway”' })).toBeVisible()
    expect(await tooWide(page)).toEqual([])
    await page.getByRole('listitem', { name: 'Database server' }).getByRole('button', { name: 'Review the key' }).click()
    await expect(page.getByRole('dialog', { name: 'Is this db.internal.example:22?' })).toBeVisible()
    expect(await tooWide(page)).toEqual([])
    await page.getByRole('button', { name: 'Do not connect' }).click()
    await askToDelete(page, 'Office gateway')
    await expect(page.getByRole('dialog', { name: '“Office gateway” is still needed' })).toBeVisible()
    expect(await tooWide(page)).toEqual([])
    await page.keyboard.press('Escape')

    await page.goto('/connections?add=sftp')
    await through(page).selectOption({ label: 'Measurements (lab@results.lab.example:2222)' })
    await expect(page.getByRole('list', { name: 'The way to this server' })).toBeVisible()
    expect(await tooWide(page)).toEqual([])
    await through(page).selectOption({ label: 'Another server…' })
    const box = page.getByRole('group', { name: 'Server in between' })
    await box.getByRole('combobox', { name: 'Reach it through' }).selectOption({ label: 'Another server…' })
    await expect(box.getByRole('button', { name: 'Add this server' })).toHaveCount(2)
    expect(await tooWide(page)).toEqual([])
  })
}

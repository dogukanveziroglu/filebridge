import { expect, test } from '@playwright/test'
import { ask, lastCopy, left, open, right, watch } from './engine'

// Encrypted folders with the real engine at an SSH server: a new one, and one that rclone has made. TestEncryptedInBrowser in
// internal/acceptance runs this file, and opens the files at the server with rclone's own cipher in the end.

const row = (pane: ReturnType<typeof left>, name: string) => pane.getByRole('row', { name: new RegExp(`^${name.replaceAll('.', String.raw`\.`)}`) })

test('make an encrypted folder, open one of rclone, and copy past neither', async ({ page }) => {
  test.setTimeout(180_000)
  const problems = watch(page)
  await open(page)
  await expect(page).toHaveURL(/\/files\?/)
  const { origin } = new URL(page.url())
  const { home, server, password } = await ask<{ home: string; server: string; password: string }>('places')
  const show = (there: string) => page.goto(`${origin}/files?${new URLSearchParams({ left: `local:${home}`, right: `${server}:${there}` })}`)
  await show('')

  await test.step('a new one, whose password is shown once', async () => {
    await row(right(page), 'backup').click({ button: 'right' })
    await page.getByRole('menuitem', { name: 'New encrypted folder…' }).click()
    await page.getByRole('textbox', { name: 'Name (required)' }).fill('Vault')
    await page.keyboard.press('Enter')
    const shown = page.getByRole('group', { name: 'Password', exact: true })
    await expect(shown).toHaveText(/^([2-7A-Z]{5}-){4}[2-7A-Z]{5}$/)
    const secret = (await shown.textContent()) ?? ''
    await page.getByRole('checkbox', { name: 'I have saved it in a safe place' }).check()
    await page.getByRole('button', { name: 'Done' }).click()
    await expect(right(page).getByText('This folder is empty')).toBeVisible()
    await row(left(page), 'letter.txt').click()
    await left(page).getByRole('button', { name: /^Copy to/ }).click()
    await expect(row(right(page), 'letter.txt')).toBeVisible()
    await expect(lastCopy(page)).toContainText('1 file copied')
    const kept = await page.evaluate(() => JSON.stringify([Object.entries(localStorage), Object.entries(sessionStorage), history.state, location.href, document.cookie]))
    expect(kept).not.toContain(secret)
  })

  await test.step('what somebody else puts there is grey, and at the server everything is noise', async () => {
    await ask('put-something-else')
    await right(page).getByRole('button', { name: 'Reload' }).click()
    await expect(row(right(page), 'notes.txt')).toHaveAttribute('aria-disabled', 'true')
    await show('backup')
    await expect(row(right(page), 'Vault')).toContainText('encrypted, see “Vault”')
    await row(right(page), 'Vault').dblclick()
    await expect(row(right(page), 'notes.txt')).toBeVisible()
    await expect(row(right(page), 'letter.txt')).toHaveCount(0)
    await row(left(page), 'letter.txt').click()
    await left(page).getByRole('button', { name: /^Copy to/ }).click()
    await page.getByRole('dialog', { name: 'This folder is encrypted' }).getByRole('button', { name: 'Open “Vault”' }).press('Enter')
    await expect(row(right(page), 'letter.txt')).toBeVisible()
  })

  await test.step('one of rclone opens with its password, and with no other', async () => {
    await show('')
    await row(right(page), 'old').click({ button: 'right' })
    // The look has found out what it is.
    await expect(page.getByRole('menuitem', { name: /encrypted folder…$/ }).first()).toHaveText('Open as encrypted folder…')
    await page.getByRole('menuitem', { name: 'Open as encrypted folder…' }).click()
    const dialog = page.getByRole('dialog', { name: 'Open “old” as an encrypted folder' })
    const field = dialog.getByRole('textbox', { name: 'Password', exact: true })
    await field.fill('not this one')
    await field.press('Enter')
    await expect(dialog).toContainText('This is not its password, or a second password is missing. Nothing was changed.')
    await field.fill(password)
    await field.press('Enter')
    await expect(dialog).toContainText('It fits.')
    await expect(dialog.getByRole('definition').filter({ hasText: 'Günlük.txt' })).toBeVisible()
    await dialog.getByRole('button', { name: 'Open' }).click()
    await row(right(page), 'Günlük.txt').click()
    await right(page).getByRole('button', { name: /^Copy to/ }).click()
    await expect(row(left(page), 'Günlük.txt')).toBeVisible()
  })

  await test.step('a move into it copies, and says that the originals can still be read', async () => {
    const vault = page.getByRole('menuitemradio', { name: 'Vault' })
    await page.goto(`${origin}/files?${new URLSearchParams({ left: `${server}:backup`, right: `${server}:` })}`)
    await expect(row(right(page), 'old')).toBeVisible()
    await right(page).getByRole('button', { name: /^Connection/ }).click()
    await vault.click()
    await expect(row(right(page), 'letter.txt')).toBeVisible()
    await row(left(page), 'plan.txt').click()
    await left(page).getByRole('button', { name: /^Move to/ }).click()
    await expect(row(right(page), 'plan.txt')).toBeVisible()
    await expect(page.getByRole('group', { name: 'Last move' })).toContainText('1 entry moved')
    await expect(page.getByText(/^The originals are in the trash and can still be read there\./)).toBeVisible()
    await expect(row(left(page), 'plan.txt')).toHaveCount(0)
  })

  await test.step('a copy waits for the right password, and goes on with it', async () => {
    const id = await ask<string>('copy-with-a-wrong-password')
    await page.goto(`${origin}/transfers?${new URLSearchParams({ id })}`)
    await page.getByRole('link', { name: 'Enter another password for “Mistyped”' }).click()
    const dialog = page.getByRole('dialog', { name: 'Another password for “Mistyped”' })
    const field = dialog.getByRole('textbox', { name: 'Password', exact: true })
    await field.fill('not this one either')
    await field.press('Enter')
    await expect(dialog).toContainText('The encrypted folder cannot be used with this password')
    await field.fill(password)
    await field.press('Enter')
    await expect(dialog).toHaveCount(0)
    await expect(page.getByRole('listitem', { name: 'Mistyped', exact: true }).getByText('Works', { exact: true })).toBeVisible()
    await page.goto(`${origin}/transfers?${new URLSearchParams({ id })}`)
    await expect(page.getByRole('link', { name: 'Enter another password for “Mistyped”' })).toHaveCount(0)
    await expect(page.getByRole('region', { name: 'State' })).toContainText('Copied')
  })

  await test.step('both stand below their server', async () => {
    await page.getByRole('link', { name: 'Connections' }).click()
    for (const name of ['old', 'Vault']) {
      const line = page.getByRole('listitem', { name, exact: true })
      await expect(line).toContainText('encrypted')
      await page.getByRole('button', { name: `Check ${name}` }).click()
      await expect(line.getByText('Works', { exact: true })).toBeVisible()
    }
  })
  expect(problems).toEqual([])
})

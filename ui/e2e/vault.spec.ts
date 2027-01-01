import { expect, test } from '@playwright/test'
import { ask, lastCopy, left, open, watch } from './engine'

// A vault of Cryptomator with the real engine at an SSH server, made by the program of Cryptomator. TestVaultInBrowser in internal/acceptance runs this
// file, and sees in the end that nothing at the server has changed.

const row = (pane: ReturnType<typeof left>, name: string) => pane.getByRole('row', { name: new RegExp(`^${name.replaceAll('.', String.raw`\.`)}`) })
const shots = process.env['SHOTS']

for (const [colorScheme, width] of [['light', 1280], ['light', 400], ['dark', 1280], ['dark', 400]] as const) {
  const name = `Papers, ${colorScheme} and ${width} wide`
  const folder = `${colorScheme} ${width}` // each one has a vault of its own there
  test(`find a vault, open it, copy out of it and lock it, ${colorScheme} and ${width} wide`, async ({ browser }) => {
    test.setTimeout(180_000)
    const context = await browser.newContext({ colorScheme, viewport: { width, height: 800 } })
    const page = await context.newPage()
    const shot = async (what: string) => {
      if (shots) await page.screenshot({ path: `${shots}/real-${what}-${colorScheme}-${width}.png` })
    }
    const problems = watch(page)
    await open(page)
    await expect(page).toHaveURL(/\/files\?/)
    const { origin } = new URL(page.url())
    const { home, server, passphrase } = await ask<{ home: string; server: string; passphrase: string }>('places')
    const show = (there: string) => page.goto(`${origin}/files?${new URLSearchParams({ left: there, right: `local:${home}` })}`)

    await show(`${server}:${folder}`)
    await expect(left(page)).toContainText('This is a vault of Cryptomator')
    await shot('found')
    await left(page).getByRole('button', { name: 'Open it…' }).click()
    const dialog = page.getByRole('dialog', { name: `Open the vault “${folder}”` })
    const field = dialog.getByRole('textbox', { name: 'Passphrase' })
    await field.fill('not this one')
    await field.press('Enter')
    await expect(dialog).toContainText('This is not its passphrase')
    await shot('wrong')
    await field.fill(passphrase)
    await dialog.getByRole('textbox', { name: 'Name (required)' }).fill(name)
    await field.press('Enter')
    await expect(row(left(page), 'one byte')).toBeVisible()
    await shot('open')

    await row(left(page), 'one byte').click()
    await expect(left(page).getByRole('button', { name: 'Delete' })).toBeEnabled()
    await expect(left(page)).toContainText('Files you save here are encrypted.')
    await left(page).getByRole('button', { name: /^Copy to/ }).click()
    await expect(lastCopy(page)).toContainText('1 file copied')
    await row(left(page), 'one byte').dblclick()
    await expect(page.getByText('x', { exact: true })).toBeVisible()
    await shot('preview')
    await page.keyboard.press('Escape')

    await left(page).getByRole('button', { name: 'Lock' }).click()
    await expect(left(page)).toContainText('is locked')
    await expect(row(left(page), 'one byte')).toHaveCount(0)
    await shot('locked')
    await left(page).getByRole('button', { name: /^Unlock/ }).click()
    const unlock = page.getByRole('dialog', { name: `Unlock “${name}”` })
    await unlock.getByRole('textbox', { name: 'Passphrase' }).fill(passphrase)
    await unlock.getByRole('button', { name: 'Unlock' }).click()
    await expect(unlock).toHaveCount(0)
    await expect(page.getByRole('listitem', { name })).toContainText('Works')
    await shot('connections')
    await show(`${server}:${folder}`)
    // The backup beside it has the same prefix followed by a dot.
    await left(page).getByRole('row', { name: /^vault\.cryptomator(?:\s|$)/ }).click()
    await expect(left(page).getByRole('button', { name: 'Delete' })).toBeDisabled()
    await expect(left(page).getByRole('button', { name: 'New file' })).toBeDisabled()
    const kept = await page.evaluate(() => JSON.stringify([Object.entries(localStorage), Object.entries(sessionStorage), history.state, location.href, document.cookie]))
    expect(kept).not.toContain(passphrase)
    expect(problems).toEqual([])
    await context.close()
  })
}

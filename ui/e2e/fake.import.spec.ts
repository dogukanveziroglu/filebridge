import { expect, type Page, test } from '@playwright/test'
import { whole } from './desktop'

// Taking connections over from other programs, with the fake engine. The unit tests know every case; these prove that a
// real browser gets through it, also with the keys alone and in a narrow window.

/** What the page has in its console, for a situation that no click brings about. */
declare const fake: { imports: { changeFiles: () => void } }

const title = (page: Page, name: string) => page.getByRole('heading', { level: 1, name })

test('with the keys alone, from the button to the new connections', async ({ page }) => {
  await page.goto('/connections')
  await page.getByRole('button', { name: 'Import' }).press('Enter')
  // The focus is where it goes on, in every step.
  await expect(page.getByRole('button', { name: /^rclone/ })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('textbox', { name: 'Password of the rclone configuration' })).toBeFocused()
  await page.keyboard.type('nope')
  await page.keyboard.press('Enter')
  await expect(page.getByText('This password does not open the file.')).toBeVisible()
  const selected = () => page.evaluate(() => document.activeElement instanceof HTMLInputElement && (document.activeElement.selectionEnd ?? 0) - (document.activeElement.selectionStart ?? 0))
  await expect.poll(selected).toBe(4)
  await page.keyboard.type('open') // over the wrong one
  await page.keyboard.press('Enter')
  await expect(title(page, 'Import connections from rclone')).toBeFocused()

  await page.getByRole('checkbox', { name: 'photos' }).press('Space')
  await page.getByRole('textbox', { name: 'Password of old web host' }).pressSequentially('hunter2')
  await page.getByRole('button', { name: 'Import 10 connections' }).press('Enter')
  await expect(page.getByRole('group', { name: 'Imported connections' })).toBeFocused()
  await page.keyboard.press('Tab')
  await expect(page.getByRole('button', { name: 'Check all' })).toBeFocused()
  await expect(page.getByRole('listitem', { name: 'old web host' })).toContainText('Not used yet')
})

test('a key is asked for once, and the button stays in reach in a narrow window', async ({ page }) => {
  await page.setViewportSize({ width: 400, height: 640 })
  await page.goto('/connections?import=')
  await page.getByRole('button', { name: /^SSH/ }).click()
  await page.getByRole('textbox', { name: 'Passphrase of id_ed25519' }).fill('phrase')
  const button = page.getByRole('button', { name: 'Import 5 connections' })
  await expect(button).toBeInViewport(whole)
  // Nothing is wider than the window.
  const wide = await page.evaluate(() => [...document.querySelectorAll('main *')].filter((each) => each.scrollWidth > innerWidth).length)
  expect(wide).toBe(0)
  await button.click()
  await expect(page.getByRole('group', { name: 'Imported connections' })).toContainText('5 connections were imported')
})

test('a file from another place can be chosen', async ({ page }) => {
  await page.goto('/connections?import=')
  const chooser = page.waitForEvent('filechooser')
  await page.getByRole('button', { name: 'Choose a file…' }).click()
  await (await chooser).setFiles({ name: 'rclone.conf', mimeType: 'text/plain', buffer: Buffer.from('[nas]\ntype = sftp\n') })
  await expect(title(page, 'Import connections from rclone')).toBeVisible()
  await page.getByRole('searchbox').fill('server-200')
  await expect(page.getByRole('checkbox', { name: 'server-200' })).toBeInViewport()
  await expect(page.getByRole('checkbox', { name: 'server-100' })).toHaveCount(0)
})

// What has the focus must be in sight, and not below the bar with the button.
for (const size of [
  { width: 1280, height: 800 },
  { width: 360, height: 640 },
  { width: 320, height: 640 },
  { width: 320, height: 400 },
]) {
  test(`nothing covers the focus in a window of ${size.width} x ${size.height}`, async ({ page }) => {
    await page.setViewportSize(size)
    await page.goto('/connections?import=')
    await page.getByRole('button', { name: /^SSH/ }).click()
    await expect(title(page, 'Import connections from SSH')).toBeFocused()
    // The line at the bottom has its height once the numbers in it are known. The page does not scroll again for that.
    const line = page.getByRole('contentinfo')
    await expect(line.getByRole('link')).toHaveCount(2)
    await expect(line).not.toContainText('Reading')
    const covered = async (key: 'Tab' | 'Shift+Tab') => {
      const names: string[] = []
      const wrong: string[] = []
      // It begins before the form or behind it, and goes through all of it.
      for (let n = 0; n < 100; n++) {
        await page.keyboard.press(key)
        const look = () => page.evaluate(() => {
          const element = document.activeElement
          if (!element?.closest('form')) return null
          const { x, width, top, bottom } = element.getBoundingClientRect()
          const above = [top + 3, (top + bottom) / 2, bottom - 3].map((y) => document.elementFromPoint(x + width / 2, y)).find((other) => !element.contains(other))
          const seen = above === undefined
          const name = `${element.tagName} ${element.getAttribute('aria-label') ?? element.closest('li')?.getAttribute('aria-label') ?? element.textContent}`
          return { name: seen ? name : `${name}, from ${top} to ${bottom}, below ${above?.outerHTML.slice(0, 200)}`, seen }
        })
        let at = await look()
        // The page scrolls in its next frame, for which a busy computer can need a moment.
        for (let tries = 0; at?.seen === false && tries < 40; tries++) {
          await page.waitForTimeout(25)
          at = await look()
        }
        if (at === null && names.length > 0) break
        if (at === null) continue
        names.push(at.name)
        if (!at.seen) wrong.push(at.name)
      }
      expect(names.length).toBeGreaterThan(25)
      return wrong
    }
    expect(await covered('Tab')).toEqual([])
    // With an error, the bar is much higher.
    await page.evaluate(() => fake.imports.changeFiles())
    const button = page.getByRole('button', { name: /^Import \d+/ })
    await button.press('Enter') // in Safari on a Mac, a click gives the focus to no button
    await expect(page.getByRole('button', { name: 'Read it again' })).toBeInViewport(whole)
    await expect(button).toBeFocused()
    await expect(button).toBeInViewport(whole)
    await page.keyboard.press('Tab') // behind the last button
    expect(await covered('Shift+Tab')).toEqual([])
    expect(await covered('Tab')).toEqual([])
  })
}

test('something that is missing gets the focus and is in sight, also if the search has hidden it', async ({ page }) => {
  await page.goto('/connections?import=')
  await page.getByLabel('Files with the settings of another program').setInputFiles({ name: 'rclone.conf', mimeType: 'text/plain', buffer: Buffer.from('[]') })
  await page.getByRole('checkbox', { name: 'server-190' }).check()
  await page.getByRole('searchbox').fill('server-02')
  await expect(page.getByRole('checkbox', { name: 'server-190' })).toHaveCount(0)
  await page.getByRole('button', { name: /^Import \d+/ }).click()
  const field = page.getByRole('textbox', { name: 'Password of server-190' })
  await expect(field).toBeFocused()
  await expect(field).toBeInViewport(whole)
  // And so is what is wrong with it.
  await expect(page.locator(`[id="${await field.getAttribute('aria-describedby')}"]`)).toBeInViewport(whole)
})

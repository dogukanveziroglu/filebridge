import { expect, test } from '@playwright/test'

// The pause for everything, in a wide window and in a narrow one: with the keys alone, on each page, and back again. And the settings of the notifications.
for (const width of [1280, 360]) {
  test(`everything is paused and goes on, ${width} wide`, async ({ page }) => {
    await page.setViewportSize({ width, height: 720 })
    await page.goto('/')
    const start = page.getByRole('button', { name: 'Pause everything' })
    await start.focus()
    await page.keyboard.press('Enter')
    await page.getByRole('menuitem', { name: 'Pause everything until the morning (08:00)' }).press('Enter')
    const word = page.getByText(/^Everything is paused until .*08:00\. Transfers and comparisons wait/)
    await expect(word).toBeVisible()
    if (process.env['SHOTS']) await page.screenshot({ path: `${process.env['SHOTS']}/${width}-paused.png` })
    for (const name of ['Transfers', 'Connections']) {
      await page.getByRole('navigation', { name: 'Screens' }).getByRole('link', { name }).click()
      await expect(word).toBeVisible()
    }
    // Nothing is wider than the window.
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width)
    await page.getByRole('button', { name: 'Go on' }).press('Enter')
    await expect(word).toBeHidden()
    await expect(start).toBeVisible()

    await page.getByRole('button', { name: 'Settings' }).press('Enter')
    await page.getByRole('menuitem', { name: 'Notifications…' }).press('Enter')
    const needs = page.getByRole('radio', { name: 'Only what needs me' })
    await needs.click() // it is checked as soon as the engine has said so
    await expect(needs).toBeChecked()
    if (process.env['SHOTS']) await page.screenshot({ path: `${process.env['SHOTS']}/${width}-notifications.png` })
    await page.keyboard.press('Escape')
    await expect(page.getByRole('dialog')).toBeHidden()
  })
}

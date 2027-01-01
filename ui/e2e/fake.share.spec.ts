import { expect, type Page, test } from '@playwright/test'
import { clipboard, letCopy, whole } from './desktop'

// Links to files in S3, with the fake engine: that a real browser makes one with the keys alone, that no click makes one by
// accident, that the address is not lost, and that everything has room in a narrow window.

declare const fake: {
  links: { list: (connection: string | null, path: string | null) => { path: string }[] }
}

const website = 'c_h8d3k6v9n2qs'
const files = `/files?${new URLSearchParams({ left: `${website}:`, right: 'local:srv' })}`
const row = (page: Page, name: string) => page.getByRole('region', { name: 'Left pane' }).getByRole('row', { name: new RegExp(`^${name}`) })
const dialog = (page: Page) => page.getByRole('dialog')
const link = (page: Page) => dialog(page).getByRole('textbox', { name: 'Link' })
const count = (page: Page) => page.evaluate(() => fake.links.list(null, null).length)

/** What is wider than the window, or than the screen that it is on. */
const tooWide = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll('main *, dialog[open], dialog[open] *')]
      .filter((each) => each.getBoundingClientRect().right > innerWidth + 1 && each.getBoundingClientRect().width > 1 && !each.closest('[role=tablist]'))
      .map((each) => `${each.tagName} ${each.textContent?.slice(0, 40)}`),
  )

test('with the keys alone: a link from the menu to the clipboard, and into the list', { tag: '@clipboard' }, async ({ page, context }) => {
  await letCopy(context)
  await page.goto(files)
  await row(page, 'index.html').click()
  await page.keyboard.press('Shift+F10')
  await page.getByRole('menuitem', { name: 'Share…' }).press('Enter')
  await expect(dialog(page).getByRole('radio', { name: '1 day' })).toBeFocused()
  await page.keyboard.press('Enter')
  await page.keyboard.press('ArrowUp')
  await expect(dialog(page).getByRole('radio', { name: '1 hour' })).toBeChecked()
  const before = await count(page)
  await page.keyboard.press('Tab')
  await page.keyboard.press('Tab')
  await expect(dialog(page).getByRole('button', { name: 'Make link' })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(dialog(page).getByRole('button', { name: 'Copy link' })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(dialog(page)).toContainText('The link was copied.')
  expect(await clipboard(page)).toBe(await link(page).inputValue())
  expect(await count(page)).toBe(before + 1)
  await page.keyboard.press('Escape')
  await expect(page.getByRole('region', { name: 'Left pane' }).getByRole('grid')).toBeFocused()

  await page.getByRole('link', { name: 'Shared', exact: true }).press('Enter')
  await expect(page.getByRole('grid', { name: 'Shared' }).getByRole('row', { name: /^index\.html/ })).toContainText('Website bucket')
})

test('a click that was meant for the menu makes no link', async ({ page }) => {
  await page.goto(files)
  await row(page, 'press kit.zip').click({ button: 'right' })
  const before = await count(page)
  // As soon as the button is there, before anybody can have read the sentence. The page does it itself, because a slow computer is not so quick.
  const clicked = page.evaluate(
    () =>
      new Promise<void>((resolve) => {
        const observer = new MutationObserver(() => {
          const button = [...document.querySelectorAll('dialog[open] button')].find(({ textContent }) => textContent === 'Make link')
          if (!button) return
          observer.disconnect()
          setTimeout(() => {
            for (const detail of [1, 2]) button.dispatchEvent(new MouseEvent('click', { detail, bubbles: true, cancelable: true }))
            resolve()
          }, 50)
        })
        observer.observe(document.body, { childList: true, subtree: true, attributes: true })
      }),
  )
  await page.getByRole('menuitem', { name: 'Share…' }).click()
  const yes = dialog(page).getByRole('button', { name: 'Make link' })
  await clicked
  await expect(yes).not.toHaveAttribute('aria-busy')
  expect(await count(page)).toBe(before)
  await page.waitForTimeout(600)
  await yes.click()
  await expect(link(page)).toBeVisible()
})

test('the address waits for whoever has gone back in the browser, and is gone only with the dialog', async ({ page }) => {
  await page.goto('/trash')
  await page.getByRole('link', { name: 'Files', exact: true }).click()
  await page.evaluate((to) => window.history.replaceState(null, '', to) ?? window.dispatchEvent(new PopStateEvent('popstate')), files)
  await row(page, 'press kit.zip').click({ button: 'right' })
  await page.getByRole('menuitem', { name: 'Share…' }).click()
  await dialog(page).getByRole('button', { name: 'Make link' }).press('Enter')
  const address = await link(page).inputValue()
  await page.goBack()
  await expect(page.getByRole('heading', { name: 'Trash' })).toBeVisible()
  await expect(dialog(page)).toHaveCount(0)
  await page.goForward()
  await expect(link(page)).toHaveValue(address)
  await dialog(page).getByText('Close', { exact: true }).click()
  await expect(dialog(page)).toHaveCount(0)
})

for (const width of [1280, 900, 640, 400]) {
  test(`the dialog and the list have room at ${width} pixels`, async ({ page }) => {
    await page.setViewportSize({ width, height: 700 })
    await page.goto(files)
    await row(page, 'index.html').click({ button: 'right' })
    await page.getByRole('menuitem', { name: 'Share…' }).click()
    await expect(dialog(page).getByRole('radio', { name: '7 days' })).toBeVisible()
    expect(await tooWide(page)).toEqual([])
    await dialog(page).getByRole('button', { name: 'Make link' }).press('Enter')
    await expect(link(page)).toBeVisible()
    expect(await tooWide(page)).toEqual([])
    await expect(dialog(page).getByRole('button', { name: 'Copy link' })).toBeInViewport(whole)
    await page.keyboard.press('Escape')
    await page.getByRole('link', { name: 'Shared', exact: true }).click()
    await expect(page.getByRole('row', { name: /^press kit\.zip/ })).toBeVisible()
    await expect(page.getByRole('columnheader', { name: 'Works until' })).toBeVisible()
    expect(await tooWide(page)).toEqual([])
  })
}

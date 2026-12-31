import { expect, type Page, test } from '@playwright/test'

// Preview and details, with the fake engine: with the keys alone, in a window and beside the lists, in narrow windows, in light and dark, and
// with files that want to be a part of the page.

interface Node {
  size?: number
  content?: string | Uint8Array
  children: Map<string, Node>
}
declare const fake: { contents: { pause: number; asked: string[] }; connections: { id: string; tree: Node }[] }

const website = 'c_h8d3k6v9n2qs'
const files = `/files?${new URLSearchParams({ left: `${website}:`, right: 'local:home/user/Pictures' })}`
const pane = (page: Page, side: 'Left' | 'Right') => page.getByRole('region', { name: `${side} pane` })
const row = (page: Page, name: string, side: 'Left' | 'Right' = 'Left') => pane(page, side).getByRole('row', { name: new RegExp(`^${name}`) })
const dialog = (page: Page) => page.getByRole('dialog')
const beside = (page: Page) => page.getByRole('complementary', { name: 'Preview and details' })

/** What is wider than the window, or than the dialog that it is in. */
const tooWide = (page: Page) =>
  page.evaluate(() => {
    const edge = document.querySelector('dialog[open]')?.getBoundingClientRect().right ?? innerWidth
    return [...document.querySelectorAll('dialog[open], dialog[open] *')]
      .filter((each) => each.getBoundingClientRect().right > Math.min(edge, innerWidth) + 1 && each.getBoundingClientRect().width > 1)
      .map((each) => `${each.tagName} ${each.textContent?.slice(0, 40)}`)
  })

/** The colours of the middle of the picture, so that it was drawn. */
const drawn = (page: Page) =>
  page.evaluate(() => {
    const canvas = document.querySelector('canvas')
    const data = canvas?.getContext('2d')?.getImageData(canvas.width / 2, canvas.height - 2, 1, 1).data
    return data && [...data]
  })

test('with the keys alone: a preview, the next one, the details, and back to the row', async ({ page }) => {
  await page.goto(files)
  await row(page, 'index.html').click()
  await page.keyboard.press('F3')
  await expect(dialog(page)).toHaveAccessibleName('Preview: index.html')
  await expect(dialog(page).getByRole('region', { name: 'Text of index.html' })).toContainText('This is a line of index.html.')
  await page.screenshot({ path: 'node_modules/e2e-results/look-text.png' })
  await page.keyboard.press('Enter') // "Next" has the focus
  await expect(dialog(page)).not.toHaveAccessibleName('Preview: index.html')
  await page.keyboard.press('Escape')
  await expect(dialog(page)).toHaveCount(0)
  await expect(pane(page, 'Left').getByRole('grid')).toBeFocused()
  await page.keyboard.press('Alt+Enter')
  await expect(dialog(page)).toHaveAccessibleName(/^Details: /)
  await expect(dialog(page).getByRole('region', { name: 'General' })).toContainText('Place')
  await page.screenshot({ path: 'node_modules/e2e-results/look-details.png' })
})

test('beside the lists it follows the row, and only the last one of a quick walk is asked for', async ({ page }) => {
  await page.goto(`/files?${new URLSearchParams({ left: 'local:home/user/Pictures/2025 Mountains', right: 'local:srv' })}`)
  await row(page, 'IMG_00001.jpg').click()
  await page.keyboard.press('F3')
  await dialog(page).getByRole('button', { name: 'Keep it beside the lists' }).click()
  await expect(beside(page).getByRole('img', { name: 'Picture IMG_00001.jpg' })).toBeVisible()
  expect(await drawn(page)).toEqual([70, 130, 80, 255])
  await expect(pane(page, 'Left').getByRole('grid')).toBeFocused()
  await page.evaluate(() => void (fake.contents.asked.length = 0))
  for (let n = 0; n < 40; n++) await page.keyboard.press('ArrowDown')
  await expect(beside(page).getByRole('img', { name: 'Picture IMG_00041.jpg' })).toBeVisible()
  expect(await page.evaluate(() => fake.contents.asked.length)).toBeLessThan(8)
  await page.screenshot({ path: 'node_modules/e2e-results/look-beside.png' })
  // The keys get there and back again.
  await page.keyboard.press('F3')
  await expect(beside(page)).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(pane(page, 'Left').getByRole('grid')).toBeFocused()
  await page.keyboard.press('Alt+Enter')
  await expect(beside(page)).toContainText('/home/user/Pictures/2025 Mountains/IMG_00041.jpg')
  // It is there again when the page is loaded anew, and in a narrow window it makes room.
  await page.reload()
  await expect(beside(page)).toContainText('Choose something in the list to see what is known about it.')
  await page.setViewportSize({ width: 900, height: 700 })
  await expect(beside(page)).toHaveCount(0)
})

test('a file that wants to be a page is a text, whatever is in it', async ({ page }) => {
  await page.goto(files)
  await row(page, 'index.html').waitFor()
  await page.evaluate((id) => {
    const found = fake.connections.find((each) => each.id === id)?.tree.children.get('index.html')
    const evil = '</pre></dialog><style>*{display:none}</style><img src=x onerror="window.gone=1"><script>window.gone=2</script>\u202egnp.exe\n'
    if (found) found.content = evil + 'x'.repeat(200_000)
  }, website)
  await row(page, 'index.html').click()
  await page.keyboard.press('F3')
  const text = dialog(page).getByRole('region', { name: 'Text of index.html' })
  await expect(text).toContainText('</pre></dialog><style>*{display:none}</style><img src=x onerror="window.gone=1"><script>window.gone=2</script>\\u202egnp.exe')
  expect(await page.evaluate(() => 'gone' in window)).toBe(false)
  expect(await tooWide(page)).toEqual([])
})

test('a text that turns around at each letter does not hold up the page, and copying gives what is there', async ({ page }) => {
  await page.goto(files)
  await row(page, 'index.html').waitFor()
  await page.evaluate((id) => {
    const found = fake.connections.find((each) => each.id === id)?.tree.children.get('index.html')
    if (found) found.content = `one\n\n\ttwo ${'a long line '.repeat(1000)}\n${'\u05d0a'.repeat(80_000)}\nend`
  }, website)
  await row(page, 'index.html').click()
  await page.keyboard.press('F3')
  const text = dialog(page).getByRole('region', { name: 'Text of index.html' })
  await expect(text).toBeVisible()
  const [longest, isSame] = await text.evaluate((element) => {
    getSelection()?.selectAllChildren(element)
    return [Math.max(...[...element.childNodes].map((each) => each.textContent?.length ?? 0)), getSelection()?.toString() === element.textContent]
  })
  expect(longest).toBeLessThanOrEqual(4096)
  expect(isSame).toBe(true)
  expect(await tooWide(page)).toEqual([])
})

for (const scheme of ['light', 'dark'] as const) {
  test(`in a narrow window everything has room, in ${scheme} colours`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: scheme })
    await page.setViewportSize({ width: 360, height: 640 })
    await page.goto(files)
    await row(page, 'index.html').click()
    for (const key of ['F3', 'Alt+Enter']) {
      await page.keyboard.press(key)
      await expect(dialog(page)).toContainText(key === 'F3' ? 'in UTF-8' : 'Permissions'.toLowerCase())
      expect(await tooWide(page)).toEqual([])
      await expect(dialog(page).getByRole('button', { name: 'Keep it beside the lists' })).toHaveCount(0)
      await expect(dialog(page).getByRole('button', { name: 'Next' })).toBeInViewport()
      await page.screenshot({ path: `node_modules/e2e-results/look-narrow-${scheme}-${key === 'F3' ? 'preview' : 'details'}.png` })
      await page.keyboard.press('Escape')
      await expect(dialog(page)).toHaveCount(0)
    }
  })
}

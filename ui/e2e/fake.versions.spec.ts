import { expect, type Page, test } from '@playwright/test'

// Old versions of files, with the fake engine: that the keys alone are enough, that the focus is never lost, that a save which takes
// long is not ended by accident, that everything has room in a narrow window, and that the longest list works.

interface Node {
  earlier?: number
  children: Map<string, Node>
}
declare const fake: { versions: { pause: number }; connections: { id: string; download_to: string; tree: Node }[] }

const website = 'c_h8d3k6v9n2qs'
const files = `/files?${new URLSearchParams({ left: `${website}:`, right: 'local:home/user/Downloads' })}`
const pane = (page: Page, side: 'Left' | 'Right') => page.getByRole('region', { name: `${side} pane` })
const row = (page: Page, name: string, side: 'Left' | 'Right' = 'Left') => pane(page, side).getByRole('row', { name: new RegExp(`^${name}`) })
const dialog = (page: Page) => page.getByRole('dialog', { name: /^Old versions of/ })
const lines = (page: Page) => dialog(page).getByRole('list', { name: 'Versions' }).getByRole('listitem')
const save = (page: Page, n: number) => lines(page).nth(n).getByRole('button', { name: /^Save to this computer/ })
const stop = (page: Page) => dialog(page).getByRole('button', { name: 'Stop' })
const pause = (page: Page, ms: number) => page.evaluate((next) => void (fake.versions.pause = next), ms)

/** What is wider than the window, or than the dialog that it is in. */
const tooWide = (page: Page) =>
  page.evaluate(() => {
    const edge = document.querySelector('dialog[open]')?.getBoundingClientRect().right ?? innerWidth
    return [...document.querySelectorAll('dialog[open], dialog[open] *')]
      .filter((each) => each.getBoundingClientRect().right > Math.min(edge, innerWidth) + 1 && each.getBoundingClientRect().width > 1)
      .map((each) => `${each.tagName} ${each.textContent?.slice(0, 40)}`)
  })

async function open(page: Page, name = 'index.html'): Promise<void> {
  await row(page, name).click({ button: 'right' })
  await page.getByRole('menuitem', { name: 'Old versions…' }).click()
  await expect(lines(page).first()).toBeVisible()
}

test('with the keys alone: a version is saved, stopped, and saved in another folder', async ({ page }) => {
  await page.goto(files)
  await row(page, 'index.html').click()
  await page.keyboard.press('Shift+F10')
  await page.getByRole('menuitem', { name: 'Old versions…' }).press('Enter')
  await expect(lines(page)).toHaveCount(15)
  await save(page, 1).focus()
  await page.keyboard.down('Enter')
  await expect(lines(page).nth(1)).toContainText('Saved as “/home/user/Downloads/index (')
  await expect(save(page, 1)).toBeFocused()
  // Who holds the key for longer than a small version takes wants it once.
  for (let n = 0; n < 5; n++) {
    await page.keyboard.down('Enter')
    await expect(save(page, 1)).not.toHaveAttribute('aria-busy')
  }
  await page.keyboard.up('Enter')
  await expect(row(page, 'index \\(', 'Right')).toHaveCount(1)

  await pause(page, 60_000)
  await page.keyboard.press('Enter')
  await page.keyboard.press('Tab')
  await expect(stop(page)).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(lines(page).nth(1)).toContainText('Stopped.')
  await expect(save(page, 1)).toBeFocused()
  await pause(page, 0)

  await dialog(page).getByRole('button', { name: 'Choose another folder' }).press('Enter')
  const choice = page.getByRole('dialog', { name: 'Save old versions in another folder' })
  await expect(choice.getByRole('textbox', { name: 'Folder' })).toBeFocused()
  await page.keyboard.press('ControlOrMeta+a')
  await page.keyboard.type('/srv')
  await page.keyboard.press('Enter')
  await expect(choice.getByRole('button', { name: 'backup' })).toBeVisible()
  await page.keyboard.press('Enter')
  await expect(choice).toHaveCount(0)
  await expect(dialog(page).getByRole('button', { name: 'Choose another folder' })).toBeFocused()
  await save(page, 1).press('Enter')
  await expect(lines(page).nth(1)).toContainText('Saved as “/srv/index (')
  await page.keyboard.press('Escape')
  await expect(dialog(page)).toHaveCount(0)
  await expect(pane(page, 'Left').getByRole('grid')).toBeFocused()
})

test('a save that takes long ends neither with Escape nor with the back button, and what it says waits', async ({ page }) => {
  await page.clock.install() // so that this computer can be as slow as it wants
  await page.goto('/trash')
  await page.getByRole('link', { name: 'Files', exact: true }).click()
  await page.evaluate((to) => window.history.replaceState(null, '', to) ?? window.dispatchEvent(new PopStateEvent('popstate')), files)
  await open(page)
  await pause(page, 60_000)
  await save(page, 2).click()
  await page.keyboard.press('Escape')
  await page.keyboard.press('Escape')
  await expect(stop(page)).toBeFocused()
  await page.goBack()
  await expect(page.getByRole('heading', { name: 'Trash' })).toBeVisible()
  await expect(dialog(page)).toHaveCount(0)
  const isSaved = () =>
    page.evaluate(() => {
      const root = fake.connections.find(({ id }) => id === 'local')?.tree
      const folder = ['home', 'user', 'Downloads'].reduce((node, name) => node?.children.get(name), root)
      return [...(folder?.children.keys() ?? [])].some((name) => name.startsWith('index ('))
    })
  expect(await isSaved()).toBe(false)
  await expect
    .poll(async () => {
      await page.clock.fastForward(60_000)
      return isSaved()
    })
    .toBe(true)
  await page.goForward()
  await expect(lines(page).nth(2)).toContainText('Saved as “/home/user/Downloads/index (')
  await page.keyboard.press('Escape')
  await expect(dialog(page)).toHaveCount(0)
})

for (const width of [1280, 900, 640, 400]) {
  test(`the dialog has room at ${width} pixels, also for an error and what it leads to`, async ({ page }) => {
    await page.setViewportSize({ width, height: 700 })
    await page.goto(files)
    await open(page)
    expect(await tooWide(page)).toEqual([])
    await pause(page, 60_000)
    await save(page, 14).click()
    // What appears below the last row in sight is in sight too.
    await expect(stop(page)).toBeInViewport({ ratio: 0.95 })
    expect(await tooWide(page)).toEqual([])
    await stop(page).click()
    await expect(lines(page).nth(14)).toContainText('Stopped.')
    await pause(page, 0)
    await page.evaluate((id) => {
      const bucket = fake.connections.find((each) => each.id === id)
      if (bucket) bucket.download_to = `/home/user/${'a folder that nobody has made '.repeat(4)}`
    }, website)
    await save(page, 14).click()
    await expect(lines(page).nth(14).getByRole('button', { name: 'Choose a folder' })).toBeInViewport({ ratio: 0.95 })
    expect(await tooWide(page)).toEqual([])
    await lines(page).nth(14).getByRole('button', { name: 'Choose a folder' }).click()
    await expect(page.getByRole('button', { name: 'Use this folder' })).toBeInViewport({ ratio: 0.95 })
    expect(await tooWide(page)).toEqual([])
  })
}

test('the last one of 1,000 versions can be saved', async ({ page }) => {
  await page.goto(files)
  await expect(row(page, 'index.html')).toBeVisible()
  await page.evaluate((id) => {
    const file = fake.connections.find((each) => each.id === id)?.tree.children.get('index.html')
    if (file) file.earlier = 5_000
  }, website)
  await open(page)
  await expect(dialog(page)).toContainText('There are older ones, which are not in this list.')
  // By their elements: to find out what so many buttons are called takes longer than everything else here.
  const all = page.locator('dialog[open] li')
  await expect(all).toHaveCount(1_000)
  await all.last().getByRole('button', { name: /^Save to this computer/ }).click()
  await expect(all.last()).toContainText('Saved as “/home/user/Downloads/index (')
})

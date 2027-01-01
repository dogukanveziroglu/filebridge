import { expect, type Page, test } from '@playwright/test'
import { ask, left, open, watch } from './engine'

// Previews and details of files at a server that somebody else has written, with the real engine. TestPreviewInBrowser in internal/acceptance
// runs this file, has the pages of somebody else, and looks at the server in the end.

const row = (page: Page, name: string) => left(page).getByRole('row', { name: new RegExp(`^${name.replaceAll(/[.()]/g, String.raw`\$&`)}`) })
const dialog = (page: Page) => page.getByRole('dialog')
const text = (page: Page, name: string) => dialog(page).getByRole('region', { name: `Text of ${name}` })

async function look(page: Page, name: string, key = 'F3'): Promise<void> {
  await row(page, name).click()
  await page.keyboard.press(key)
  await expect(dialog(page)).toHaveAccessibleName(`${key === 'F3' ? 'Preview' : 'Details'}: ${name}`)
}
async function leave(page: Page): Promise<void> {
  await page.keyboard.press('Escape')
  await expect(dialog(page)).toHaveCount(0)
}

test('files of somebody else are shown, and never act', async ({ page, context }) => {
  test.setTimeout(120_000)
  const problems = watch(page)
  const asked: string[] = []
  context.on('request', (request) => asked.push(request.url()))
  await open(page)
  await expect(row(page, 'photo.txt')).toBeVisible()
  const { origin } = new URL(page.url())
  const { connection, elsewhere } = await ask<{ connection: string; elsewhere: string[] }>('places')

  await test.step('a picture is one by its bytes, and a drawing with a script is a text', async () => {
    await look(page, 'photo.txt')
    await expect(dialog(page).getByRole('img', { name: 'Picture photo.txt' })).toBeVisible()
    await expect(dialog(page)).toContainText('PNG picture, 200 × 200 pixels.')
    // The colour that the file has everywhere.
    expect(await page.evaluate(() => [...(document.querySelector('canvas')?.getContext('2d')?.getImageData(100, 100, 1, 1).data ?? [])])).toEqual([200, 30, 90, 255])
    await leave(page)
    for (const name of ['evil.png', 'evil.html']) {
      await look(page, name)
      await expect(text(page, name)).toContainText('gone')
      await leave(page)
    }
    expect(await page.title()).not.toContain('gone')
    await look(page, 'turned.txt')
    await expect(text(page, 'turned.txt')).toHaveText(String.raw`user\u202e // admin`)
    await leave(page)
  })

  await test.step('what would need too much memory, or is no picture, says so', async () => {
    await look(page, 'bomb.png')
    await expect(dialog(page)).toContainText('This picture has 100,000 × 100,000 pixels, and a browser would need too much memory for it.')
    await leave(page)
    await look(page, 'half.png')
    // WebKit shows as much as it has got, and here that is nothing.
    await expect(dialog(page)).toContainText(/^Preview: half\.png.*(The browser cannot show this picture|There is nothing to see in this picture)\. The file is damaged, or /)
    await leave(page)
  })

  await test.step('the details name the place, the size and the owner', async () => {
    await look(page, 'evil.html', 'Alt+Enter')
    await expect(dialog(page)).toContainText('/evil.html')
    await expect(dialog(page)).toContainText('rw-------')
    await dialog(page).getByRole('button', { name: 'Work out the checksum' }).click()
    await expect(dialog(page)).toContainText(await ask<string>('sum'))
    await leave(page)
  })
  // Everything has come from the engine, and nothing that was asked for had an address that can be opened.
  expect(asked.filter((url) => !url.startsWith(`${origin}/`) && !url.startsWith('file:'))).toEqual([])

  const address = `${origin}/v1/connections/${connection}/preview?path=evil.html`
  await test.step('the address of an answer opens nothing, and with the token of the page it is only saved', async () => {
    const own = await context.newPage()
    const answer = await own.goto(address)
    expect([answer?.status(), answer?.headers()['content-type']]).toEqual([401, 'application/json'])
    const session = await page.evaluate(() => JSON.stringify(sessionStorage))
    const token = /fbs_[\w-]+|"token\\*":\\*"([^"\\]+)/.exec(session)
    const value = token?.[1] ?? token?.[0]
    if (value === undefined) throw new Error('the page has no token')
    await own.setExtraHTTPHeaders({ Authorization: `Bearer ${value}` })
    const saved = own.waitForEvent('download')
    await own.goto(address).catch(() => {}) // a download is no page
    await (await saved).cancel()
    expect(await own.title()).not.toContain('gone')
    await own.close()

    // Another page that has got hold of the token cannot use it either.
    for (const site of elsewhere) {
      const evil = await context.newPage()
      await evil.goto(`${site}/?${new URLSearchParams({ address, token: value })}`)
      await expect(evil.locator('body')).toHaveAttribute('data-done', 'true')
      const got = await evil.evaluate(() => document.body.dataset['got'])
      expect(got, site).toBe('')
      expect(await evil.evaluate(() => performance.getEntriesByType('resource').length)).toBeGreaterThan(3)
      await evil.close()
    }
  })
  expect(problems).toEqual([])
})

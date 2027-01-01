import { expect, type Page, test } from '@playwright/test'
import { letCopy } from './desktop'

// Connections as folders of this computer, with the fake engine: that a real browser gets there with the keys alone, that
// the focus stays where the work is, and that everything has room in a narrow window.

declare const fake: {
  offline: boolean
  connections: { id: string; label: string; fails?: [code: string, message: string] }[]
  changes: {
    list: () => { id: string; version: number; volume: string }[]
    edit: (id: string, what: object) => void
    giveUp: (id: string, version: number) => void
  }
  volumes: { pause: number; list: () => { id: string; name: string; connection: string }[]; unmount: (id: string, force: boolean) => Promise<unknown> }
}

const dialog = (page: Page) => page.getByRole('dialog')
const line = (page: Page, place: string) => page.getByRole('listitem', { name: `/home/user/filebridge/${place}`, exact: true })

/** What is wider than the window, or than the screen that it is on. */
const tooWide = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll('main *, dialog[open], dialog[open] *')]
      .filter((each) => each.getBoundingClientRect().right > innerWidth + 1 && each.getBoundingClientRect().width > 1 && !each.closest('[role=tablist]'))
      .map((each) => `${each.tagName} ${each.textContent?.slice(0, 40)}`),
  )

test('with the keys alone: a folder of a server that is new, its key, and the end of it', async ({ page }) => {
  await page.goto('/connections')
  const use = page.getByRole('button', { name: 'Use as a folder: New web server' })
  await use.press('Enter')
  await expect(dialog(page).getByRole('radio', { name: 'Everything' })).toBeFocused()
  await page.keyboard.press('Enter')
  // The question about the key comes by itself.
  const question = page.getByRole('dialog', { name: 'Is this web.example.com:22?' })
  await question.getByRole('button', { name: 'Trust this key' }).press('Enter')
  const there = line(page, 'New web server')
  await expect(there).toContainText('On')
  await expect(use).toBeFocused()

  const change = there.getByRole('button', { name: 'Unmount' })
  await change.press('Enter')
  await expect(there).toContainText('Off')
  await expect(there.getByRole('button', { name: 'Mount' })).toBeFocused()
  await there.getByRole('button', { name: 'Remove' }).press('Enter')
  await dialog(page).getByRole('button', { name: 'Remove the folder' }).press('Enter')
  await expect(there).toHaveCount(0)
  await expect(page.getByRole('listitem', { name: 'New web server' })).toBeFocused()
})

test('a folder is chosen with a double click too, and with a typed path', async ({ page }) => {
  await page.goto('/connections')
  await page.getByRole('button', { name: 'Use as a folder: Backup server' }).click()
  const box = dialog(page)
  await box.getByRole('radio', { name: 'One folder' }).check()
  // At the place of the second click there is a folder of the next list by then.
  await box.getByRole('button', { name: 'photos' }).dblclick({ delay: 40 })
  await expect(box.getByRole('textbox', { name: 'Folder' })).toHaveValue('photos')
  await expect(box.getByRole('group', { name: 'Folders in photos' })).toBeFocused()
  await expect(box.getByRole('button', { name: '2023 Garden' })).toBeVisible()

  const folder = box.getByRole('textbox', { name: 'Folder' })
  await folder.fill('photos/2023 Garden')
  await folder.press('Enter')
  await expect(box.getByRole('textbox', { name: 'Name' })).toHaveValue('2023 Garden')
  await expect(box).toBeVisible()
  await folder.press('Enter')
  await expect(line(page, '2023 Garden')).toContainText('On')
})

for (const width of [1280, 400]) {
  test(`a click on a folder hits it, also with something else in the field, at ${width} pixels`, async ({ page }) => {
    await page.setViewportSize({ width, height: 700 })
    await page.goto('/connections')
    await page.getByRole('button', { name: 'Use as a folder: Backup server' }).click()
    const box = dialog(page)
    await box.getByRole('radio', { name: 'One folder' }).check()
    const [field, photos] = [box.getByRole('textbox', { name: 'Folder' }), box.getByRole('button', { name: 'photos' })]
    for (const text of ['pho', '/etc']) {
      await expect(photos).toBeVisible()
      await field.fill(text)
      // Between the two there is time to draw the page.
      await photos.click({ delay: 40 })
      await expect(field).toHaveValue('photos')
      await expect(field).not.toHaveAttribute('aria-invalid', 'true')
      await expect(box.getByRole('group', { name: 'Folders in photos' })).toBeFocused()
      await box.getByRole('button', { name: 'Go to the folder above' }).click()
    }
  })
}

test('a program that uses the folder is named, and Enter only tries again', async ({ page }) => {
  await page.goto('/connections')
  const there = line(page, 'Minutes')
  await there.getByRole('button', { name: 'Unmount' }).press('Enter')
  const box = page.getByRole('dialog', { name: '“Minutes” is in use' })
  await expect(box).toContainText('LibreOffice uses this folder. Close it and try again.')
  await expect(box.getByRole('button', { name: 'Try again' })).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(box).toContainText('It is still in use.')
  await expect(there).toContainText('On')
  await box.getByRole('button', { name: 'Unmount all the same' }).press('Enter')
  await expect(box).toHaveCount(0)
  await expect(there).toContainText('Off')
})

test('the path goes to the clipboard, where a file manager can take it', { tag: '@clipboard' }, async ({ page, context }) => {
  const pasted = async () => {
    await page.getByRole('button', { name: 'Use as a folder: Backup server' }).click()
    const place = dialog(page).getByRole('textbox', { name: 'Place' })
    await place.fill('')
    await place.press('ControlOrMeta+v')
    const text = await place.inputValue()
    await page.keyboard.press('Escape')
    return text
  }
  await page.goto('/connections')
  const copy = line(page, 'Minutes').getByRole('button', { name: 'Copy the path' })
  // Somebody has told the browser to say no.
  await page.evaluate(() => {
    navigator.clipboard.writeText = () => Promise.reject(new Error('not allowed'))
  })
  await copy.click()
  await expect(page.getByText('The path is selected now, so copy it yourself.')).toBeVisible()
  await page.keyboard.press('ControlOrMeta+c')
  expect(await pasted()).toBe('/home/user/filebridge/Minutes')

  await letCopy(context)
  await page.reload()
  await line(page, 'Office NAS').getByRole('button', { name: 'Copy the path' }).click()
  await expect(page.getByText('The path was copied.')).toBeVisible()
  expect(await pasted()).toBe('/home/user/filebridge/Office NAS')
})

test('whoever goes back while the folder is made does not find the dialog again', async ({ page }) => {
  await page.goto('/files')
  await page.getByRole('link', { name: 'Connections', exact: true }).click()
  await page.evaluate(() => {
    fake.volumes.pause = 1500
  })
  await page.getByRole('button', { name: 'Use as a folder: Backup server' }).click()
  await dialog(page).getByRole('button', { name: 'Use as a folder' }).click()
  await expect(dialog(page).getByRole('button', { name: 'Do not wait' })).toBeVisible()
  await page.goBack()
  await expect(page.getByText('“Backup server” is in /home/user/filebridge/Backup server.')).toBeVisible()
  await page.getByRole('link', { name: 'Connections', exact: true }).click()
  await expect(line(page, 'Backup server')).toContainText('On')
  await expect(dialog(page)).toHaveCount(0)
})

test('folders whose connection is gone have room in a narrow window, and can be removed with the keys', async ({ page }) => {
  await page.setViewportSize({ width: 400, height: 700 })
  await page.goto('/connections')
  await expect(line(page, 'Minutes')).toContainText('On')
  await page.evaluate(async () => {
    const volume = fake.volumes.list().find(({ name }) => name === 'Minutes')
    if (!volume) return
    await fake.volumes.unmount(volume.id, true)
    // No connection goes as long as something for it was not sent, also what a program was writing until then.
    for (const { id, version } of fake.changes.list().filter((change) => change.volume === volume.id)) {
      fake.changes.edit(id, { state: 'interrupted', is_written: false })
      fake.changes.giveUp(id, version)
    }
    fake.connections.splice(fake.connections.findIndex(({ id }) => id === volume.connection), 1)
    // The engine begins anew, and the page reads everything again.
    fake.offline = true
    setTimeout(() => (fake.offline = false), 500)
  })
  await expect(page.getByText('The connections of these folders are gone, so nothing can be shown there. Remove them.')).toBeVisible()
  expect(await tooWide(page)).toEqual([])
  await line(page, 'Minutes').getByRole('button', { name: 'Remove' }).press('Enter')
  await dialog(page).getByRole('button', { name: 'Remove the folder' }).press('Enter')
  await expect(line(page, 'Minutes')).toHaveCount(0)
  await expect(page.getByRole('heading', { name: 'Connections', exact: true })).toBeFocused()
})

test('a very long answer of a server leaves the buttons where they are', async ({ page }) => {
  await page.setViewportSize({ width: 400, height: 800 })
  await page.goto('/connections')
  const there = line(page, 'Office NAS')
  await expect(there).toContainText('Waiting')
  await page.evaluate(() => {
    const connection = fake.connections.find(({ label }) => label === 'Office NAS')
    if (connection) connection.fails = ['remote_error', 'x'.repeat(20_000)]
  })
  await expect(there).toContainText('Waiting: the connection reported an error')
  expect(await tooWide(page)).toEqual([])
  expect((await there.boundingBox())?.height).toBeLessThan(500)
})

for (const width of [1280, 900, 640, 400]) {
  test(`the folders and the dialog have room at ${width} pixels`, async ({ page }) => {
    await page.setViewportSize({ width, height: 700 })
    await page.goto('/connections')
    await expect(line(page, 'Minutes')).toContainText('On')
    await expect(line(page, 'Office NAS')).toContainText('Waiting: the server does not answer')
    expect(await tooWide(page)).toEqual([])
    await page.getByRole('button', { name: 'Use as a folder: Backup server' }).click()
    await dialog(page).getByRole('radio', { name: 'One folder' }).check()
    await expect(dialog(page).getByRole('button', { name: 'photos' })).toBeVisible()
    expect(await tooWide(page)).toEqual([])
  })
}

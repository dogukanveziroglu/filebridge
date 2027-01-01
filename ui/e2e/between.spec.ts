import { expect, type Page, test } from '@playwright/test'
import { ask, left, open, right, watch } from './engine'

// Moves to another connection with the real engine: from a folder of this computer to an SSH server.
// internal/acceptance runs this file and looks at both disks in the end. It answers "places" with the folder "home",
// the id of the "server" and its "label", and makes the line to the server "slow" and "fast". In the home folder are
// "Trip" with a large file and small ones, which have "size" as the page writes it, "Linked" with a symbolic link in it,
// and "keep.txt". The server has a folder "Archive".

const row = (pane: ReturnType<typeof left>, name: string) => pane.getByRole('row', { name: new RegExp(`^${name}`) })
const last = (page: Page, what: string) => page.getByRole('group', { name: `Last ${what}` })

test('things go to a server, come back with one key, go again, and then the originals go for good', async ({ page }) => {
  test.setTimeout(180_000)
  const problems = watch(page)
  await open(page)
  await expect(page.getByRole('navigation', { name: 'Screens' })).toBeVisible()
  const { home, server, label, size } = await ask<{ home: string; server: string; label: string; size: string }>('places')
  await page.goto(`${new URL(page.url()).origin}/files?${new URLSearchParams({ left: `local:${home}`, right: `${server}:Archive` })}`)
  const move = async () => {
    await row(left(page), 'Trip').click()
    await left(page).getByRole('button', { name: `Move to ${label}: Archive` }).click()
  }

  await test.step('something else is in the trash, and has to stay there', async () => {
    await row(left(page), 'keep\\.txt').click()
    await page.keyboard.press('Delete')
    await expect(last(page, 'deletion')).toContainText('1 entry moved to the trash')
  })

  await test.step('first everything is copied, and then the original goes to the trash', async () => {
    await ask('slow')
    await move()
    await expect(last(page, 'move')).toContainText(/\d+ of \d+ files copied/)
    await expect(row(left(page), 'Trip')).toContainText('being moved')
    await ask('fast')
    await expect(last(page, 'move')).toContainText(`1 entry moved. The original (${size}) is in the trash`, { timeout: 60_000 })
    await expect(row(left(page), 'Trip')).toHaveCount(0)
    await expect(row(right(page), 'Trip')).toBeVisible()
  })

  await test.step('one key brings the original back, and the copy stays', async () => {
    await page.keyboard.press('ControlOrMeta+z')
    await expect(last(page, 'restore')).toContainText(`1 entry put back. The copies are still in "${label}: Archive".`)
    await expect(row(left(page), 'Trip')).toBeVisible()
    await expect(row(right(page), 'Trip')).toBeVisible()
  })

  await test.step('the second copy has another name, and the original can go for good', async () => {
    await move()
    await expect(last(page, 'move')).toContainText('1 entry moved. The original', { timeout: 60_000 })
    await expect(row(right(page), 'Trip \\(2\\)')).toBeVisible()
    await page.getByRole('button', { name: 'Delete the originals…' }).click()
    const question = page.getByRole('dialog', { name: 'Delete 1 thing for good?' })
    await expect(question).toContainText(`to "${label}: Archive". Every copy was verified, but nobody has looked at the copies since.`)
    await expect(question).toContainText(`It has ${size}.`)
    await question.getByRole('button', { name: 'Delete for good' }).press('Enter')
    await expect(last(page, 'move')).toContainText('Nothing is left to put back')
  })

  await test.step('a folder with a link in it stays, nothing of it is copied, and the line says why', async () => {
    await row(left(page), 'Linked').click()
    await left(page).getByRole('button', { name: `Move to ${label}: Archive` }).click()
    await expect(last(page, 'move')).toContainText(/Nothing was moved: Nothing of ".*Linked" was copied, because something in it cannot be: .* is a symbolic link/)
    await expect(row(left(page), 'Linked')).toBeVisible()
    await expect(row(right(page), 'Linked')).toHaveCount(0)
    await page.keyboard.press('ControlOrMeta+z')
    await expect(page.getByText('Nothing of the last move is left to put back.')).toBeVisible()
  })

  await test.step('only the other thing is still in the trash', async () => {
    await page.getByRole('link', { name: 'Trash', exact: true }).click()
    const trash = page.getByRole('grid', { name: 'Trash' })
    await expect(trash.getByRole('row')).toHaveCount(2) // with the header
    await expect(trash.getByRole('row').nth(1)).toContainText('keep.txt')
  })

  expect(problems).toEqual([])
})

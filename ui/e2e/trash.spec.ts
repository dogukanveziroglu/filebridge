import { expect, type Page, test } from '@playwright/test'
import { ask, open, watch } from './engine'

// The page of the trash with the real engine: one entry goes for good, then all of one server, then all.
// TestTrashInBrowser in internal/acceptance runs this file, and has put things into the trash of a folder of this
// computer and of an SSH server. It looks at both disks in the end.

const list = (page: Page) => page.getByRole('grid', { name: 'Trash' })
const row = (page: Page, name: string) => list(page).getByRole('row', { name: new RegExp(`^${name}`) })
const empty = (page: Page) => page.getByRole('button', { name: 'Empty the trash' })

/** Answers the question with yes. It takes no click that comes before anybody can have read it. */
async function confirm(page: Page, title: string): Promise<void> {
  const question = page.getByRole('dialog', { name: title })
  await expect(question).toBeVisible()
  await page.waitForTimeout(600)
  await question.getByRole('button', { name: 'Delete for good' }).click()
  await expect(question).toHaveCount(0)
}

test('delete one entry for good, empty the trash of a server, and then the whole trash', async ({ page }) => {
  test.setTimeout(120_000)
  const problems = watch(page)
  await open(page)
  await page.getByRole('link', { name: 'Trash', exact: true }).click()
  const { server } = await ask<{ server: string }>('places')

  await test.step('one entry, after a question that Enter answers with no', async () => {
    await row(page, 'letter\\.txt').click()
    await page.getByRole('button', { name: 'Delete for good' }).click()
    const question = page.getByRole('dialog', { name: 'Delete "letter.txt" for good?' })
    await expect(question).toContainText('It has 5 B.')
    await page.keyboard.press('Enter')
    await expect(question).toHaveCount(0)
    await page.keyboard.press('Delete')
    await confirm(page, 'Delete "letter.txt" for good?')
    await expect(page.getByText('1 entry deleted for good')).toBeVisible()
    await expect(row(page, 'letter\\.txt')).toHaveCount(0)
  })

  await test.step('what gets into the trash while the question is open stays', async () => {
    await page.getByRole('button', { name: 'All connections' }).click()
    await page.getByRole('menuitemradio', { name: server }).click()
    await expect(row(page, 'cache')).toHaveCount(0)
    await empty(page).click()
    const question = page.getByRole('dialog', { name: 'Delete 2 things for good?' })
    await expect(question).toContainText(`This empties the trash of "${server}".`)
    await expect(question).toContainText('The files have 10 B. Nobody has counted the other 1, such as folders.')
    await ask('delete-another')
    await confirm(page, 'Delete 2 things for good?')
    await expect(page.getByText('2 entries deleted for good')).toBeVisible()
    await expect(row(page, 'report\\.txt')).toHaveCount(0)
    await expect(row(page, 'another\\.txt')).toBeVisible()
  })

  await test.step('everything that is left', async () => {
    await page.getByRole('button', { name: server, exact: true }).click()
    await page.getByRole('menuitemradio', { name: 'All connections' }).click()
    await expect(row(page, 'cache')).toBeVisible()
    await empty(page).click()
    await expect(page.getByRole('dialog')).toContainText('This empties the trash of all connections.')
    await confirm(page, 'Delete 2 things for good?')
    await expect(empty(page)).toHaveAttribute('aria-description', 'Nothing that was deleted is in the trash')
    await expect(page.getByText('The trash is empty')).toBeVisible()
  })

  expect(problems).toEqual([])
})

import { expect, type Page, test } from '@playwright/test'
import { ask, open, watch } from './engine'

// Two folders are compared with the real engine, one here and one at an SSH server. TestJobsInBrowser in internal/acceptance runs this file, and looks at
// both sides itself: what was deleted has to be in a trash, and what somebody has left out has to be there.

const begin = (page: Page, name: string | RegExp) => page.getByRole('button', { name })
const group = (page: Page, name: RegExp) => page.getByRole('button', { name, expanded: false })
const box = (page: Page, name: string) => page.getByRole('grid').getByRole('checkbox', { name })

test('compare two folders, begin, save it as a job, and answer when the original is empty', async ({ page }) => {
  test.setTimeout(180_000)
  const problems = watch(page)
  await open(page)
  await expect(page).toHaveURL(/\/files\?/)
  const { origin } = new URL(page.url())
  const { home, server } = await ask<{ home: string; server: string }>('places')
  await page.goto(`${origin}/files?${new URLSearchParams({ left: `local:${home}/Pictures`, right: `${server}:backup/Album` })}`)
  await expect(page.getByRole('row', { name: /^a\.jpg/ }).first()).toBeVisible()
  const target = String.raw`Album \(NAS\)`

  await test.step('the plan says what will happen, and nothing has happened yet', async () => {
    await page.getByRole('button', { name: 'Compare…' }).click()
    const dialog = page.getByRole('dialog', { name: /^Compare/ })
    await dialog.getByRole('radio', { name: /becomes like Pictures\. What is only in .+ goes to the trash there\.$/ }).check()
    await dialog.getByRole('button', { name: 'Compare', exact: true }).click()
    await expect(page.getByRole('region', { name: 'The two sides' })).toBeVisible()
    await expect(begin(page, new RegExp(`^Copy 3 files to ${target}, replace 1 there and delete 3 there$`))).toBeEnabled()
    await expect(group(page, /^1 changed file: replace it in /)).toBeVisible()
    expect(await ask<string[]>('target')).toEqual(['b.jpg', 'only there.txt', 'other/one.txt', 'other/two.txt', 'same.jpg'])
  })

  await test.step('whoever leaves one file out reads other numbers', async () => {
    await group(page, /^3 files are only in .+: delete them there/).click()
    await box(page, 'two.txt').uncheck()
    await expect(begin(page, new RegExp(`^Copy 3 files to ${target}, replace 1 there and delete 2 there$`))).toBeEnabled()
    await begin(page, /^Copy 3 files/).click()
    await expect(page.getByRole('heading', { name: 'Done', exact: true })).toBeVisible()
    expect(await ask<string[]>('target')).toEqual(['a.jpg', 'b.jpg', 'new/c.jpg', 'new/d.jpg', 'other/two.txt', 'same.jpg'])
  })

  await test.step('what was deleted comes back with one button', async () => {
    await begin(page, 'Put back the 2 deleted files in Album (NAS)').click()
    await expect(page.getByText('2 things are on the way back.')).toBeVisible()
    await expect.poll(() => ask<string[]>('target')).toContain('only there.txt')
  })

  await test.step('it gets a name, and the page Jobs has it after a reload', async () => {
    await page.getByRole('button', { name: 'Save as a job…' }).click()
    const dialog = page.getByRole('dialog', { name: 'Save as a job' })
    await dialog.getByRole('textbox', { name: /^Name/ }).fill('Photos to NAS')
    await dialog.getByRole('button', { name: 'Save' }).click()
    await expect(page.getByRole('heading', { level: 1, name: 'Photos to NAS' })).toBeVisible()
    await page.reload()
    await expect(page.getByRole('heading', { level: 1, name: 'Photos to NAS' })).toBeVisible()
    await page.getByRole('link', { name: 'All jobs' }).click()
    await expect(page.getByRole('list', { name: 'Jobs' }).getByRole('listitem')).toHaveCount(1)
  })

  await test.step('a server that is away holds up the run, which goes on by itself', async () => {
    await ask('away')
    await page.getByRole('list', { name: 'Jobs' }).getByRole('link', { name: 'Photos to NAS' }).click()
    await page.getByRole('button', { name: 'Compare again' }).first().click()
    await expect(page.getByText(/cannot be reached/).first()).toBeVisible({ timeout: 30_000 })
    await ask('back')
    await expect(group(page, /^2 files are only in .+: delete them there/)).toBeVisible({ timeout: 60_000 })
    await group(page, /^2 files are only in/).click()
    await page.getByRole('checkbox', { name: /^All: 2 files are only in/ }).uncheck()
    await expect(page.getByText('Nothing would be changed with these choices.')).toBeVisible()
    // Nothing is left to do, and the next comparison still knows what somebody has said.
    await begin(page, 'End without changes').click()
    await expect(page.getByRole('heading', { name: 'Done: nothing had to be changed' })).toBeVisible()
    await page.getByRole('button', { name: 'Compare again' }).first().click()
    await expect(page.getByRole('heading', { name: 'Done: nothing had to be changed' })).toBeVisible()
    await expect(page.getByText(/only in/)).toHaveCount(0)
  })

  await test.step('an empty original asks a second time', async () => {
    await ask('empty')
    await page.getByRole('button', { name: 'Compare again' }).first().click()
    await expect(page.getByText(/^None of the \d+ files of the last run is in Pictures\.$|^Pictures is empty\.$/)).toBeVisible({ timeout: 30_000 })
    const all = begin(page, new RegExp(`^Delete \\d+ files in ${target}$`))
    await expect(all).toHaveAttribute('aria-disabled', 'true')
    const before = await ask<string[]>('target')
    expect(before).toContain('a.jpg')
    // Nobody answers, so nothing is deleted.
    await all.click({ force: true })
    await expect(all).toBeVisible()
    expect(await ask<string[]>('target')).toEqual(before)
  })

  await test.step('the server is still needed', async () => {
    await page.getByRole('link', { name: 'Connections' }).click()
    await page.getByRole('button', { name: 'More for NAS' }).click()
    await page.getByRole('menuitem', { name: 'Delete…' }).click()
    const dialog = page.getByRole('dialog', { name: '“NAS” is still needed' })
    await expect(dialog).toContainText('The job Photos to NAS compares a folder of it.')
    await dialog.getByRole('link', { name: 'Remove it' }).click()
    await expect(page.getByRole('heading', { level: 1, name: 'Photos to NAS' })).toBeVisible()
  })

  expect(problems).toEqual([])
})

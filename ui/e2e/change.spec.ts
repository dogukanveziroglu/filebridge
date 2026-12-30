import { expect, type Page, test } from '@playwright/test'
import { ask, open, watch } from './engine'

// Another address and another server for a saved connection, with the real engine. TestChangeInBrowser in internal/acceptance runs
// this file, and starts the servers.

const save = (page: Page) => page.getByRole('button', { name: 'Save', exact: true }).click()

test('a server moves, and then somebody wants another one', async ({ page }) => {
  const problems = watch(page)
  await open(page)
  const { label, moved, again, other, password } = await ask<Record<'label' | 'moved' | 'again' | 'other' | 'password', string>>('places')
  const row = (name: string, on = page) => on.getByRole('listitem', { name, exact: true })
  const change = async (on: Page, field: string, value: string) => {
    await on.getByRole('link', { name: 'Connections', exact: true }).click()
    await row(label, on).getByRole('button', { name: `More for ${label}` }).click()
    await on.getByRole('menuitem', { name: 'Change…' }).click()
    await on.getByLabel(field, { exact: true }).fill(value)
  }
  const question = page.getByRole('dialog', { name: 'Are the same files there?' })

  await test.step('the same server at a new address: no password, and nobody asks about its key', async () => {
    await change(page, 'Port', moved)
    await save(page)
    await expect(question).toContainText('1 thing in the trash belongs to this connection.')
    await question.getByRole('button', { name: 'Yes, the same files' }).press('Enter')
    await expect(row(label).getByText('Works', { exact: true })).toBeVisible()
    await expect(row(label)).toContainText(`:${moved}`)
  })

  await test.step('another server hears nothing before the password is entered for it', async () => {
    await change(page, 'Port', other)
    await save(page)
    await expect(page.getByText('This is another server, or another way to it. Enter the password again, so that it does not go to a stranger.')).toBeVisible()
    await expect(page.getByLabel('Password', { exact: true })).toBeFocused()
    await page.keyboard.type(password)
    await page.keyboard.press('Enter')
    await question.getByRole('button', { name: 'Save as a new connection' }).press('Enter')
    const key = page.getByRole('dialog', { name: /^Is this / })
    await expect(key).toBeVisible()
    expect(await ask<number>('logins')).toBe(0)
    await key.getByRole('button', { name: 'Trust this key' }).press('Enter')
    await expect(row(`${label} 2`).getByText('Works', { exact: true })).toBeVisible()
    await expect(row(label)).toContainText(`:${moved}`)
  })

  await test.step('a window that was open before: its password goes nowhere', async () => {
    await change(page, 'Password', 'typed for the old one')
    const later = await page.context().newPage()
    await open(later)
    await change(later, 'Port', again)
    await save(later)
    await later.getByRole('button', { name: 'Yes, the same files' }).press('Enter')
    await expect(row(label, later).getByText('Works', { exact: true })).toBeVisible()
    await save(page)
    await expect(page.getByText('This connection leads to another server or user now. Look at it again.')).toBeVisible()
    await expect(page.getByLabel('Password', { exact: true })).toHaveValue('')
    await expect(page.getByRole('textbox', { name: 'Port' })).toHaveValue(again)
  })
  expect(problems).toEqual([])
})

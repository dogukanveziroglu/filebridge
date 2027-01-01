import { expect, test } from '@playwright/test'
import { ask, open, watch } from './engine'

// Signs in to a server that wants a one-time code, with the real engine. internal/acceptance runs this file. It answers "server" with the names
// of a connection to it and of one behind it, "code" with a new code, takes the connection away after "drop", and says in "sign-ins" how many
// the server has seen, and how many wrong codes.

test('one code for the lists, a copy and a server behind it, and another one after a loss', async ({ page }) => {
  const problems = watch(page)
  await open(page)
  await expect(page.getByRole('navigation', { name: 'Screens' })).toBeVisible()
  const { label, behind } = await ask<{ label: string; behind: string }>('server')
  await page.goto(`${new URL(page.url()).origin}/connections`)
  const row = page.getByRole('listitem', { name: label })
  const inner = page.getByRole('listitem', { name: behind })
  const box = page.getByRole('dialog', { name: `Sign in to ${label}` })
  const field = box.getByRole('textbox', { name: 'Verification code:', exact: true })

  await test.step('nobody is asked before somebody wants to sign in', async () => {
    await inner.getByRole('button', { name: `Check ${behind}` }).click()
    await expect(inner).toContainText('Waits for your sign-in')
    await expect(inner).toContainText(`The jump server “${label}” wants an answer from you`)
    await expect(page.getByRole('dialog')).toHaveCount(0)
  })

  await test.step('a wrong code, and then the right one', async () => {
    await inner.getByRole('button', { name: 'Sign in', exact: true }).click()
    await expect(field).toBeFocused()
    await page.keyboard.type('000000')
    await page.keyboard.press('Enter')
    await expect(box.getByRole('alert')).toContainText(`“${label}” has not let you in`)
    await box.getByRole('button', { name: 'Try again' }).click()
    await expect(field).toBeFocused()
    await page.keyboard.type(await ask<string>('code'))
    await page.keyboard.press('Enter')
    await expect(inner).toContainText('Works')
    await expect(box).toHaveCount(0)
  })

  await test.step('it is enough for the server itself too', async () => {
    await row.getByRole('button', { name: `Check ${label}` }).click()
    await expect(row).toContainText('Works')
    expect(await ask<number[]>('sign-ins')).toEqual([1, 1])
  })

  await test.step('after a loss, the files ask once more and then are there', async () => {
    await ask('drop')
    await page.goto(`${new URL(page.url()).origin}/connections`)
    await row.getByRole('button', { name: `Open ${label} in Files` }).click()
    await page.getByRole('button', { name: 'Sign in', exact: true }).first().click()
    await expect(field).toBeFocused()
    await page.keyboard.type(await ask<string>('code'))
    await page.keyboard.press('Enter')
    await expect(page.getByText('there.txt').first()).toBeVisible()
    expect(await ask<number[]>('sign-ins')).toEqual([2, 1])
  })
  expect(problems).toEqual([])
})

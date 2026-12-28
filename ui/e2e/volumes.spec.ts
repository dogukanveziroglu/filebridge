import { expect, test } from '@playwright/test'
import { ask, open, watch } from './engine'

// A folder of an SSH server becomes one of this computer, with the real engine. TestVolumeInBrowser in internal/acceptance runs
// this file, starts the programs that look into the folder, and lets the server be silent and refuse a password.

/** What a program reads there. */
const read = () => ask<string>('read')

test('use a server as a folder, with a program in it, a silent server and another password', async ({ page }) => {
  test.setTimeout(180_000)
  const problems = watch(page)
  await open(page)
  await page.getByRole('link', { name: 'Connections', exact: true }).click()
  const { label, place, password } = await ask<{ label: string; place: string; password: string }>('places')
  const there = page.getByRole('listitem', { name: place, exact: true })

  await test.step('one folder of the server, with another name', async () => {
    await page.getByRole('button', { name: `Use as a folder: ${label}` }).click()
    const box = page.getByRole('dialog', { name: `Use “${label}” as a folder` })
    await box.getByRole('radio', { name: 'One folder' }).check()
    await box.getByRole('button', { name: 'photos' }).click()
    await expect(box.getByRole('textbox', { name: 'Name' })).toHaveValue('photos')
    await box.getByRole('textbox', { name: 'Name' }).fill('Pictures')
    await expect(box.getByRole('textbox', { name: 'Place' })).toHaveValue(place)
    await box.getByRole('checkbox', { name: 'Mount it whenever filebridge starts' }).check()
    await box.getByRole('button', { name: 'Use as a folder' }).click()
    await expect(page.getByText(`“Pictures” is in ${place}. Programs cannot write there yet.`)).toBeVisible()
    await expect(there).toContainText('On')
    expect(await read()).toBe('a picture')
  })

  await test.step('a program that stands in it', async () => {
    await ask('stand')
    await there.getByRole('button', { name: 'Unmount' }).click()
    const box = page.getByRole('dialog', { name: '“Pictures” is in use' })
    await expect(box).toContainText('sleep uses this folder. Close it and try again.')
    await ask('leave')
    await box.getByRole('button', { name: 'Try again' }).press('Enter')
    await expect(box).toHaveCount(0)
    await expect(there).toContainText('Off')
    expect(await read()).toMatch(/Permission denied|No such file/)
    await there.getByRole('button', { name: 'Mount' }).click()
    await expect(there).toContainText('On')
  })

  await test.step('a server that says nothing, and comes back', async () => {
    await ask('silence')
    await expect(there).toContainText('Waiting: the server does not answer', { timeout: 60_000 })
    await ask('answer')
    await expect(there).toContainText('On', { timeout: 60_000 })
  })

  await test.step('a password that the server refuses, and the right one', async () => {
    await ask('refuse')
    await expect(there).toContainText('Waiting: the server refused the sign-in')
    await page.getByRole('button', { name: 'Enter a new password' }).click()
    const box = page.getByRole('dialog', { name: `Change the sign-in of “${label}”` })
    await box.getByLabel('Password', { exact: true }).fill(password)
    await box.getByRole('button', { name: 'Save and check' }).click()
    await expect(there).toContainText('On')
    expect(await read()).toBe('a picture')
  })

  await test.step('the end of it', async () => {
    await there.getByRole('button', { name: 'Unmount' }).click()
    await expect(there).toContainText('Off')
    await there.getByRole('button', { name: 'Remove' }).click()
    await page.getByRole('dialog').getByRole('button', { name: 'Remove the folder' }).press('Enter')
    await expect(there).toHaveCount(0)
  })
  expect(problems).toEqual([])
})

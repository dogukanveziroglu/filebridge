import { expect, test } from '@playwright/test'
import { ask, lastCopy, left, open, right, watch } from './engine'

// The screens as the program serves them, with the real engine and an SSH server. Both belong to
// TestWebScreensInBrowser in internal/acceptance, which runs this file.

interface Server {
  host: string
  port: string
  user: string
  password: string
  fingerprint: string
  /** How many sign-ins the server has seen since it has this key. */
  logins: number
  /** An empty folder on this computer. */
  target: string
  /** The home folder there, from the top of the server. */
  files: string
}

test('sign in, add a server, approve its key, copy its files, give it a note and a second one, and enter its address', async ({ page }) => {
  test.setTimeout(120_000)
  const problems = watch(page)
  await open(page)
  await expect(page).toHaveURL(/^http:\/\/127\.0\.0\.1:\d+\/files\?/)
  expect(page.url()).not.toContain('ticket')
  await expect(page.getByRole('navigation', { name: 'Screens' })).toBeVisible()

  const server = await ask<Server>('server')
  await page.getByRole('link', { name: 'Connections' }).click()
  await page.getByRole('button', { name: 'Add connection' }).click()
  await page.getByRole('button', { name: 'SFTP Any server' }).click()
  await page.getByRole('textbox', { name: /^Name/ }).fill('Test server')
  await page.getByLabel('Server').fill(server.host)
  await page.getByLabel('User name').fill(server.user)
  await page.getByLabel('Port', { exact: true }).fill(server.port)
  await page.getByLabel('Password', { exact: true }).fill(server.password)
  await page.getByRole('button', { name: 'Save and check' }).click()

  // The key comes before the password.
  const question = page.getByRole('dialog', { name: `Is this ${server.host}:${server.port}?` })
  await expect(question).toContainText(server.fingerprint)
  expect((await ask<Server>('server')).logins).toBe(0)
  await question.getByRole('button', { name: 'Trust this key' }).press('Enter')
  const connection = page.getByRole('listitem', { name: 'Test server' })
  await expect(connection.getByText('Works', { exact: true })).toBeVisible()

  await connection.getByRole('button', { name: 'Open Test server in Files' }).click()
  await right(page).getByRole('row', { name: /^Çalışma notları/ }).dblclick()
  await expect(right(page).getByRole('row', { name: /^ığdır gezisi\.txt/ })).toBeVisible()
  await expect(right(page).getByRole('note')).toHaveCount(0)

  // The session is still there when the page is loaded again. The copy arrives in the other pane.
  const { origin, searchParams } = new URL(page.url())
  const [id = ''] = searchParams.get('right')?.split(':') ?? []
  const panes = { left: `local:${server.target.slice(1)}`, right: `${id}:` }
  await page.goto(`${origin}/files?${new URLSearchParams(panes)}`)
  await expect(left(page).getByText('This folder is empty')).toBeVisible()
  await right(page).getByRole('row', { name: /^Çalışma notları/ }).click()
  await right(page).getByRole('button', { name: /^Copy to/ }).click()
  await expect(lastCopy(page)).toContainText('1 file copied')
  await expect(left(page).getByRole('row', { name: /^Çalışma notları/ })).toBeVisible()
  await lastCopy(page).getByRole('link', { name: 'Show details' }).click()
  const copied = page.getByRole('grid', { name: 'Files of this transfer' }).getByRole('row', { name: /^ığdır gezisi\.txt/ })
  await expect(copied).toContainText(/Copied.*(Same checksum|Read back and compared)/)
  await page.getByRole('link', { name: 'Files', exact: true }).click()

  // A link that leads nowhere.
  await right(page).getByRole('row', { name: /^links/ }).dblclick()
  await expect(right(page).getByRole('row', { name: /^data\.csv/ })).toBeVisible()
  await expect(right(page).getByRole('note')).toContainText('This list is not complete.')

  // The session and the place are still there.
  await page.reload()
  await expect(right(page).getByRole('row', { name: /^data\.csv/ })).toBeVisible()

  const { fingerprint, logins } = await ask<Server>('new-key')
  // The connection from before has just ended, and the first try can hear nothing but that.
  await expect(async () => {
    await right(page).getByRole('button', { name: 'Reload' }).click()
    await expect(right(page).getByRole('alert')).toContainText('The key of this server has changed', { timeout: 2000 })
  }).toPass({ timeout: 20_000 })
  // A copy waits for the answer, and then goes on by itself.
  await right(page).getByRole('row', { name: /^data\.csv/ }).click()
  await right(page).getByRole('button', { name: /^Copy to/ }).click()
  await expect(lastCopy(page)).toContainText('The copy needs you')
  await right(page).getByRole('button', { name: 'Review the server key' }).click()
  const alarm = page.getByRole('dialog', { name: /^Do not connect/ })
  await expect(alarm).toContainText(server.fingerprint)
  await expect(alarm).toContainText(fingerprint)
  await expect(alarm.getByRole('button', { name: 'Replace the key' })).toBeDisabled()
  expect((await ask<Server>('server')).logins).toBe(logins)
  await alarm.getByRole('textbox').fill('replace')
  await alarm.getByRole('button', { name: 'Replace the key' }).click()
  await expect(right(page).getByRole('row', { name: /^data\.csv/ })).toBeVisible()
  await expect(right(page).getByRole('alert')).toHaveCount(0)
  await expect(lastCopy(page)).toContainText('1 file copied')
  await expect(left(page).getByRole('row', { name: /^data\.csv/ })).toBeVisible()

  // A note, a group and two folders for it. The engine asks no server about them.
  await page.getByRole('link', { name: 'Connections' }).click()
  const more = async (name: string, item: string) => {
    await page.getByRole('button', { name: `More for ${name}`, exact: true }).click()
    await page.getByRole('menuitem', { name: item }).click()
  }
  const before = (await ask<Server>('server')).logins
  await more('Test server', 'Change…')
  await page.getByRole('textbox', { name: 'Name (required)' }).fill('NAS')
  await page.getByRole('textbox', { name: 'Note' }).fill('In the cellar\nSecond line')
  await page.getByRole('textbox', { name: 'New group' }).fill('Işık')
  await page.getByRole('textbox', { name: 'Folder that is shown first' }).fill('links/')
  await page.getByRole('textbox', { name: 'Folder for downloads' }).fill('Downloads')
  await page.getByRole('button', { name: 'Save' }).click()
  // The words of the engine, at the field that they are about.
  await expect(page.getByRole('textbox', { name: 'Folder for downloads' })).toBeFocused()
  await expect(page.getByText('The download folder must be a whole path on this computer, which begins with /.')).toBeVisible()
  await page.getByRole('textbox', { name: 'Folder for downloads' }).fill(server.target)
  await page.getByRole('button', { name: 'Save' }).click()
  const nas = page.getByRole('listitem', { name: 'NAS', exact: true })
  await expect(nas).toBeFocused()
  await expect(nas).toContainText('In the cellar')
  await expect(nas).toContainText('Işık')
  expect((await ask<Server>('server')).logins).toBe(before)

  // A second one works at once, with a password that nobody has typed again.
  await more('NAS', 'Duplicate…')
  await page.getByRole('dialog').getByRole('button', { name: 'Duplicate' }).click()
  const second = page.getByRole('listitem', { name: 'NAS 2' })
  await expect(second.getByText('Works', { exact: true })).toBeVisible()
  await page.getByRole('searchbox', { name: 'Search, or enter an address' }).fill('ışık')
  await expect(page.getByRole('listitem', { name: 'This computer' })).toHaveCount(0)
  await second.getByRole('button', { name: 'Open NAS 2 in Files' }).click()
  await expect(right(page).getByRole('row', { name: /^data\.csv/ })).toBeVisible()
  await expect(left(page).getByRole('row', { name: /^Çalışma notları/ })).toBeVisible()

  await page.getByRole('link', { name: 'Connections' }).click()
  await page.getByRole('searchbox', { name: 'Search, or enter an address' }).fill('')
  await page.getByRole('combobox', { name: 'Sort by' }).selectOption('Last used')
  await expect(page.getByRole('listitem', { name: /^NAS/ }).first()).toHaveAccessibleName('NAS 2')
  for (const name of ['NAS 2', 'NAS']) {
    await more(name, 'Delete…')
    await page.getByRole('button', { name: 'Delete connection' }).press('Enter')
    await expect(page.getByRole('listitem', { name, exact: true })).toHaveCount(0)
  }
  await expect(page.getByText('No servers yet')).toBeVisible()

  // One that has never worked is entered again, and what somebody has written about it goes along.
  await page.getByRole('button', { name: 'Add connection' }).click()
  await page.getByRole('button', { name: 'SFTP Any server' }).click()
  await page.getByRole('textbox', { name: /^Name/ }).fill('Attic')
  await page.getByLabel('Server').fill(server.host)
  await page.getByLabel('User name').fill(server.user)
  await page.getByLabel('Port', { exact: true }).fill(server.port)
  await page.getByLabel('Password', { exact: true }).fill('wrong')
  await page.getByRole('button', { name: 'Save and check' }).click()
  const attic = page.getByRole('listitem', { name: 'Attic' })
  await expect(attic.getByRole('button', { name: 'Change the settings' })).toBeVisible()
  await more('Attic', 'Change…')
  await page.getByRole('textbox', { name: 'Note' }).fill('Up the ladder\nSecond line')
  await page.getByRole('textbox', { name: 'New group' }).fill('Işık')
  await page.getByRole('button', { name: 'Save' }).click()
  await attic.getByRole('button', { name: 'Change the settings' }).click()
  await page.getByLabel('Password', { exact: true }).fill(server.password)
  await page.getByRole('button', { name: 'Save and check' }).click()
  await expect(attic.getByText('Works', { exact: true })).toBeVisible()
  await expect(attic).toHaveCount(1)
  await expect(attic).toContainText('Up the ladder')
  await expect(attic).toContainText('Işık')

  // An address opens the place in the connection that has it. Its password goes nowhere.
  const enter = async (host: string, folder: string) => {
    await page.getByRole('link', { name: 'Connections' }).click()
    const field = page.getByRole('searchbox', { name: 'Search, or enter an address' })
    await field.fill(`sftp://${server.user}:other@${host}:${server.port}${folder}`)
    await field.press('Enter')
  }
  await enter(server.host, '/~/Çalışma%20notları')
  await expect(right(page).getByRole('row', { name: /^ığdır gezisi\.txt/ })).toBeVisible()
  // The top of the server needs a second connection, which has the password of the first one.
  await enter(server.host, `${server.files}/links`)
  await page.getByRole('button', { name: 'Add another one like Attic' }).click()
  await page.getByRole('button', { name: 'Duplicate', exact: true }).click()
  await expect(right(page).getByRole('row', { name: /^data\.csv/ })).toBeVisible()
  // Under another name it is another server, so the form asks for the password.
  await enter('localhost', `${server.files}/links`)
  await expect(page.getByText('The password in the address was not taken over. Enter it below.')).toBeVisible()
  await page.getByLabel('Password', { exact: true }).fill(server.password)
  await page.getByRole('button', { name: 'Save and check' }).click()
  await page.getByRole('button', { name: 'Trust this key' }).press('Enter')
  await expect(page.getByRole('listitem', { name: 'localhost' }).getByText('Works', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: 'Open localhost in Files' }).click()
  await expect(right(page).getByRole('row', { name: /^data\.csv/ })).toBeVisible()

  expect(problems).toEqual([])
})

import { expect, test } from '@playwright/test'
import { ask, lastCopy, left, open, right, watch } from './engine'

// New files, second copies, the clipboard, dragging, and what a search has found, with the real engine, on this computer and at an SSH server.
// TestBrowseInBrowser in internal/acceptance runs this file and looks at both disks in the end.

const row = (pane: ReturnType<typeof left>, name: string) => pane.getByRole('row', { name: new RegExp(`^${name.replaceAll(/[.()]/g, String.raw`\$&`)}`) })

test('new files, second copies, the clipboard, and dragging', async ({ page, context }) => {
  test.setTimeout(120_000)
  const problems = watch(page)
  // "filebridge ui ID:web" has opened this folder on the left, and nobody has clicked.
  await open(page)
  await expect(row(left(page), 'index.html')).toBeVisible()
  const { home, server } = await ask<{ home: string; server: string }>('places')
  expect(new URL(page.url()).searchParams.get('left')).toBe(`${server}:web`)
  await page.goto(`${new URL(page.url()).origin}/files?${new URLSearchParams({ left: `${server}:web`, right: `local:${home}` })}`)
  await context.grantPermissions(['clipboard-read'], { origin: new URL(page.url()).origin })
  await expect(row(right(page), 'Inbox')).toBeVisible()

  await test.step('a new file never takes the place of one that somebody has just made', async () => {
    await expect(row(left(page), 'img')).toBeVisible()
    await ask('take-the-name')
    await row(left(page), 'index.html').click()
    await page.keyboard.press('Shift+F7')
    const field = page.getByRole('dialog', { name: 'New file in "web"' }).getByRole('textbox')
    await field.fill('robots.txt')
    await page.keyboard.press('Enter')
    await expect(page.getByText('There is already something with this name here.')).toBeVisible()
    await field.fill('günlük.txt')
    await page.keyboard.press('Enter')
    await expect(row(left(page), 'günlük.txt')).toHaveAttribute('aria-selected', 'true')
  })

  await test.step('a second copy at the server', async () => {
    await row(left(page), 'index.html').click()
    await page.keyboard.press('ControlOrMeta+d')
    await expect(row(left(page), 'index (2).html')).toBeVisible()
    await expect(lastCopy(page)).toContainText('1 file copied')
    await expect(lastCopy(page)).not.toContainText('warning')
  })

  await test.step('copied and pasted twice, and then something else is in the clipboard', async () => {
    await row(left(page), 'index.html').click()
    await page.keyboard.press('ControlOrMeta+c')
    await row(right(page), 'Inbox').dblclick()
    await expect(row(right(page), '2026')).toBeVisible()
    await page.keyboard.press('ControlOrMeta+v')
    await expect(row(right(page), 'index.html')).toBeVisible()
    await expect(lastCopy(page)).toContainText('1 file copied')
    await page.keyboard.press('ControlOrMeta+v')
    await expect(row(right(page), 'index (2).html')).toBeVisible()

    await right(page).getByRole('button', { name: 'Folder above' }).click()
    await row(right(page), '=sum.csv').click({ button: 'right' })
    await page.getByRole('menuitem', { name: 'Copy the list as…' }).click()
    await page.getByRole('menuitem', { name: 'Table' }).click()
    expect(await page.evaluate(() => navigator.clipboard.readText())).toMatch(/^Name\t.*\n'=sum\.csv\tfile\t3\t\d{4}-/)
    await right(page).getByRole('grid').focus()
    await page.keyboard.press('ControlOrMeta+v')
    await expect(page.getByText(/something else was copied after these files/)).toBeVisible()
  })

  await test.step('held over a folder until that opens, and dropped there with Shift', async () => {
    const middle = async (name: string) => {
      const box = await row(right(page), name).boundingBox()
      if (!box) throw new Error(`no ${name}`)
      return [box.x + 60, box.y + box.height / 2] as const
    }
    await row(left(page), 'old.css').hover()
    await page.mouse.down()
    for (const name of ['Inbox', '2026']) {
      const [x, y] = await middle(name)
      await page.mouse.move(x, y, { steps: 3 })
      await page.mouse.move(x + 1, y)
      if (name === 'Inbox') await expect(row(right(page), '2026')).toBeVisible()
    }
    await page.keyboard.down('Shift')
    await page.mouse.up()
    await page.keyboard.up('Shift')
    await page.getByRole('dialog', { name: 'Move "old.css" to "2026"?' }).getByRole('button', { name: 'Move' }).press('Enter')
    await expect(page.getByRole('group', { name: 'Last move' })).toContainText('1 entry moved')
    await expect(row(left(page), 'old.css')).toHaveCount(0)
    await row(right(page), '2026').dblclick()
    await expect(row(right(page), 'old.css')).toBeVisible()
  })

  await test.step('two files of the same name are found in two folders, get second copies, and are cut and put back', async () => {
    const hit = (folder: string) => row(left(page), 'plan.md').filter({ has: page.getByRole('gridcell', { name: folder, exact: true }) })
    const both = async () => {
      await hit('notes').click()
      await hit('img/deep').click({ modifiers: ['ControlOrMeta'] })
    }
    await left(page).getByRole('searchbox').fill('plan*')
    await left(page).getByRole('searchbox').press('Shift+Enter')
    await expect(left(page).getByRole('region', { name: 'Search' })).toContainText('The search has ended. 2 found, 3 folders read.')
    await both()
    await page.keyboard.press('ControlOrMeta+d')
    await expect(lastCopy(page)).toContainText(/(?<! of )2 files copied/) // while they are on their way, nobody can move them
    await expect(lastCopy(page)).not.toContainText('warning')

    await both()
    await page.keyboard.press('ControlOrMeta+x')
    await right(page).getByRole('grid').focus()
    await page.keyboard.press('ControlOrMeta+v')
    await expect(page.getByRole('group', { name: 'Last move' })).toContainText('2 entries moved')
    for (const name of ['plan.md', 'plan (2).md']) await expect(row(right(page), name)).toBeVisible()
    for (const folder of ['notes', 'img/deep']) await expect(hit(folder)).toContainText(', moved')
    await page.keyboard.press('ControlOrMeta+z')
    for (const folder of ['notes', 'img/deep']) await expect(hit(folder)).not.toContainText(', moved')
    await expect(page.getByRole('group', { name: 'Last restore' })).toContainText('put back')
  })

  // Nothing of this changes a file, so the test in Go finds the disks as they were.
  await test.step('a folder with a name of its own, and several side by side', async () => {
    const { origin } = new URL(page.url())
    await page.goto(`${origin}/files?${new URLSearchParams({ left: `${server}:web`, right: `local:${home}` })}`)
    await row(left(page), 'img').click({ button: 'right' })
    await page.getByRole('menuitem', { name: 'Add as a connection…' }).click()
    const name = page.getByRole('dialog', { name: 'Add a folder as a connection' }).getByRole('textbox', { name: 'Name (required)' })
    await expect(name).toHaveValue('img')
    await name.fill('Pictures')
    await name.press('Enter')
    await page.getByRole('button', { name: 'Open it' }).click()
    await expect(row(left(page), 'logo.svg')).toBeVisible()
    expect(new URL(page.url()).searchParams.get('left')).not.toContain(server)

    await page.goto(`${origin}/connections?add=combine`)
    await page.getByRole('textbox', { name: 'Name (required)', exact: true }).fill('Both')
    const part = (n: number) => page.getByRole('group', { name: `Folder ${n}` })
    await part(1).getByRole('combobox').selectOption({ label: 'Pictures' })
    await part(1).getByRole('textbox').fill('pictures')
    await page.getByRole('button', { name: 'Add a folder' }).click()
    await part(2).getByRole('combobox').selectOption({ label: 'This computer' })
    await part(2).getByRole('button', { name: 'Choose the folder…' }).click()
    const choice = page.getByRole('dialog', { name: 'A folder in “This computer”' })
    await choice.getByRole('button', { name: 'Inbox' }).click()
    await choice.getByRole('button', { name: /^Take .*Inbox$/ }).click()
    await page.getByRole('button', { name: 'Add connection' }).click()
    const both = page.getByRole('listitem', { name: 'Both' })
    await expect(both.getByText('Works', { exact: true })).toBeVisible()
    await both.getByRole('button', { name: 'Open Both in Files' }).click()
    await row(right(page), 'pictures').dblclick()
    await expect(row(right(page), 'logo.svg')).toBeVisible()

    // The one below stays as long as something is built on it.
    await page.getByRole('link', { name: 'Connections' }).click()
    const pictures = page.getByRole('listitem', { name: 'Pictures' })
    await expect(pictures).toContainText('“Both” needs it.')
    await page.getByRole('button', { name: 'More for Pictures' }).click()
    await page.getByRole('menuitem', { name: 'Remove…' }).click()
    await page.getByRole('dialog', { name: '“Pictures” is still needed' }).getByRole('button', { name: 'Close' }).first().click()
    for (const label of ['Both', 'Pictures']) {
      await page.getByRole('button', { name: `More for ${label}` }).click()
      await page.getByRole('menuitem', { name: 'Remove…' }).click()
      await page.getByRole('button', { name: 'Yes, remove it' }).press('Enter')
      await expect(page.getByRole('listitem', { name: label })).toHaveCount(0)
    }
  })

  expect(problems).toEqual([])
})

import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test } from 'vitest'
import { navigate } from '../../app/router'
import { EngineProvider } from '../../engine/hooks'
import { EngineStore } from '../../engine/store'
import { FakeEngine } from '../../fake/engine'
import { memorySession } from '../../test/engine'
import { ConnectionsScreen } from '.'

let fake: FakeEngine
let store: EngineStore
let user: UserEvent
let sent: { route: string; body: unknown }[]

const requests = (route: string) => sent.filter((each) => each.route === route).map((each) => each.body)
const button = (name: string | RegExp, inside: HTMLElement = document.body) => within(inside).getByRole<HTMLButtonElement>('button', { name })
const entry = (name: string) => screen.getByRole('listitem', { name })
const title = (name: string) => screen.findByRole('heading', { level: 1, name })

beforeEach(async () => {
  fake = new FakeEngine()
  sent = []
  user = userEvent.setup()
  store = new EngineStore({
    session: memorySession(),
    fetch: async (url, init) => {
      const body: unknown = typeof init.body === 'string' ? JSON.parse(init.body) : undefined
      sent.push({ route: `${init.method} ${url}`, body })
      return fake.fetch(url, init)
    },
    retryFirst: 5,
    retryMost: 20,
  })
  act(() => navigate('connections', {}))
  await store.signIn(fake.ticket())
  render(
    <EngineProvider store={store}>
      <ConnectionsScreen />
    </EngineProvider>,
  )
  await screen.findByRole('listitem', { name: 'This computer' })
})
afterEach(() => store.stop())

test('the sites of FileZilla come with their folders, groups and passwords', async () => {
  await user.click(button('Import'))
  await user.click(await screen.findByRole('button', { name: /^FileZilla/ }))
  const password = await screen.findByLabelText('Master password of FileZilla')
  await user.type(password, 'nope{Enter}')
  await screen.findByText('This is not the master password of this file.')
  await user.clear(password)
  await user.type(password, 'open{Enter}')
  await title('Import connections from FileZilla')
  const shop = entry('Web shop')
  expect(shop.textContent).toContain('Begins in htdocs/www · Downloads go to /home/user/shop · Group: Clients')
  expect(shop.textContent).toContain('FileZilla does not insist on encryption there. filebridge does')
  expect(shop.textContent).toContain('Note: Ask Ayşe first.')
  // Its key cannot be used here, so it asks for a password. The agent of the user could have one too.
  const deploy = entry('Deploy')
  expect(deploy.textContent).toContain('it is in the form of PuTTY')
  expect(within(deploy).getByRole('checkbox', { name: 'Use the SSH agent for Deploy' })).toBeDefined()
  await user.click(button('Import 1 connection'))
  await screen.findByRole('group', { name: 'Imported connections' })
})

test('without the master password, the passwords of the sites are asked for, also after the file is read again', async () => {
  await user.click(button('Import'))
  await user.click(await screen.findByRole('button', { name: /^FileZilla/ }))
  await user.click(await screen.findByRole('button', { name: 'Go on without it' }))
  await title('Import connections from FileZilla')
  await user.type(screen.getByLabelText('Password of Web shop'), 'hunter2')
  // FTP has no agent.
  expect(within(entry('Web shop')).queryByRole('checkbox', { name: /SSH agent/ })).toBeNull()
  act(() => fake.imports.changeFiles())
  await user.click(button('Import 1 connection'))
  await user.click(await screen.findByRole('button', { name: 'Read it again' }))
  await waitFor(() => expect(requests('POST /v1/imports')).toHaveLength(3))
  expect(requests('POST /v1/imports').at(-1)).toEqual({ source: 'filezilla', without_password: true })
  await waitFor(() => expect(screen.getByLabelText<HTMLInputElement>('Password of Web shop').value).toBe('hunter2'))
})

test('several bookmarks can be chosen at once, and the engine sees from which program a file is', async () => {
  await user.click(button('Import'))
  const input = await screen.findByLabelText('Files with the settings of another program')
  await user.upload(input, [new File(['<plist/>'], 'NAS.duck'), new File(['<plist/>'], 'Web.duck')])
  await title('Import connections from Cyberduck and Mountain Duck')
  expect(requests('POST /v1/imports')).toEqual([
    {
      source: '',
      files: [
        { name: 'NAS.duck', data: btoa('<plist/>') },
        { name: 'Web.duck', data: btoa('<plist/>') },
      ],
    },
  ])
  expect(entry('NAS').textContent).toContain('NAS')
  expect(screen.getAllByText(/key store of the system, where filebridge does not look/)).toHaveLength(2)
})

test('files that are too large together are not sent', async () => {
  await user.click(button('Import'))
  const large = Array.from({ length: 5 }, (_, n) => {
    const file = new File([], `${n}.duck`)
    Object.defineProperty(file, 'size', { value: 1_000_000 })
    return file
  })
  await user.upload(await screen.findByLabelText('Files with the settings of another program'), large)
  await screen.findByText(/larger than 4.19 MB together/)
  expect(requests('POST /v1/imports')).toHaveLength(0)
})

test('a program without bookmarks is named with the folder', async () => {
  await user.click(button('Import'))
  expect(await screen.findByText('There are no bookmarks in /home/user/.duck/Bookmarks')).toBeDefined()
  expect(screen.queryByRole('button', { name: /^Cyberduck/ })).toBeNull()
})

import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { FilesScreen } from '.'
import { navigate } from '../../app/router'
import { EngineProvider } from '../../engine/hooks'
import { pictureOf, readGlance } from '../../engine/preview'
import type { EngineStore } from '../../engine/store'
import type { FakeEngine } from '../../fake/engine'
import { type FakeFolder, type FakeNode, file, folder } from '../../fake/tree'
import { signedIn } from '../../test/engine'
import { glanceText } from './lookWords'

const backup = 'c_k3v7m2q9ab4x'

let fake: FakeEngine
let store: EngineStore
let user: ReturnType<typeof userEvent.setup>
/** What the browser was given to unpack. */
let unpacked: Blob[]
/** How many pictures are in the memory of the browser. */
let open: number
let isDamaged: boolean

beforeEach(async () => {
  act(() => navigate('files', {}, { replace: true }))
  ;({ fake, store } = await signedIn())
  user = userEvent.setup()
  unpacked = []
  open = 0
  isDamaged = false
  // happy-dom unpacks no pictures and draws none.
  vi.stubGlobal('createImageBitmap', async (blob: Blob) => {
    unpacked.push(blob)
    if (isDamaged) throw new Error('The source image could not be decoded.')
    open++
    return { width: 6000, height: 3000, close: () => open-- }
  })
  const context = { drawImage: () => {}, getImageData: () => ({ data: new Uint8ClampedArray([1, 1, 1, 255]) }) }
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(context as unknown as GPUCanvasContext)
})
afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  store.stop()
})

/** Shows a folder of a server with these things in the left pane. */
function show(things: Record<string, FakeNode>, isWide = false) {
  const { tree } = fake.connections.find(({ id }) => id === backup) as { tree: FakeFolder }
  tree.children.set('looks', folder(things))
  vi.spyOn(window, 'matchMedia').mockImplementation(
    (query) => ({ matches: isWide && query.includes('min-width: 1000px'), addEventListener: () => {}, removeEventListener: () => {} }) as unknown as MediaQueryList,
  )
  act(() => navigate('files', { left: `${backup}:looks`, right: 'local:srv' }, { replace: true }))
  return render(
    <EngineProvider store={store}>
      <FilesScreen />
    </EngineProvider>,
  )
}

const row = async (name: string) => within(await screen.findByRole('region', { name: 'Left pane' })).findByRole('row', { name: new RegExp(`^${name}`) })
const dialog = () => screen.getByRole('dialog')
const says = (text: string | RegExp) => waitFor(() => expect(dialog().textContent).toMatch(text))
/** happy-dom does not close a dialog at Escape. */
const leave = () => user.click(within(dialog()).getByRole('button', { name: 'Close' }))
async function look(name: string, key = '{F3}') {
  await user.click(await row(name))
  await user.keyboard(key)
}

test('a double click on a file and Enter show it, but not while several are selected', async () => {
  show({ 'a.txt': { ...file(5), content: 'first' }, 'b.txt': { ...file(6), content: 'second' } })
  await user.dblClick(await row('a.txt'))
  await says('first')
  await leave()
  await user.click(await row('b.txt'))
  await user.keyboard('{Enter}')
  await says('second')
  await leave()
  await user.click(await row('b.txt'))
  await user.keyboard('{Control>}a{/Control}{Enter}')
  expect(screen.queryByRole('dialog')).toBeNull()
  for (const name of ['a.txt', 'b.txt']) expect((await row(name)).getAttribute('aria-selected')).toBe('true')
})

test('a page, a drawing and a script are text, and nothing of them is a part of the page', async () => {
  const evil = '<img src=x onerror="document.title=1"><svg onload="document.title=2"></svg><script>document.title=3</script>'
  show({ 'evil.html': { ...file(evil.length), content: evil } })
  await look('evil.html')
  const text = await within(dialog()).findByRole('region', { name: 'Text of evil.html' })
  expect(text.textContent).toBe(evil)
  expect(text.querySelector(':not(span)')).toBeNull()
  expect(dialog().querySelector('img, script, iframe, object, embed, video, audio, a')).toBeNull()
  expect(dialog().textContent).toContain('All of the text, in UTF-8.')
})

test('signs that turn a text around or that nobody can see are written out, and lines and tabs stay', async () => {
  const content = 'if admin \u202e{\r\n\tbell \u0007\u001b[31m\n'
  show({ 'code.txt': { ...file(content.length), content } })
  await look('code.txt')
  const text = await within(dialog()).findByRole('region', { name: 'Text of code.txt' })
  expect(text.textContent).toBe('if admin \\u202e{\n\tbell \\x07\\x1b[31m\n')
})

test('a picture is unpacked with the kind that its bytes have, is drawn, and has no address', async () => {
  const address = vi.spyOn(URL, 'createObjectURL')
  show({ 'photo.txt': { ...file(3), content: new Uint8Array([1, 2, 3]) } })
  await look('photo.txt')
  const picture = await within(dialog()).findByRole('img', { name: 'Picture photo.txt' })
  expect(picture.tagName).toBe('CANVAS')
  // The longest side is no longer than a screen.
  expect(picture).toMatchObject({ width: 2560, height: 1280 })
  expect(unpacked.map(({ type, size }) => [type, size])).toEqual([['image/png', 3]])
  expect(address).not.toHaveBeenCalled()
  expect(open).toBe(0)
  expect(dialog().querySelector('img')).toBeNull()
  expect(dialog().textContent).toContain('PNG picture, 64 × 48 pixels. The whole file was read for it, 3 B.')
})

test('names and what a service says stand on the page without signs that nobody can see', async () => {
  show({ 'a\u202egnp.exe': { ...file(4), content: 'text' }, 'b\u202egnp.exe': { ...file(3), content: new Uint8Array([1, 2, 3]) } })
  const info = fake.contents.info.bind(fake.contents)
  vi.spyOn(fake.contents, 'info').mockImplementation((...asked) => ({ ...info(...asked), type: 'text/\u202eplain', owner: '\u200bme', more: { 'sha\u202e-256': '\u001b[31m\u2066value' } }))
  await look('a')
  await within(dialog()).findByRole('region', { name: 'Text of a\\u202egnp.exe' })
  expect(dialog().outerHTML).not.toMatch(/\p{Cf}/u)
  await user.click(within(dialog()).getByRole('button', { name: 'Next' }))
  await within(dialog()).findByRole('img', { name: 'Picture b\\u202egnp.exe' })
  expect(dialog().outerHTML).not.toMatch(/\p{Cf}/u)
  await user.click(within(dialog()).getByRole('button', { name: 'Details' }))
  await says('What the service sayssha\\u202e-256\\x1b[31m\\u2066value')
  expect(dialog().outerHTML).not.toMatch(/\p{Cf}/u)
  expect(dialog().outerHTML).not.toContain('\u001b')
})

test('half an answer is none, and nothing but the four kinds of pictures is unpacked', async () => {
  const answer = (text: string) => readGlance(new TextEncoder().encode(text).buffer)
  expect(answer('{"kind":"text","bytes":3}\nabc')).toMatchObject({ kind: 'text', bytes: 3 })
  for (const text of ['{"kind":"text","bytes":4}\nabc', '{"kind":"text","bytes":2}\nabc', '{"kind":"text","bytes":0}', 'abc\n', '']) expect(answer(text)).toBeNull()
  for (const format of ['svg+xml', 'svg', '', 'image/png']) {
    await expect(pictureOf({ format, content: new Uint8Array(3) }, () => true)).rejects.toThrow('is no kind of picture')
  }
  expect(unpacked).toEqual([])
})

test('how much of a text is shown is counted in the bytes of the file', () => {
  const content = new TextEncoder().encode('日'.repeat(131_071))
  const glance = { kind: 'text', format: 'UTF-16', width: 0, height: 0, moves: false, size: 300_000, mtime: null, whole: false, bytes: content.length, refused: null, content } as const
  expect(glanceText(glance)).toBe('The beginning of the text, in UTF-16: 262 kB of 300 kB.')
  expect(glanceText({ ...glance, format: 'UTF-8', size: 500_000 })).toBe('The beginning of the text, in UTF-8: 393 kB of 500 kB.')
})

test('a picture in which nothing was drawn says so', async () => {
  let drawn = 0
  const context = { drawImage: () => {}, getImageData: (_x: number, top: number, width: number, height: number) => ({ data: new Uint8ClampedArray(width * height * 4).fill(top > 0 ? drawn : 0) }) }
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(context as unknown as GPUCanvasContext)
  show({ 'half.png': file(5), 'late.png': file(6) })
  await look('half.png')
  await says('There is nothing to see in this picture. The file is damaged, or the picture is transparent everywhere.')
  expect(open).toBe(0)
  // Its first lines are transparent, and further down it is not.
  drawn = 9
  await user.click(within(dialog()).getByRole('button', { name: 'Next' }))
  await within(dialog()).findByRole('img', { name: 'Picture late.png' })
})

test('a picture is closed even if the browser cannot draw it or read it back', async () => {
  const context = {
    drawImage: () => {},
    getImageData: () => {
      throw new Error('cannot read pixels')
    },
  }
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValueOnce(null).mockReturnValue(context as unknown as GPUCanvasContext)
  show({ 'first.png': file(5), 'second.png': file(6) })
  await look('first.png')
  await says('The browser cannot draw this picture.')
  expect(open).toBe(0)
  await user.click(within(dialog()).getByRole('button', { name: 'Next' }))
  await within(dialog()).findByRole('img', { name: 'Picture second.png' })
  expect(open).toBe(0)
})

test('one picture is unpacked at a time, and none that nobody looks at any more', async () => {
  const waiting: (() => void)[] = []
  vi.stubGlobal('createImageBitmap', async (blob: Blob) => {
    unpacked.push(blob)
    await new Promise<void>((resolve) => waiting.push(resolve))
    return { width: 60, height: 30, close: () => {} }
  })
  show(Object.fromEntries(['a', 'b', 'c'].map((name, n) => [`${name}.txt`, { ...file(n + 1), content: new Uint8Array(n + 1) }])))
  await look('a.txt')
  for (const name of ['b.txt', 'c.txt']) {
    await says('Unpacking…')
    await user.click(within(dialog()).getByRole('button', { name: 'Next' }))
    // The keys stay where they are, so a screen reader has to hear which file this is.
    expect(within(dialog()).getByText(name).getAttribute('aria-live')).toBe('polite')
    await waitFor(() => expect(fake.contents.asked.at(-1)).toBe(`looks/${name}`))
  }
  await says('PNG picture')
  expect(unpacked.map(({ size }) => size)).toEqual([1])
  waiting.shift()?.()
  await waitFor(() => expect(unpacked.map(({ size }) => size)).toEqual([1, 3]))
  waiting.shift()?.()
  await within(dialog()).findByRole('img', { name: 'Picture c.txt' })
})

test('what cannot be shown says why', async () => {
  show({
    'film.mp4': file(5_000_000),
    'large.jpg': file(30_000_000),
    'empty.txt': file(0),
    'long.log': file(80_000_000),
    'moves.gif': file(5_000),
    'unknown.bin': file(5_000),
    inside: folder({ a: file(1) }),
    pipe: { kind: 'special', size: null, mtime: null },
  })
  for (const [name, text] of [
    ['film.mp4', 'This is a film, and filebridge shows only pictures and texts.'],
    ['large.jpg', 'This picture is larger than 20 MB, so it was not loaded for a preview.'],
    ['empty.txt', 'This file is empty.'],
    ['long.log', 'The beginning of the text, in UTF-8: 262 kB of 80.0 MB.'],
    ['moves.gif', 'PNG picture, 64 × 48 pixels.'],
    ['moves.gif', 'It has more than one picture, and this is the first one.'],
    ['unknown.bin', /ilebridge does not know what this is; it is neither/],
    ['inside', 'This is a folder. Open it to see what is in it.'],
    ['pipe', 'This is a pipe, a socket or a device, and has no content that could be shown.'],
  ] as const) {
    await look(name)
    await says(text)
    await leave()
  }
  for (const name of ['inside', 'pipe']) expect(fake.contents.asked).not.toContain(`looks/${name}`)
  isDamaged = true
  await look('moves.gif')
  await says('The browser cannot show this picture. The file is damaged, or it is something else than it says.')
})

test('a file that has changed is not shown as the one in the list', async () => {
  show({ 'a.txt': { ...file(3), content: 'one' } })
  await row('a.txt')
  const { tree } = fake.connections.find(({ id }) => id === backup) as { tree: FakeFolder }
  const inside = tree.children.get('looks') as FakeFolder
  inside.children.set('a.txt', { ...file(7), content: 'another' })
  await look('a.txt')
  await says('This is another file by now than the one in the list')
  expect(dialog().textContent).not.toContain('another\n')
  await user.click(within(dialog()).getByRole('button', { name: 'Read the list again' }))
  await waitFor(() => expect(within(dialog()).getByRole('region', { name: 'Text of a.txt' }).textContent).toBe('another'))
})

test('whoever goes through the list quickly asks for the first file and for the last one', async () => {
  show(Object.fromEntries(Array.from({ length: 40 }, (_, n) => [`${String(n).padStart(2, '0')}.txt`, file(100)])), true)
  await look('00.txt')
  await user.click(await within(dialog()).findByRole('button', { name: 'Keep it beside the lists' }))
  const beside = screen.getByRole('complementary', { name: 'Preview and details' })
  await within(beside).findByRole('region', { name: 'Text of 00.txt' })
  const asked = vi.spyOn(store.client, 'preview')
  await user.click(await row('01.txt'))
  await user.keyboard('{ArrowDown>38/}')
  await within(beside).findByRole('region', { name: 'Text of 39.txt' })
  expect(asked.mock.calls.length).toBeLessThanOrEqual(3)
  expect(fake.contents.asked.at(-1)).toBe('looks/39.txt')

  // It is still there when the page is loaded again, and goes when nobody wants it.
  expect(localStorage.getItem('filebridge.look')).toBe('preview')
  await user.click(within(beside).getByRole('tab', { name: 'Details' }))
  await within(beside).findByText('/srv/backup/looks/39.txt')
  expect(within(beside).getByRole('heading', { name: '39.txt' })).toBeTruthy()
  await user.click(within(beside).getByRole('button', { name: 'Close the preview' }))
  expect(screen.queryByRole('complementary', { name: 'Preview and details' })).toBeNull()
  expect(localStorage.getItem('filebridge.look')).toBe('')
})

test('the engine hears at once that nobody waits for a file any more', async () => {
  fake.contents.pause = 60_000
  show({ 'a.txt': file(10), 'b.txt': file(10) })
  const asked = vi.spyOn(store.client, 'preview')
  await look('a.txt')
  await waitFor(() => expect(asked).toHaveBeenCalledTimes(1))
  const isOver = () => asked.mock.calls[0]?.[2].aborted
  expect(isOver()).toBe(false)
  await user.click(within(dialog()).getByRole('button', { name: 'Next' }))
  expect(isOver()).toBe(true)
})

test('a server that says nothing can be left, and an answer that comes too late is not shown', async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true, advanceTimeDelta: 50 })
  try {
    fake.contents.pause = 60_000
    show({ 'a.txt': file(10), 'b.txt': file(10) })
    await look('a.txt')
    await act(() => vi.advanceTimersByTimeAsync(5_000))
    await says('Still waiting for Backup server')
    expect(dialog().textContent).toContain('Copies and programs that have files open there go first.')
    await user.click(within(dialog()).getByRole('button', { name: 'Stop' }))
    await says('Stopped.')
    fake.contents.pause = 0
    await user.click(within(dialog()).getByRole('button', { name: 'Next' }))
    await within(dialog()).findByRole('region', { name: 'Text of b.txt' })
    await act(() => vi.advanceTimersByTimeAsync(60_000))
    expect(within(dialog()).queryByRole('region', { name: 'Text of a.txt' })).toBeNull()
  } finally {
    vi.useRealTimers()
  }
})

test('the details say what the server says and what it does not, and the checksum only if somebody asks', async () => {
  show({ 'a.txt': { ...file(1234), content: 'x' }, 'b.txt': file(2_000_000), 'without.txt': file(null, null), inside: folder({ a: file(1) }) })
  await look('a.txt', '{Alt>}{Enter}{/Alt}')
  await says('/srv/backup/looks/a.txt')
  await says('1.23 kB (1,234 bytes)')
  await says('rw-r--r--')
  expect(within(dialog()).getByRole('region', { name: 'Not known' }).textContent).toContain('created')
  expect(within(dialog()).queryByRole('region', { name: 'Checksums' })).toBeNull()
  await says('The whole file is read for that, 1.23 kB.')
  await user.click(within(dialog()).getByRole('button', { name: 'Work out the checksum' }))
  await says('SHA-256d7a8fbb3')
  // It belongs to this file and not to the next one.
  await user.click(within(dialog()).getByRole('button', { name: 'Next' }))
  await says('looks/b.txt')
  expect(within(dialog()).queryByRole('region', { name: 'Checksums' })).toBeNull()
  await leave()

  await user.click(await row('a.txt'))
  await user.keyboard('{Control>}a{/Control}{Alt>}{Enter}{/Alt}')
  await says('4: 3 files, 1 folder')
  await says('At least 2.00 MB (2,001,234 bytes), without what is in the folders')
  await says('Without a time1 file')
})

test('a link and a pipe have details too', async () => {
  show({ link: { kind: 'link', size: null, mtime: null }, pipe: { kind: 'special', size: null, mtime: null } })
  await look('link', '{Alt>}{Enter}{/Alt}')
  await says('KindSymbolic link')
  await says('Leads to../elsewhere')
  await user.click(within(dialog()).getByRole('button', { name: 'Next' }))
  await says('KindPipe, socket or device')
  expect(within(dialog()).queryByText('The engine did not accept the request')).toBeNull()
})

test('an old version is shown from the list of versions', async () => {
  act(() => navigate('files', { left: 'c_h8d3k6v9n2qs:', right: 'local:srv' }, { replace: true }))
  render(
    <EngineProvider store={store}>
      <FilesScreen />
    </EngineProvider>,
  )
  await user.pointer({ keys: '[MouseRight]', target: await row('index.html') })
  await user.click(screen.getByRole('menuitem', { name: 'Old versions…' }))
  const [, second] = await screen.findAllByRole('button', { name: /^Preview: / })
  await user.click(second as HTMLElement)
  await screen.findByRole('region', { name: 'Text of index.html' })
  const [, preview] = screen.getAllByRole('dialog')
  await user.click(within(preview as HTMLElement).getAllByRole('button', { name: 'Close' })[0] as HTMLElement)
  expect(screen.getAllByRole('dialog')).toHaveLength(1)
})

test('on a Mac, the keys of the Finder work, and the menus name them', async () => {
  vi.spyOn(navigator, 'platform', 'get').mockReturnValue('MacIntel')
  show({ 'a.txt': { ...file(5), content: 'first' }, 'b.txt': { ...file(6), content: 'second' }, deep: folder({ 'c.txt': file(1) }) })
  await look('a.txt', ' ')
  await says('first')
  await user.keyboard('{ArrowDown}')
  await says('second')
  await user.keyboard(' ')
  expect(screen.queryByRole('dialog')).toBeNull()
  // Whoever holds the key for a moment too long sees it once, and not again and again.
  fireEvent.keyDown(document.activeElement as Element, { key: ' ', repeat: true })
  expect(screen.queryByRole('dialog')).toBeNull()
  await look('a.txt', ' ')
  fireEvent.keyDown(document.activeElement as Element, { key: ' ', repeat: true })
  await says('first')
  await user.keyboard(' ')
  await look('b.txt', '{Meta>}i{/Meta}')
  await says('Details: b.txt')
  await leave()

  await user.click(await row('deep'))
  await user.keyboard('{Meta>}{ArrowDown}{/Meta}')
  await user.click(await row('c.txt'))
  await user.keyboard('{Meta>}{ArrowUp}{/Meta}')
  await user.pointer({ target: await row('a.txt'), keys: '[MouseRight]' })
  const key = (name: string) => screen.getByRole('menuitem', { name: new RegExp(`^${name}`) }).querySelector('kbd')?.textContent
  expect(['Copy to', 'Copy(?! t)', 'Delete', 'Details', 'New file', 'Rename'].map(key)).toEqual(['⌘↩', '⌘C', '⌘⌫', '⌥↩', '⇧F7', 'F2'])
})

test('elsewhere, the space bar changes the selection, and the menus say Ctrl', async () => {
  show({ 'a.txt': { ...file(5), content: 'first' } })
  await look('a.txt', ' ')
  expect(screen.queryByRole('dialog')).toBeNull()
  expect((await row('a.txt')).getAttribute('aria-selected')).toBe('false')
  await look('a.txt', '{Meta>}i{/Meta}') // that key is for the desktop there
  expect(screen.queryByRole('dialog')).toBeNull()
  await user.pointer({ target: await row('a.txt'), keys: '[MouseRight]' })
  expect(screen.getByRole('menuitem', { name: /^Copy(?! t)/ }).textContent).toBe('CopyCtrl+C')
})

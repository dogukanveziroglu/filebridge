import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { describe, expect, test, vi } from 'vitest'
import { EngineError } from '../engine/errors'
import { EngineProvider } from '../engine/hooks'
import { signedIn } from '../test/engine'
import { Breadcrumb } from './Breadcrumb'
import { Button } from './Button'
import { ConfirmDialog } from './ConfirmDialog'
import { Dialog } from './Dialog'
import { ErrorPanel } from './ErrorPanel'
import { Checkbox, PasswordField, Select, Switch, TextField } from './Field'
import { MenuButton } from './Menu'
import { Name } from './Name'
import { ProgressBar } from './Progress'
import { SplitPane } from './SplitPane'
import { Tabs } from './Tabs'
import { toast, Toasts } from './Toast'

test('a button that cannot be used can say why, also to those without a mouse', async () => {
  const user = userEvent.setup()
  const onClick = vi.fn<() => void>()
  render(
    <Button off="There is nothing here." onClick={onClick}>
      Go
    </Button>,
  )
  await user.tab()
  const button = screen.getByRole('button', { name: 'Go' })
  expect(document.activeElement).toBe(button)
  expect(button.getAttribute('aria-disabled')).toBe('true')
  expect(button.getAttribute('aria-description')).toBe('There is nothing here.')
  await user.click(button)
  expect(onClick).not.toHaveBeenCalled()
})

test('a busy button keeps the focus and ignores clicks', async () => {
  const user = userEvent.setup()
  const onClick = vi.fn<() => void>()
  const onSubmit = vi.fn<(event: React.FormEvent) => void>((event) => event.preventDefault())
  render(
    <form onSubmit={onSubmit}>
      <Button busy submit onClick={onClick}>
        Save
      </Button>
    </form>,
  )
  const button = screen.getByRole('button', { name: 'Save' })
  await user.click(button)
  await user.keyboard('{Enter}')
  expect(document.activeElement).toBe(button)
  expect(onClick).not.toHaveBeenCalled()
  expect(onSubmit).not.toHaveBeenCalled()
})

test('fields are connected with their label, hint and error', async () => {
  const user = userEvent.setup()
  const onChange = vi.fn<(value: string) => void>()
  const { rerender } = render(<TextField label="Port" hint="Usually 22" value="" onChange={onChange} />)
  const field = screen.getByRole('textbox', { name: 'Port' })
  const note = () => document.getElementById(field.getAttribute('aria-describedby') ?? '')?.textContent
  expect(note()).toBe('Usually 22')
  await user.type(field, '7')
  expect(onChange).toHaveBeenCalledWith('7')
  rerender(<TextField label="Port" hint="Usually 22" error="Not a number" value="x" onChange={onChange} />)
  expect(field.getAttribute('aria-invalid')).toBe('true')
  expect(note()).toBe('Not a number')
})

test('a password is hidden until the user asks to see it', async () => {
  const user = userEvent.setup()
  render(<PasswordField label="Password" value="secret" onChange={() => {}} />)
  const field = screen.getByLabelText('Password')
  expect(field.getAttribute('type')).toBe('password')
  await user.click(screen.getByRole('button', { name: 'Show: Password' }))
  expect(field.getAttribute('type')).toBe('text')
  await user.click(screen.getByRole('button', { name: 'Hide: Password' }))
  expect(field.getAttribute('type')).toBe('password')
})

test('select, checkbox and switch report the new value', async () => {
  const user = userEvent.setup()
  const onChange = vi.fn<(value: string | boolean) => void>()
  render(
    <>
      <Select label="Region" value="a" onChange={onChange} options={[{ value: 'a', label: 'A' }, { value: 'b', label: 'B' }]} />
      <Checkbox label="Encrypt" checked={false} mixed onChange={onChange} />
      <Switch label="Hidden files" checked onChange={onChange} />
    </>,
  )
  await user.selectOptions(screen.getByRole('combobox', { name: 'Region' }), 'b')
  expect(screen.getByRole<HTMLInputElement>('checkbox', { name: 'Encrypt' }).indeterminate).toBe(true)
  await user.click(screen.getByRole('checkbox', { name: 'Encrypt' }))
  await user.click(screen.getByRole('switch', { name: 'Hidden files' }))
  expect(onChange.mock.calls.flat()).toEqual(['b', true, false])
})

test('arrow keys go through the tabs', async () => {
  const user = userEvent.setup()
  function Two() {
    const [tab, setTab] = useState<'a' | 'b'>('a')
    return (
      <Tabs label="Views" tabs={[{ id: 'a', label: 'All' }, { id: 'b', label: 'Failed', extra: 3 }]} value={tab} onChange={setTab}>
        content of {tab}
      </Tabs>
    )
  }
  render(<Two />)
  await user.tab()
  await user.keyboard('{ArrowRight}')
  expect(screen.getByRole('tabpanel', { name: /Failed/ }).textContent).toBe('content of b')
  expect(document.activeElement).toBe(screen.getByRole('tab', { name: /Failed/ }))
  await user.keyboard('{ArrowRight}')
  expect(screen.getByRole('tab', { selected: true }).textContent).toBe('All')
  await user.keyboard('{ArrowLeft}')
  expect(screen.getByRole('tab', { selected: true }).textContent).toBe('Failed3')
})

test('a menu works with the keyboard and gives the focus back', async () => {
  const user = userEvent.setup()
  const onSelect = vi.fn<(what: string) => void>()
  const item = (label: string, more = {}) => ({ label, onSelect: () => onSelect(label), ...more })
  render(<MenuButton label="Actions" items={[item('Open'), item('Rename', { disabled: true }), 'separator', item('Delete', { shortcut: 'Del' })]} />)
  const button = screen.getByRole('button', { name: 'Actions' })
  button.focus()
  await user.keyboard('{ArrowDown}')
  expect(document.activeElement?.textContent).toBe('Open')
  await user.keyboard('{ArrowDown}{Enter}')
  expect(onSelect).not.toHaveBeenCalled()
  await user.keyboard('d{Enter}')
  expect(onSelect.mock.calls).toEqual([['Delete']])
  expect(screen.queryByRole('menu')).toBeNull()
  expect(document.activeElement).toBe(button)
  await user.click(button)
  await user.keyboard('{Escape}')
  expect(screen.queryByRole('menu')).toBeNull()
  await user.click(button)
  await user.click(document.body)
  expect(screen.queryByRole('menu')).toBeNull()
})

test('a dialog sends its form with Enter and asks to be closed', async () => {
  const user = userEvent.setup()
  const onSubmit = vi.fn<() => void>()
  const onClose = vi.fn<() => void>()
  render(
    <Dialog title="Rename" onClose={onClose} onSubmit={onSubmit} footer={<Button submit>Rename</Button>}>
      <TextField label="Name" value="a" onChange={() => {}} />
    </Dialog>,
  )
  const dialog = screen.getByRole('dialog', { name: 'Rename' })
  await user.type(screen.getByLabelText('Name'), '{Enter}')
  expect(onSubmit).toHaveBeenCalledOnce()
  act(() => void dialog.dispatchEvent(new Event('cancel', { cancelable: true }))) // what Escape does
  await user.click(screen.getByRole('button', { name: 'Close' }))
  expect(onClose).toHaveBeenCalledTimes(2)
})

test('the form of a dialog in the form of another one is sent alone', async () => {
  const user = userEvent.setup()
  const sent: string[] = []
  render(
    <Dialog title="Choose" onClose={() => {}} onSubmit={() => sent.push('Choose')}>
      <Dialog title="Trust" onClose={() => {}} onSubmit={() => sent.push('Trust')} footer={<Button submit>Yes</Button>}>
        content
      </Dialog>
    </Dialog>,
  )
  await user.click(screen.getByRole('button', { name: 'Yes' }))
  expect(sent).toEqual(['Trust'])
})

test('a dialog that the browser closes by force opens again until the parent agrees', () => {
  const onClose = vi.fn<() => void>()
  render(
    <Dialog title="Rename" onClose={onClose}>
      content
    </Dialog>,
  )
  const dialog = screen.getByRole<HTMLDialogElement>('dialog')
  act(() => dialog.close())
  expect(onClose).toHaveBeenCalledOnce()
  expect(dialog.open).toBe(true)
})

test('a confirmation stays open while it runs, and when it fails', async () => {
  const user = userEvent.setup()
  const onClose = vi.fn<() => void>()
  let fail: (err: Error) => void = () => {}
  const onConfirm = vi.fn<() => Promise<void>>(() => new Promise((_, reject) => (fail = reject)))
  render(<ConfirmDialog title="Delete “A”?" confirm="Delete" danger onConfirm={onConfirm} onClose={onClose} />)
  expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Cancel' }))
  await user.click(screen.getByRole('button', { name: 'Delete' }))
  await user.click(screen.getByRole('button', { name: 'Delete' }))
  await user.click(screen.getByRole('button', { name: 'Close' }))
  expect(onConfirm).toHaveBeenCalledOnce()
  expect(onClose).not.toHaveBeenCalled()
  await act(async () => fail(new EngineError({ code: 'store_save_failed', message: 'the disk is full', retryable: false })))
  expect(screen.getByRole('alert').textContent).toContain('The disk is full.')
  onConfirm.mockResolvedValue()
  await user.click(screen.getByRole('button', { name: 'Delete' }))
  expect(onClose).toHaveBeenCalledOnce()
})

test('a question stays open if there is something else to ask by now', async () => {
  const user = userEvent.setup()
  const onClose = vi.fn<() => void>()
  const onConfirm = vi.fn<() => Promise<boolean>>().mockResolvedValueOnce(false).mockResolvedValue(true)
  render(<ConfirmDialog title="Delete 2 things?" confirm="Delete" danger onConfirm={onConfirm} onClose={onClose} />)
  const button = screen.getByRole('button', { name: 'Delete' })
  await user.click(button)
  expect(onConfirm).toHaveBeenCalledOnce()
  expect(onClose).not.toHaveBeenCalled()
  expect(button.getAttribute('aria-busy')).toBeNull()
  await user.click(button)
  expect(onClose).toHaveBeenCalledOnce()
})

/** A click as a browser sends it, at a time. `detail` says which one of a double click it is, and is 0 for a key. */
async function clickAt(button: HTMLElement, time: number, detail = 1) {
  const clock = vi.spyOn(performance, 'now').mockReturnValue(time)
  const event = new MouseEvent('click', { bubbles: true, cancelable: true, detail })
  Object.defineProperty(event, 'timeStamp', { value: time })
  await act(async () => void fireEvent(button, event))
  clock.mockRestore()
}

test('a click that was meant for what was there before does not answer a question', async () => {
  const onConfirm = vi.fn<() => Promise<boolean>>().mockResolvedValue(false)
  // The question and the clicks have the same clock, which does not go on by itself.
  const start = performance.now()
  const clock = vi.spyOn(performance, 'now').mockReturnValue(start)
  render(<ConfirmDialog title="Delete “A”?" confirm="Delete" danger onConfirm={onConfirm} onClose={() => {}} />)
  clock.mockRestore()
  const button = screen.getByRole('button', { name: 'Delete' })
  await clickAt(button, start + 100)
  // Somebody has made the time for a double click longer.
  await clickAt(button, start + 900, 2)
  await clickAt(button, start + 1200, 3)
  expect(onConfirm).not.toHaveBeenCalled()
  await clickAt(button, start + 5000)
  expect(onConfirm).toHaveBeenCalledOnce()

  // There is another question from then on, at the same place.
  expect(button.getAttribute('aria-busy')).toBeNull()
  await clickAt(button, start + 5200)
  await clickAt(button, start + 5900, 2)
  expect(onConfirm).toHaveBeenCalledOnce()
  // Whoever works with the keys has to go to this button first.
  await clickAt(button, start + 5200, 0)
  expect(onConfirm).toHaveBeenCalledTimes(2)
})

test('a click that comes just when a question can be answered is not an answer', async () => {
  const onConfirm = vi.fn<() => Promise<boolean>>().mockResolvedValue(false)
  const question = (off?: string) => <ConfirmDialog title="Send it there?" confirm="Send it" off={off} onConfirm={onConfirm} onClose={() => {}} />
  const start = performance.now()
  const { rerender } = render(question('filebridge is still looking.'))
  const button = screen.getByRole('button', { name: 'Send it' })
  await clickAt(button, start + 5000)
  const clock = vi.spyOn(performance, 'now').mockReturnValue(start + 6000)
  rerender(question())
  clock.mockRestore()
  await clickAt(button, start + 6100)
  expect(onConfirm).not.toHaveBeenCalled()
  await clickAt(button, start + 7000)
  expect(onConfirm).toHaveBeenCalledOnce()
})

test('the keys begin at the button that does nothing, also when the first answer has led to an error', async () => {
  const user = userEvent.setup()
  const onClose = vi.fn<() => void>()
  const onConfirm = vi.fn<() => Promise<void>>().mockRejectedValue(new EngineError({ code: 'in_use', message: 'it is in use', retryable: false }))
  render(<ConfirmDialog title="Delete “A”?" confirm="Delete" danger onConfirm={onConfirm} onClose={onClose} />)
  await user.keyboard('{Tab}{Enter}')
  await screen.findByRole('alert')
  await user.keyboard('{Enter}')
  expect(onConfirm).toHaveBeenCalledOnce()
  expect(onClose).toHaveBeenCalledOnce()
})

test('without an answer, no button of a question says that everything stays', async () => {
  const user = userEvent.setup()
  const onConfirm = vi.fn<() => Promise<void>>()
  onConfirm.mockRejectedValueOnce(new EngineError({ code: 'engine_unreachable', message: 'no answer', retryable: true }))
  onConfirm.mockRejectedValueOnce(new EngineError({ code: 'store_save_failed', message: 'the disk is full', retryable: false }))
  render(<ConfirmDialog title="Delete “A”?" confirm="Delete" dismiss="Keep it" danger onConfirm={onConfirm} onClose={() => {}} />)
  await user.click(screen.getByRole('button', { name: 'Delete' }))
  expect(await screen.findByText('It may have happened all the same, so look at the list before you try again.')).toBeTruthy()
  expect(screen.queryByRole('button', { name: 'Keep it' })).toBeNull()
  expect(document.activeElement?.textContent).toBe('Close')
  // The next one is a refusal, so nothing has happened.
  await user.click(screen.getByRole('button', { name: 'Delete' }))
  expect(await screen.findByText('The disk is full.')).toBeTruthy()
  expect(screen.getByRole('button', { name: 'Keep it' })).toBeTruthy()
  expect(screen.queryByText(/all the same/)).toBeNull()
})

test('a screen reader is told what a question says', () => {
  render(
    <ConfirmDialog title="Delete “A”?" confirm="Delete" danger onConfirm={() => {}} onClose={() => {}}>
      <p>Nobody can bring it back.</p>
    </ConfirmDialog>,
  )
  const told = document.getElementById(screen.getByRole('dialog').getAttribute('aria-describedby') ?? '')
  expect(told?.textContent).toBe('Nobody can bring it back.')
})

describe('the same message again', () => {
  const texts = () => [...screen.getByRole('status').querySelectorAll('p')].map((text) => text.textContent)
  const show = (text: string, to?: string, onSelect = () => {}) =>
    act(() => void toast({ text, tone: 'danger', action: { label: 'Show it', onSelect, ...(to !== undefined && { to }) } }))
  const closeAll = async () => {
    for (const button of screen.queryAllByRole('button', { name: 'Close this message' })) await userEvent.click(button)
  }

  test('is there once, says it once more, and keeps the focus in it', async () => {
    const [first, second] = [vi.fn<() => void>(), vi.fn<() => void>()]
    render(<Toasts />)
    show('It is in use', 't_1', first)
    show('It is broken', 't_1')
    const [button] = screen.getAllByRole('button', { name: 'Show it' })
    act(() => button?.focus())
    const said = screen.getByText('It is in use')
    show('It is in use', 't_1', second)
    expect(texts()).toEqual(['It is in use', 'It is broken'])
    // A screen reader hears only what is new.
    expect(screen.getByText('It is in use')).not.toBe(said)
    expect(document.activeElement).toBe(button)
    await userEvent.keyboard('{Enter}')
    expect([first, second].map(({ mock }) => mock.calls.length)).toEqual([0, 1])
    await closeAll()
  })

  test('is another one if its button leads to something else, or if nobody knows that', async () => {
    render(<Toasts />)
    show('Putting back 1 entry', 't_1')
    show('Putting back 1 entry', 't_2')
    expect(texts()).toHaveLength(2)
    await closeAll()
    show('Putting back 1 entry')
    show('Putting back 1 entry')
    act(() => void toast({ text: 'Putting back 1 entry' }))
    expect(texts()).toHaveLength(3)
    act(() => void toast({ text: 'Putting back 1 entry' }))
    expect(texts()).toHaveLength(3)
    await closeAll()
  })

  test('is not the one that goes when there is no room for more', async () => {
    render(<Toasts />)
    for (const text of ['one', 'two', 'three', 'four', 'one', 'five']) show(text, 't_1')
    expect(texts()).toEqual(['one', 'three', 'four', 'five'])
    await closeAll()
  })

  test('stays as long as a new one', () => {
    vi.useFakeTimers()
    try {
      render(<Toasts />)
      act(() => void toast({ text: 'Copy started' }))
      act(() => void vi.advanceTimersByTime(5000))
      act(() => void toast({ text: 'Copy started' }))
      act(() => void vi.advanceTimersByTime(5000))
      expect(texts()).toEqual(['Copy started'])
      act(() => void vi.advanceTimersByTime(1000))
      expect(texts()).toEqual([])
    } finally {
      vi.useRealTimers()
    }
  })

  test('goes with the one who has said it last', () => {
    render(<Toasts />)
    const takeAway: (() => void)[] = []
    for (let n = 0; n < 2; n++) act(() => void takeAway.push(toast({ text: 'The answer is on its way' })))
    act(() => takeAway[0]?.())
    expect(texts()).toEqual(['The answer is on its way'])
    act(() => takeAway[1]?.())
    expect(texts()).toEqual([])
  })
})

test('messages go away by themselves, errors do not', async () => {
  vi.useFakeTimers()
  try {
    render(<Toasts />)
    act(() => {
      toast({ text: 'Copy started', tone: 'ok' })
      toast({ text: 'bad\u202ename', tone: 'danger' })
    })
    expect(screen.getByRole('status').textContent).toContain('Copy started')
    act(() => void vi.advanceTimersByTime(60_000))
    expect(screen.queryByText('Copy started')).toBeNull()
    act(() => screen.getByRole('button', { name: 'Close this message' }).click())
    expect(screen.getByRole('status').textContent).toBe('')
  } finally {
    vi.useRealTimers()
  }
})

test('the line between two panes moves with the keyboard and is remembered', async () => {
  const user = userEvent.setup()
  const pane = (
    <SplitPane label="Width" name="test">
      <p>left</p>
      <p>right</p>
    </SplitPane>
  )
  const { unmount } = render(pane)
  await user.tab()
  await user.keyboard('{ArrowRight}{ArrowRight}')
  expect(screen.getByRole('separator').getAttribute('aria-valuenow')).toBe('54')
  unmount()
  render(pane)
  expect(screen.getByRole('separator').getAttribute('aria-valuenow')).toBe('54')
  await user.tab()
  await user.keyboard('{End}{ArrowRight}')
  expect(screen.getByRole('separator').getAttribute('aria-valuenow')).toBe('80')
})

test('a long path keeps its beginning and its end, and a menu has the rest', async () => {
  const user = userEvent.setup()
  const onSelect = vi.fn<(name: string) => void>()
  render(<Breadcrumb label="Folder" crumbs={['a', 'b', 'c', 'd', 'e'].map((label) => ({ label, onSelect: () => onSelect(label) }))} />)
  expect(screen.getAllByRole('listitem').map((item) => item.textContent)).toEqual(['a', '', 'd', 'e'])
  expect(screen.getByText('e').closest('button')?.getAttribute('aria-current')).toBe('page')
  await user.click(screen.getByRole('button', { name: 'Folders in between' }))
  await user.click(screen.getByRole('menuitem', { name: 'c' }))
  expect(onSelect).toHaveBeenCalledWith('c')
})

test('a name cannot pretend to be another one', () => {
  render(<Name>{'invoice\u202efdp.exe'}</Name>)
  expect(screen.getByText('invoice\\u202efdp.exe').tagName).toBe('BDI')
})

test('names with the same long beginning keep their different ends in the list and its tips', () => {
  const start = 'a'.repeat(4096)
  const { container } = render(
    <>
      <Name>{`${start}1.txt`}</Name>
      <Name>{`${start}2\u2066.doc`}</Name>
    </>,
  )
  const names = [...container.querySelectorAll('bdi')]
  for (const text of [names.map((one) => one.textContent), names.map((one) => one.getAttribute('data-tip'))]) {
    expect(text[0]).toMatch(/…a*1\.txt$/)
    expect(text[1]).toMatch(/…a*2\\u2066\.doc$/)
  }
})

test('unknown progress has no number, and 99.9 percent is not done', () => {
  const { rerender } = render(<ProgressBar label="Copy" value={null} />)
  const bar = screen.getByRole('progressbar', { name: 'Copy' })
  expect(bar.getAttribute('aria-valuenow')).toBeNull()
  rerender(<ProgressBar label="Copy" value={0.9999} />)
  expect(bar.getAttribute('aria-valuenow')).toBe('99')
})

test('an error panel shows an unknown code and offers another try', async () => {
  const user = userEvent.setup()
  const onRetry = vi.fn<() => void>()
  const error = new EngineError({ code: 'something_new' as 'internal', message: 'the moon is full', retryable: false })
  const { store } = await signedIn()
  render(
    <EngineProvider store={store}>
      <ErrorPanel error={error} onRetry={onRetry} />
    </EngineProvider>,
  )
  expect(screen.getByRole('alert').textContent).toMatch(/Something went wrong.*The moon is full\..*something_new/)
  await user.click(screen.getByRole('button', { name: 'Try again' }))
  expect(onRetry).toHaveBeenCalledOnce()
  store.stop()
})

test.each([
  { connection: 'c_a6n3g5z2wq7t', title: 'Is this web.example.com:22?', button: 'Trust this key', word: '' },
  { connection: 'c_r4j7b2e5yd6m', title: 'Do not connect to 192.0.2.44:22 yet', button: 'Replace the key', word: 'replace' },
])('the user can approve the key of $connection', async ({ connection, title, button, word }) => {
  const user = userEvent.setup()
  const { store } = await signedIn()
  const error: unknown = await store.client.check(connection).catch((err: unknown) => err)
  if (!(error instanceof EngineError)) throw new Error('the fake engine asks for no approval')
  const onRetry = vi.fn<() => void>()
  render(
    <EngineProvider store={store}>
      <ErrorPanel error={error} onRetry={onRetry} />
    </EngineProvider>,
  )
  await user.click(screen.getByRole('button', { name: 'Review the server key' }))
  const dialog = screen.getByRole('dialog', { name: title })
  expect(dialog.textContent).toContain(error.details?.challenge?.fingerprint)
  expect(document.activeElement?.textContent).toBe('Do not connect')
  // A key that has changed needs more than a click.
  const approve = screen.getByRole<HTMLButtonElement>('button', { name: button })
  expect(approve.disabled).toBe(word !== '')
  if (word) await user.type(screen.getByRole('textbox'), word)
  // The second half of a double click on the button before trusts nobody.
  else await clickAt(approve, performance.now() + 900, 2)
  expect(approve.getAttribute('aria-busy')).toBeNull()
  await user.click(approve)
  await waitFor(() => expect(onRetry).toHaveBeenCalledOnce())
  expect((await store.client.check(connection)).complete).toBe(true)
  store.stop()
})

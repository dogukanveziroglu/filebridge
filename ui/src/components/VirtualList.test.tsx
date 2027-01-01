import { act, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useEffect, useState } from 'react'
import { expect, test, vi } from 'vitest'
import { VirtualList, type VirtualListProps } from './VirtualList'

interface Item {
  id: string
  name: string
}

const many = Array.from({ length: 20_000 }, (_, n): Item => ({ id: `i${n}`, name: `file ${n}` }))
const few = ['apple', 'banana', 'blueberry', 'cherry'].map((name): Item => ({ id: name, name }))
const columns = [{ id: 'name', title: 'Name', width: '1fr', sortable: true, render: (item: Item) => item.name }]
const keyOf = (item: Item) => item.id
const textOf = (item: Item) => item.name

// What is selected now, in the order in which it was selected.
const selection: string[] = []

function List(props: Partial<VirtualListProps<Item>>) {
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set())
  useEffect(() => void selection.splice(0, selection.length, ...selected), [selected])
  return (
    <VirtualList label="Files" items={few} columns={columns} keyOf={keyOf} textOf={textOf} selected={selected} onSelect={setSelected} {...props} />
  )
}

const list = () => screen.getByRole('grid', { name: 'Files' })
const current = () => document.getElementById(list().getAttribute('aria-activedescendant') ?? '')?.textContent

test('only the visible rows exist, and the count is the real one', () => {
  render(<List items={many} />)
  expect(screen.getAllByRole('row').length).toBeLessThan(60)
  expect(list().getAttribute('aria-rowcount')).toBe('20001')
})

test('the keyboard reaches the last of 20,000 rows', async () => {
  const user = userEvent.setup()
  render(<List items={many} />)
  await user.tab()
  expect(current()).toBe('file 0')
  expect(selection).toEqual([])
  await user.keyboard('{End}')
  expect(current()).toBe('file 19999')
  expect(selection).toEqual(['i19999'])
  await user.keyboard('{Home}{ArrowDown}{ArrowDown}')
  expect(current()).toBe('file 2')
  await user.keyboard('{ArrowUp}{ArrowUp}{ArrowUp}')
  expect(current()).toBe('file 0')
})

test('Shift extends the selection, Ctrl changes it, Escape ends it', async () => {
  const user = userEvent.setup()
  render(<List />)
  await user.tab()
  await user.keyboard('{ArrowDown}{Shift>}{ArrowDown}{ArrowDown}{/Shift}')
  expect(selection).toEqual(['banana', 'blueberry', 'cherry'])
  await user.keyboard('{Shift>}{ArrowUp}{/Shift}')
  expect(selection).toEqual(['banana', 'blueberry'])
  await user.keyboard('{Control>}{Home} {/Control}')
  expect(selection).toEqual(['banana', 'blueberry', 'apple'])
  await user.keyboard('{Escape}')
  expect(selection).toEqual([])
  await user.keyboard('{Control>}a{/Control}')
  expect(selection).toHaveLength(4)
})

test('the mouse selects one, several or a range', async () => {
  const user = userEvent.setup()
  render(<List />)
  await user.click(screen.getByText('banana'))
  expect(selection).toEqual(['banana'])
  await user.keyboard('{Control>}')
  await user.click(screen.getByText('cherry'))
  expect(selection).toEqual(['banana', 'cherry'])
  await user.keyboard('{/Control}{Shift>}')
  await user.click(screen.getByText('apple'))
  expect(selection).toEqual(['apple', 'banana', 'blueberry', 'cherry'])
  await user.keyboard('{/Shift}')
  // Pressing a selected row keeps all of them, so that they can be dragged. Only a click changes something.
  for (const key of [{}, { shiftKey: true }, { ctrlKey: true }]) {
    fireEvent.mouseDown(screen.getByText('blueberry'), key)
    expect(selection).toHaveLength(4)
  }
  await user.keyboard('{Control>}')
  await user.click(screen.getByText('blueberry'))
  expect(selection).toEqual(['apple', 'banana', 'cherry'])
  await user.keyboard('{/Control}{Shift>}')
  await user.click(screen.getByText('banana'))
  expect(selection).toEqual(['banana', 'blueberry'])
  await user.keyboard('{/Shift}')
  await user.click(screen.getByText('banana'))
  expect(selection).toEqual(['banana'])
})

test('rows that arrive after the focus have a current one, and nothing is selected', async () => {
  const user = userEvent.setup()
  const { rerender } = render(<List items={[]} />)
  await user.tab()
  expect(document.activeElement).toBe(list())
  expect(current()).toBeUndefined()
  rerender(<List />)
  expect(current()).toBe('apple')
  expect(selection).toEqual([])
  await user.keyboard(' ')
  expect(selection).toEqual(['apple'])
})

test('rows that arrive without the focus have no current one', () => {
  const { rerender } = render(<List items={[]} />)
  rerender(<List />)
  expect(current()).toBeUndefined()
})

test('Ctrl+A can mean more than the rows that are there', async () => {
  const user = userEvent.setup()
  const onSelectAll = vi.fn<() => void>()
  render(<List onSelectAll={onSelectAll} />)
  await user.tab()
  await user.keyboard('{Control>}a{/Control}')
  expect(onSelectAll).toHaveBeenCalledTimes(1)
  expect(selection).toEqual([])
})

test('a click into a list without the focus makes that row the current one', () => {
  render(<List />)
  // In Firefox, the focus comes before React has drawn the result of the click.
  act(() => {
    fireEvent.mouseDown(screen.getByText('cherry'))
    list().focus()
  })
  expect(current()).toBe('cherry')
})

test('typing jumps to a name, and one letter goes through all of its names', async () => {
  const user = userEvent.setup()
  vi.spyOn(Date, 'now').mockReturnValue(1_000)
  render(<List />)
  await user.tab()
  await user.keyboard('bl')
  expect(current()).toBe('blueberry')
  vi.spyOn(Date, 'now').mockReturnValue(5_000)
  await user.keyboard('b')
  expect(current()).toBe('banana')
  vi.spyOn(Date, 'now').mockReturnValue(9_000)
  await user.keyboard('b')
  expect(current()).toBe('blueberry')
})

test('Enter and a double click open, the menu key asks for a menu', async () => {
  const user = userEvent.setup()
  const onOpen = vi.fn<(item: Item) => void>()
  const onMenu = vi.fn<(item: Item | null) => void>()
  render(<List onOpen={onOpen} onMenu={onMenu} />)
  await user.dblClick(screen.getByText('cherry'))
  await user.keyboard('{ArrowUp}{Enter}')
  expect(onOpen.mock.calls.map(([item]) => item.name)).toEqual(['cherry', 'blueberry'])
  await user.keyboard('{ContextMenu}')
  await user.pointer({ keys: '[MouseRight]', target: screen.getByText('apple') })
  expect(onMenu.mock.calls.map(([item]) => item?.name)).toEqual(['blueberry', 'apple'])
  expect(selection).toEqual(['apple'])
})

test('the current row follows its item when the items change', () => {
  const { rerender } = render(<List initialKey="cherry" />)
  expect(current()).toBe('cherry')
  rerender(<List initialKey="cherry" items={few.toReversed()} />)
  expect(current()).toBe('cherry')
  expect(screen.getAllByRole('row')[1]?.textContent).toBe('cherry')
})

test('after its item is gone, the row at the same place is the current one', async () => {
  const user = userEvent.setup()
  const { rerender } = render(<List />)
  await user.click(screen.getByText('cherry'))
  rerender(<List items={few.slice(0, 3)} />)
  expect(current()).toBe('blueberry')
})

test('after its item is gone, the keys go on beside it, however many rows have come or gone above it', async () => {
  const user = userEvent.setup()
  const without = (...gone: number[]) => many.filter((_, n) => !gone.includes(n))
  const { rerender } = render(<List items={many} />)
  await user.tab()
  rerender(<List items={many} goTo={{ key: 'i105' }} />)
  expect(current()).toBe('file 105')
  rerender(<List items={[...newer(50), ...many]} />)
  rerender(<List items={[...newer(50), ...without(105)]} />)
  expect(current()).toBe('file 106')
  // Both at once, and the place goes on moving.
  rerender(<List items={[...newer(90), ...without(3, 105, 106)]} />)
  expect(current()).toBe('file 107')
  rerender(<List items={[...newer(99), ...many.slice(0, 100)]} />)
  expect(current()).toBe('file 99')
  // It is the same one again when it comes back, for example from behind a filter.
  rerender(<List items={many} />)
  expect(current()).toBe('file 105')
  await user.keyboard('{ArrowDown}')
  expect(selection).toEqual(['i106'])
})

test('the header sorts, and a screen can take a key for itself', async () => {
  const user = userEvent.setup()
  const onSort = vi.fn<(sort: object) => void>()
  render(
    <List
      sort={{ column: 'name', descending: false }}
      onSort={onSort}
      onKeyDown={(event) => event.key === 'End' && event.preventDefault()}
    />,
  )
  expect(screen.getByRole('columnheader').getAttribute('aria-sort')).toBe('ascending')
  await user.click(screen.getByRole('button', { name: 'Name' }))
  expect(onSort).toHaveBeenCalledWith({ column: 'name', descending: true })
  act(() => list().focus())
  await user.keyboard('{End}')
  expect(current()).toBe('apple')
})

test('without items it shows what the caller says', () => {
  render(<List items={[]} empty={<p>This folder is empty</p>} />)
  expect(screen.getByText('This folder is empty')).toBeTruthy()
  expect(list().getAttribute('aria-activedescendant')).toBeNull()
})

test('a row can be made the current one, once for each time that it is asked for', async () => {
  const user = userEvent.setup()
  const { rerender } = render(<List items={many} />)
  await user.tab()
  const goTo = { key: 'i500' }
  rerender(<List items={many} goTo={goTo} />)
  expect(current()).toBe('file 500')
  await user.keyboard('{Shift>}{ArrowDown}{/Shift}')
  expect(selection).toEqual(['i500', 'i501'])
  // The same wish does not come back with the next change of the rows.
  rerender(<List items={many.slice(0, 1000)} goTo={goTo} />)
  expect(current()).toBe('file 501')
  rerender(<List items={many} goTo={{ key: 'i500' }} />)
  expect(current()).toBe('file 500')
})

// Rows are 28 pixels high without a style sheet.
const placeOf = (name: string) => (list().scrollTop - Number.parseInt(screen.getByText(name).closest<HTMLElement>('[role="row"]')?.style.top ?? '', 10)) / 28
const newer = (count: number) => Array.from({ length: count }, (_, n): Item => ({ id: `new ${count - n}`, name: `new ${count - n}` }))

function scrollTo(row: number) {
  list().scrollTop = row * 28
  fireEvent.scroll(list())
}

test('new rows above do not move what the user looks at', () => {
  const onHold = vi.fn<(key: string | null) => void>()
  const { rerender } = render(<List items={many} onHold={onHold} />)
  scrollTo(100)
  expect(onHold).toHaveBeenLastCalledWith('i100')
  const place = placeOf('file 105')
  rerender(<List items={[...newer(3), ...many]} onHold={onHold} />)
  expect(placeOf('file 105')).toBe(place)
  // The one at the top of the visible part has gone, and another one above it.
  rerender(<List items={[...newer(5), ...many.filter(({ id }) => id !== 'i100' && id !== 'i7')]} onHold={onHold} />)
  expect(placeOf('file 105')).toBe(place)
  expect(onHold).toHaveBeenLastCalledWith('i101')
})

test('a list that does not ask for it stays where it is', () => {
  const { rerender } = render(<List items={many} />)
  scrollTo(100)
  rerender(<List items={[...newer(3), ...many]} />)
  expect(list().scrollTop).toBe(2800)
})

test('at the top, new rows come into sight unless the pointer is on a row', () => {
  const onHold = vi.fn<(key: string | null) => void>()
  const { rerender } = render(<List items={many} onHold={onHold} />)
  rerender(<List items={[...newer(2), ...many]} onHold={onHold} />)
  expect(list().scrollTop).toBe(0)
  expect(onHold).toHaveBeenLastCalledWith(null)

  fireEvent.pointerEnter(screen.getByText('file 5'))
  const place = placeOf('file 5')
  for (const count of [4, 90]) {
    rerender(<List items={[...newer(count), ...many]} onHold={onHold} />)
    expect(placeOf('file 5')).toBe(place)
    expect(onHold).toHaveBeenLastCalledWith('i5')
  }
  fireEvent.pointerLeave(screen.getByText('file 5'))
  expect(list().scrollTop).toBe(0)
  expect(screen.getByText('new 90')).toBeTruthy()
  expect(onHold).toHaveBeenLastCalledWith(null)
})

test('where the user has scrolled to stays when the pointer leaves', () => {
  const { rerender } = render(<List items={many} onHold={() => {}} />)
  fireEvent.pointerEnter(screen.getByText('file 5'))
  rerender(<List items={[...newer(50), ...many]} onHold={() => {}} />)
  scrollTo(60)
  fireEvent.pointerLeave(screen.getByText('file 5'))
  expect(list().scrollTop).toBe(60 * 28)
  // The row below the pointer has gone, so the first one in sight stays.
  fireEvent.pointerEnter(screen.getByText('file 15'))
  rerender(<List items={[...newer(55), ...many.filter(({ id }) => id !== 'i15')]} onHold={() => {}} />)
  expect(list().scrollTop).toBe(65 * 28)
  // If all of these are gone, the list does not jump back to its top.
  rerender(<List items={newer(55)} onHold={() => {}} />)
  expect(list().scrollTop).toBe(65 * 28)
})

test('on a Mac, a click with Ctrl opens the menu for what is selected', () => {
  vi.spyOn(navigator, 'platform', 'get').mockReturnValue('MacIntel')
  const onMenu = vi.fn<(item: Item | null) => void>()
  render(<List onMenu={onMenu} />)
  const row = (name: string) => screen.getByRole('row', { name })
  const click = (name: string, keys: object) => {
    fireEvent.mouseDown(row(name), keys)
    if ('ctrlKey' in keys) fireEvent.contextMenu(row(name), keys)
    fireEvent.mouseUp(row(name), keys)
    fireEvent.click(row(name), keys)
  }
  click('apple', {})
  click('banana', { metaKey: true })
  click('banana', { ctrlKey: true })
  expect(selection).toEqual(['apple', 'banana'])
  click('cherry', { ctrlKey: true })
  expect(selection).toEqual(['cherry'])
  expect(onMenu.mock.calls.map(([item]) => item?.id)).toEqual(['banana', 'cherry'])
})

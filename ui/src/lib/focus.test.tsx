import { act, render, screen, waitFor } from '@testing-library/react'
import { useRef } from 'react'
import { expect, test, vi } from 'vitest'
import { useFocusInSight, useKeptFocus } from './focus'

const next = vi.fn<(near: Element) => HTMLElement | null>((near) => near.closest('li'))

function List({ rows }: { rows: string[] }) {
  const box = useRef<HTMLUListElement>(null)
  useKeptFocus(box, next)
  return (
    <ul ref={box} aria-label="Rows">
      {rows.map((row) => (
        <li key={row} tabIndex={-1} aria-label={row}>
          {!row.endsWith('!') && <button type="button">{row}</button>}
        </li>
      ))}
    </ul>
  )
}

const focus = (name: string) => act(() => screen.getByRole('button', { name }).focus())
const focused = () => document.activeElement?.getAttribute('aria-label')

test('the focus goes to the neighbour of what went away', async () => {
  const { rerender } = render(<List rows={['a', 'b', 'c']} />)
  focus('b')
  rerender(<List rows={['a', 'c']} />)
  await waitFor(() => expect(focused()).toBe('c'))
  focus('c')
  rerender(<List rows={['a']} />)
  await waitFor(() => expect(focused()).toBe('a'))
})

test('it stays alone when the focus is somewhere else, or when nothing took it away', async () => {
  const { rerender } = render(
    <>
      <List rows={['a', 'b']} />
      <button type="button">outside</button>
    </>,
  )
  next.mockClear()
  focus('a')
  focus('outside')
  rerender(
    <>
      <List rows={['b']} />
      <button type="button">outside</button>
    </>,
  )
  await act(async () => {})
  expect(document.activeElement?.textContent).toBe('outside')
  // A click next to everything takes the focus away too, and that is what the user wanted.
  focus('b')
  act(() => screen.getByRole('button', { name: 'b' }).blur())
  rerender(
    <>
      <List rows={['b', 'c']} />
      <button type="button">outside</button>
    </>,
  )
  await act(async () => {})
  expect(document.activeElement).toBe(document.body)
  expect(next).not.toHaveBeenCalled()
})

test('what the keys have reached comes into sight again when the rows have their real height, unless the focus has gone on', async () => {
  const seen = vi.spyOn(HTMLElement.prototype, 'scrollIntoView').mockImplementation(function (this: HTMLElement) {
    shown.push(this.textContent ?? '')
  })
  const shown: string[] = []
  function Long() {
    const box = useRef<HTMLDivElement>(null)
    useFocusInSight(box)
    return (
      <div ref={box}>
        <button type="button">first</button>
        <button type="button">last</button>
      </div>
    )
  }
  const { unmount } = render(<Long />)
  focus('first')
  focus('last')
  await waitFor(() => expect(shown).toEqual(['last', 'last', 'last']))
  focus('first')
  unmount()
  await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)))
  expect(shown).toHaveLength(3)
  seen.mockRestore()
})

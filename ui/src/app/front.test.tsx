import { act, render, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { EngineProvider } from '../engine/hooks'
import { EngineStore } from '../engine/store'
import { FakeEngine } from '../fake/engine'
import { memorySession } from '../test/engine'
import { useFront } from './front'

let fake: FakeEngine
let store: EngineStore
let focus: boolean

beforeEach(async () => {
  focus = true
  vi.spyOn(document, 'hasFocus').mockImplementation(() => focus)
  fake = new FakeEngine()
  store = new EngineStore({ session: memorySession(), fetch: fake.fetch, retryFirst: 5, retryMost: 5 })
  await act(() => store.start(fake.ticket()))
})
afterEach(() => {
  store.stop()
  vi.restoreAllMocks()
})

function Page() {
  useFront(20)
  return null
}

const inFront = () => fake.inFront.map(({ front }) => front)

test('the engine hears when somebody begins and stops to look, and again and again in between', async () => {
  const { unmount } = render(
    <EngineProvider store={store}>
      <Page />
    </EngineProvider>,
  )
  await waitFor(() => expect(inFront().slice(0, 3)).toEqual([true, true, true]))
  focus = false
  act(() => void window.dispatchEvent(new Event('blur')))
  await waitFor(() => expect(inFront().at(-1)).toBe(false))
  const count = inFront().length
  await new Promise((resolve) => setTimeout(resolve, 60))
  expect(inFront()).toHaveLength(count)
  focus = true
  act(() => void window.dispatchEvent(new Event('focus')))
  await waitFor(() => expect(inFront().at(-1)).toBe(true))
  unmount()
  await waitFor(() => expect(inFront().at(-1)).toBe(false))
  expect(new Set(fake.inFront.map(({ page }) => page)).size).toBe(1)
})

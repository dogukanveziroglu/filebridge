import { act, render, waitFor } from '@testing-library/react'
import { expect, test, vi } from 'vitest'
import { EngineProvider } from '../engine/hooks'
import { signedIn } from '../test/engine'
import { App } from './App'

const drawn = vi.hoisted(() => ({ times: 0 }))
vi.mock('../screens/files', () => ({
  FilesScreen: () => {
    drawn.times++
    return null
  },
}))

test('news about files that were not sent draw only what shows them', async () => {
  const { fake, store } = await signedIn({ news: 0 })
  render(
    <EngineProvider store={store}>
      <App />
    </EngineProvider>,
  )
  const count = (n: number) => waitFor(() => expect(store.getState().changes.data).toHaveLength(n))
  act(() => void fake.changes.add('c_k3v7m2q9ab4x', 'daily/first.jpg')) // from now on, there is a link to the list
  await count(1)
  drawn.times = 0
  for (let n = 2; n <= 6; n++) {
    act(() => void fake.changes.add('c_k3v7m2q9ab4x', `daily/${n}.jpg`))
    await count(n)
  }
  expect(drawn.times).toBe(0)
  store.stop()
})

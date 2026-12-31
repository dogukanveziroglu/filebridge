import { expect, test } from 'vitest'
import { load, type Saved, save } from './saved'

const pane = (path: string): Saved['left'] => ({
  trail: { places: [{ connection: 'local', path: '' }, { connection: 'local', path }], at: 1, from: null },
  sort: { column: 'size', descending: true },
  showHidden: true,
  filter: { place: `local:${path}`, text: 'abc' },
})

test('everything is there again after a reload', () => {
  const state: Saved = { left: pane('a'), right: pane('b:c'), active: 'right', onConflict: 'skip' }
  save(state)
  expect(load()).toEqual({ ...state, isNew: false })
})

test('the next tab gets the look of the lists, but no names of folders and no rule', () => {
  save({ left: pane('secret plans'), right: pane('b'), active: 'right', onConflict: 'skip' })
  const kept = Array.from({ length: localStorage.length }, (_, n) => localStorage.getItem(localStorage.key(n) ?? ''))
  expect(kept.join()).toContain('size')
  expect(kept.join()).not.toContain('secret')
  sessionStorage.clear()
  const { left, onConflict, isNew } = load()
  expect(isNew).toBe(true) // so it begins where the engine says
  expect(left).toMatchObject({ sort: { column: 'size', descending: true }, showHidden: true, trail: { places: [] } })
  expect(onConflict).toBe('keep_both')
})

test('the order of the hits of a search is not that of a folder', () => {
  save({ left: { ...pane('a'), sort: { column: 'folder', descending: true } }, right: { ...pane('b'), sort: { column: 'name', descending: true } }, active: 'left', onConflict: 'skip' })
  expect(load()).toMatchObject({ left: { sort: { column: 'name', descending: false } }, right: { sort: { column: 'name', descending: true } } })
})

test.each(['', '{', 'null', '[]', '{"left":{"places":[1],"at":0,"sort":7,"filter":"x"}}', '{"left":{"places":["local:a"],"at":9}}'])(
  'stored nonsense is ignored: %s',
  (text) => {
    sessionStorage.setItem('filebridge.files', text)
    const { left, onConflict } = load()
    expect(left).toEqual({
      trail: { places: [], at: -1, from: null },
      sort: { column: 'name', descending: false },
      showHidden: false,
      filter: { place: '', text: '' },
    })
    expect(onConflict).toBe('keep_both')
  },
)

import { expect, test } from 'vitest'
import { isInTrash, isTemporary, isTrash } from './trash'

test('the names of the trash are known in every form that the engine gives them', () => {
  const trash = ['.filebridge-trash', 'filebridge-trash', '.Filebridge-Trash', '.filebridge-trash-2026-12-23_140322_k3v9']
  for (const name of trash) expect(isTrash(name)).toBe(true)
  for (const name of ['filebridge-trashes', 'my.filebridge-trash', 'trash', '']) expect(isTrash(name)).toBe(false)
  expect(isInTrash('photos/.filebridge-trash/2026/a.jpg')).toBe(true)
  expect(isInTrash('photos/a.jpg')).toBe(false)
})

test('unfinished files are known by their names', () => {
  for (const name of ['.fb-i_12ab.partial', 'fb-x.partial']) expect(isTemporary(name)).toBe(true)
  for (const name of ['fb-.partial', 'a.partial', 'fb-notes.txt']) expect(isTemporary(name)).toBe(false)
})

import { expect, test } from 'vitest'
import cases from '../lib/names.cases.json'
import { canErase, folderBefore, isInTrash, isTemporary, isTrash, thingAround } from './trash'

// The engine has rules of its own for these names, and a test there reads the same table.
test.each(cases)('“$name” is ours or not, as in the engine', ({ name, trash, temporary }) => {
  expect([isTrash(name), isTemporary(name)]).toEqual([trash, temporary])
})

test('whether something can go for good depends on the servers, and one of them is enough', () => {
  expect([canErase(['sftp']), canErase(['drive']), canErase(['drive', 'local']), canErase([]), canErase(['crypt'])]).toEqual([true, false, true, false, false])
})

test('the names of the trash are known in every form that the engine gives them', () => {
  const trash = ['.filebridge-trash', 'filebridge-trash', '.Filebridge-Trash', '.filebridge-trash-2026-12-23_140322_k3v9']
  for (const name of trash) expect(isTrash(name)).toBe(true)
  for (const name of ['filebridge-trashes', 'my.filebridge-trash', 'trash', '']) expect(isTrash(name)).toBe(false)
  expect(isInTrash('photos/.filebridge-trash/2026/a.jpg')).toBe(true)
  expect(isInTrash('photos/a.jpg')).toBe(false)
})

test('the place in a trash says where something was', () => {
  expect(folderBefore('photos/2024/.filebridge-trash/2026-12-23_140322_k3v9/a.jpg')).toBe('photos/2024')
  expect(folderBefore('filebridge-trash/2026-12-23_140322_k3v9/a.jpg')).toBe('')
  expect(folderBefore('shared/.filebridge-trash-2026-12-23_140322_k3v9/a.jpg')).toBe('shared')
  // Its folder was deleted after it.
  expect(folderBefore('docs/.filebridge-trash/2/Offer/.filebridge-trash/1/report.docx')).toBe('docs/Offer')
})

test('the place says what is around something in a trash', () => {
  const at = '.filebridge-trash/2026-12-23_140322_k3v9'
  expect(thingAround(`home/${at}/docs/a/${at}/log`)).toBe(`home/${at}/docs`)
  // Only the outermost one.
  expect(thingAround(`filebridge-trash/3/all/${at}/docs/${at}/log`)).toBe('filebridge-trash/3/all')
  expect(thingAround(`home/.filebridge-trash-2026-12-23_140322_k3v9/docs/${at}/log`)).toBe('home/.filebridge-trash-2026-12-23_140322_k3v9/docs')
  for (const place of [`home/${at}/log`, `${at}/log`, 'home/.filebridge-trash-2026-12-23_140322_k3v9/log', 'home/log', '']) expect(thingAround(place)).toBeNull()
})

test('unfinished files are known by their names', () => {
  for (const name of ['.fb-i_12ab.partial', 'fb-x.partial']) expect(isTemporary(name)).toBe(true)
  for (const name of ['fb-.partial', 'a.partial', 'fb-notes.txt']) expect(isTemporary(name)).toBe(false)
})

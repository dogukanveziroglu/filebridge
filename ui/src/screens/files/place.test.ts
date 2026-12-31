import { describe, expect, test } from 'vitest'
import { noDetails } from '../../fake/world'
import { folderText } from '../../lib/paths'
import {
  cameFrom,
  fieldText,
  follow,
  noTrail,
  paneNames,
  parentOf,
  placeAt,
  placeText,
  readField,
  readPlace,
  startOf,
  step,
  stepsTo,
  type Trail,
  visit,
  without,
} from './place'

test('a place in the address keeps every character of the path', () => {
  for (const path of ['', 'home/user', 'a:b/c?d=e&f', 'Çalışma  notları/100%', '日本語']) {
    const place = { connection: 'c_abc', path }
    expect(readPlace(placeText(place))).toEqual(place)
  }
  for (const text of [null, '', 'nonsense', ':path']) expect(readPlace(text)).toBeNull()
})

test('the way to a folder', () => {
  expect(parentOf('a/b/c')).toBe('a/b')
  expect(parentOf('a')).toBe('')
  expect(stepsTo('a/b/c')).toEqual(['a', 'a/b', 'a/b/c'])
  expect(stepsTo('')).toEqual([])
})

test('the two panes never have the same name for different places', () => {
  const at = (server: string, path: string) => ({ server, place: { connection: server, path } })
  const names = (left: ReturnType<typeof at>, right: ReturnType<typeof at>) => Object.values(paneNames({ left, right }))
  expect(names(at('This computer', 'home/user/Contracts'), at('Backup server', 'Contracts'))).toEqual([
    'This computer: Contracts',
    'Backup server: Contracts',
  ])
  expect(names(at('Backup server', '2023/Raw'), at('Backup server', '2024/Raw'))).toEqual(['Backup server: 2023/Raw', 'Backup server: 2024/Raw'])
  expect(names(at('Backup server', ''), at('Backup server', 'photos'))).toEqual(['Backup server', 'Backup server: photos'])
  expect(paneNames({ left: { server: 'Connection', place: null }, right: at('Backup server', '') })).toMatchObject({ left: 'Connection' })
})

describe('the path field', () => {
  test.each([
    ['home/user', '/', '/home/user'],
    ['', '/', '/'],
    ['photos', '/srv/backup', '/srv/backup/photos'],
    ['', '/srv/backup/', '/srv/backup'],
    ['photos', '', 'photos'],
    ['2026/a', 'bucket', '2026/a'],
    ['C:/Users/me', '', 'C:/Users/me'], // this computer with Windows
  ])('%j below %j is shown as %j and read back', (path, root, text) => {
    expect(fieldText(path, root)).toBe(text)
    expect(readField(text, root)).toBe(path)
  })

  test('slashes at the end do not matter, and a path without one at the start is below the root', () => {
    expect(readField('/srv/backup/photos//', '/srv/backup')).toBe('photos')
    expect(readField('photos/2026', '/srv/backup')).toBe('photos/2026')
  })

  test('a path outside of the root is not turned into another one', () => {
    expect(readField('/etc', '/srv/backup')).toBeNull()
    expect(readField('/srv/backup2', '/srv/backup')).toBeNull()
    expect(readField('/etc', '')).toBeNull()
  })

  test('a path of Windows can come from another program', () => {
    expect(readField('C:\\Users\\me\\', '', 'C:/Users/me')).toBe('C:/Users/me')
    expect(readField('d:\\', '', 'C:/Users/me')).toBe('d:')
    expect(readField('C:\\Users', '')).toBe('C:\\Users') // on a server, that is one name
    expect(readField('a\\b', '', 'C:/Users/me')).toBe('a\\b') // which can be a name elsewhere
    expect(readField('\\\\server\\share', '', 'C:/Users/me')).toBe('\\\\server\\share') // the engine says what to do
    expect(readField('"C:\\Program Files"', '', 'C:/Users/me')).toBe('C:/Program Files') // as the Explorer copies it
    expect(readField('"a"', '')).toBe('"a"')
    expect(readField('~\\Pictures', '', 'C:/Users/me')).toBe('C:/Users/me/Pictures')
    expect(folderText('/C:/Users/me/Downloads')).toBe('C:/Users/me/Downloads')
    expect(folderText('/D:')).toBe('D:/')
    for (const folder of ['/home/me', '/', '', '/C:x', '/home/C:/x']) expect(folderText(folder)).toBe(folder)
  })

  test('the home folder of this computer has a short name', () => {
    expect(readField('~', '/', 'Users/me')).toBe('Users/me')
    expect(readField('~/Pictures/', '/', 'Users/me')).toBe('Users/me/Pictures')
    expect(readField('/~', '/', 'Users/me')).toBe('~')
    expect(readField('~me', '/', 'Users/me')).toBe('~me')
    expect(readField('~/x', '/')).toBe('~/x') // at a server
  })

  test('spaces belong to a name, and what is wrong stays for the engine to refuse', () => {
    expect(readField(' a ', '')).toBe(' a ')
    expect(readField('/a//b/..', '/')).toBe('a//b/..')
  })
})

describe('back and forward', () => {
  const at = (path: string, connection = 'local') => ({ connection, path })
  const walk = (...paths: string[]) => paths.reduce((trail, path) => visit(trail, at(path)), noTrail)
  const path = (trail: Trail) => placeAt(trail)?.path

  test('a new place forgets what was ahead', () => {
    const back = step(step(walk('a', 'b', 'c'), -1), -1)
    expect(path(back)).toBe('a')
    expect(path(step(back, -1))).toBe('a')
    const other = visit(back, at('x'))
    expect(path(step(other, 1))).toBe('x')
    expect(path(step(other, -1))).toBe('a')
  })

  test('going up is a step of its own, so that back leads down again', () => {
    expect(path(step(walk('a', 'a/b', 'a'), -1))).toBe('a/b')
  })

  test('the back button of the browser moves in the same list', () => {
    const trail = walk('a', 'b', 'c')
    const back = follow(trail, at('b'))
    expect(back).toMatchObject({ at: 1, places: trail.places })
    expect(follow(back, at('c'))).toMatchObject({ at: 2, places: trail.places })
    expect(follow(back, at('elsewhere')).places).toHaveLength(3)
    expect(follow(back, at('b'))).toBe(back)
  })

  test('the list does not grow without an end', () => {
    const trail = walk(...Array.from({ length: 200 }, (_, n) => String(n)))
    expect(trail.places).toHaveLength(50)
    expect(path(trail)).toBe('199')
  })

  test('the folder that the user comes from, seen from the one above', () => {
    expect(cameFrom(walk('a/b/c', 'a'))).toBe('a/b')
    expect(cameFrom(walk('a/b/c', ''))).toBe('a')
    expect(cameFrom(walk('a', 'a/b'))).toBeNull()
    expect(cameFrom(walk('ab/c', 'a'))).toBeNull()
    expect(cameFrom(visit(walk('a/b'), at('a', 'c_other')))).toBeNull()
  })
})

test('a connection begins at the folder that the user has chosen, and this computer at the home folder', () => {
  const connection = { id: 'c_1', label: 'NAS', type: 'sftp', root: '/srv', options: {}, ...noDetails, built_in: false, counts: false, can: [], created_at: null }
  expect(startOf(connection)).toEqual({ connection: 'c_1', path: '' })
  expect(startOf({ ...connection, start: 'photos/2026' })).toEqual({ connection: 'c_1', path: 'photos/2026' })
  expect(startOf({ ...connection, home: 'home/user' }).path).toBe('home/user')
})

test('the way back does not lead to a folder that is gone', () => {
  const at = (path: string) => ({ connection: 'c_1', path })
  const [other, gone, root] = [{ connection: 'local', path: 'srv' }, at('photos'), at('')]
  const trail = (places: Trail['places'], now: number): Trail => ({ places, at: now, from: null })
  const left = without(trail([other, gone], 1), gone, root)
  expect(left).toEqual(trail([other, root], 1))
  // The address can have changed first.
  expect(without(trail([other, gone, root], 2), gone, root)).toEqual(left)
  expect(without(trail([gone, at('a'), gone, other], 2), gone, root)).toEqual(trail([root, at('a'), root, other], 2))
  expect(without(noTrail, gone, root)).toEqual(noTrail)
})

import { expect, test, vi } from 'vitest'
import type { EngineClient } from './client'
import { readItems } from './items'
import type { TransferItem } from './types'

const pages = (count: number) => {
  const transferItems = vi.fn<EngineClient['transferItems']>(async (_, { cursor } = {}) => {
    const at = Number(cursor ?? 0)
    return { items: [{ id: `i_${at}` } as TransferItem], next: at + 1 < count ? String(at + 1) : null }
  })
  return { transferItems }
}

test('all pages of items are read, or as many as are enough, but never without an end', async () => {
  const idsOf = async (count: number, enough?: (page: readonly TransferItem[]) => boolean) =>
    (await readItems(pages(count), 't_1', 'failed', undefined, enough)).map(({ id }) => id)
  expect(await idsOf(1)).toEqual(['i_0'])
  expect(await idsOf(3)).toEqual(['i_0', 'i_1', 'i_2'])
  expect(await idsOf(3, ([first]) => first?.id === 'i_1')).toEqual(['i_0', 'i_1'])
  expect(await idsOf(1000)).toHaveLength(20)
})

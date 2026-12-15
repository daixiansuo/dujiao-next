import test from 'node:test'
import assert from 'node:assert/strict'
import { loadHomeCatalog } from '../src/utils/homeCatalog.ts'

const current = () => true
const batch = (ids: number[], page: number, total: number, size = 200) => ({
  data: ids.map(id => ({ id })),
  pagination: { page, page_size: size, total, total_page: Math.ceil(total / size) },
})

test('空目录和单页目录只请求一次', async () => {
  for (const ids of [[], [9, 3]]) {
    const result = await loadHomeCatalog(async params => {
      assert.deepEqual(params, { page: 1, page_size: 200 })
      return batch(ids, 1, ids.length)
    }, current)
    assert.deepEqual(result?.map(item => item.id), ids)
  }
})

test('首页按接口顺序合并超过 200 件商品，同一分类跨批次的商品全部保留', async () => {
  const ids = [...Array.from({ length: 199 }, (_, i) => i + 1), 1782, 1781]
  const pages: number[] = []
  const result = await loadHomeCatalog(async ({ page, page_size }) => {
    pages.push(page)
    assert.equal(page_size, 200)
    return batch(ids.slice((page - 1) * page_size, page * page_size), page, ids.length)
  }, current)
  assert.deepEqual(pages, [1, 2])
  assert.deepEqual(result?.map(item => item.id), ids)
})

test('接口实际每页容量较小时按返回的总页数取全', async () => {
  const result = await loadHomeCatalog(async ({ page }) => batch([4 - page], page, 3, 1), current)
  assert.deepEqual(result?.map(item => item.id), [3, 2, 1])
})

test('后续页请求失败时不返回首批商品', async () => {
  await assert.rejects(loadHomeCatalog(async ({ page }) => {
    if (page === 2) throw new Error('timeout')
    return batch([1], 1, 2, 1)
  }, current), /timeout/)
})

test('拒绝重复、缺失、页码错误或总数发生变化的批次', async () => {
  for (const second of [
    batch([2, 3], 2, 4, 2),
    batch([3], 2, 4, 2),
    batch([], 2, 4, 2),
    batch([3, 4], 1, 4, 2),
    batch([3], 2, 3, 2),
  ]) {
    await assert.rejects(loadHomeCatalog(async ({ page }) => page === 1 ? batch([1, 2], 1, 4, 2) : second, current))
  }
})

test('切换查询时丢弃已过期的响应，停止请求后续页', async () => {
  let active = true
  const pages: number[] = []
  const result = await loadHomeCatalog(async ({ page }) => {
    pages.push(page)
    active = false
    return batch([1], page, 3, 1)
  }, () => active)
  assert.equal(result, undefined)
  assert.deepEqual(pages, [1])
})

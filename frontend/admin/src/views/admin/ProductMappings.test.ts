import { setImmediate } from 'node:timers'
import { afterEach, expect, it, vi } from 'vitest'
import { createApp, nextTick, type App } from 'vue'
import { adminAPI } from '@/api/admin'
import i18n from '@/i18n'
import * as confirm from '@/utils/confirm'
import * as notify from '@/utils/notify'
import ProductMappings from './ProductMappings.vue'

let app: App | undefined
const flush = async () => {
  await new Promise<void>(done => setImmediate(done))
  await nextTick()
}
const selectOption = async (label: string, trigger = document.querySelectorAll<HTMLElement>('[role="combobox"]')[1]!) => {
  trigger.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
  await flush()
  const option = [...document.querySelectorAll<HTMLElement>('[role="option"]')]
    .find(el => el.textContent?.trim() === label)
  expect(option, label).toBeTruthy()
  option!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
  await flush()
}

afterEach(() => {
  app?.unmount()
  app = undefined
  document.body.replaceChildren()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

it('filters mappings by local category and resets pagination when selecting or clearing it', async () => {
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  i18n.global.locale.value = 'zh-CN'
  vi.spyOn(adminAPI, 'getSiteConnections').mockResolvedValue({ data: { data: [] } })
  vi.spyOn(adminAPI, 'getCategories').mockResolvedValue({ data: { data: [
    { id: 10, parent_id: 0, name: { 'zh-CN': '账号' } },
    { id: 11, parent_id: 10, name: { 'zh-CN': '社交账号' } },
    { id: 12, parent_id: 11, name: { 'zh-CN': 'Facebook' } },
  ] } })
  const list = vi.spyOn(adminAPI, 'getProductMappings').mockImplementation(async (params) => ({
    data: { data: [], pagination: { page: params?.page, page_size: 20, total: 40, total_page: 2 } },
  }))
  const container = document.createElement('div')
  document.body.append(container)
  app = createApp(ProductMappings)
  app.use(i18n).mount(container)
  await flush()
  expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ page: 1, category_id: undefined }))

  const nextPage = [...document.querySelectorAll<HTMLButtonElement>('button')]
    .find(el => el.textContent?.trim() === '下一页')!
  nextPage.click()
  await flush()
  expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ page: 2 }))

  await selectOption('账号 / 社交账号')
  expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ page: 1, category_id: '11' }))
  nextPage.click()
  await flush()
  expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ page: 2, category_id: '11' }))

  await selectOption('账号 / 社交账号 / Facebook')
  expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ page: 1, category_id: '12' }))
  await selectOption('账号')
  expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ page: 1, category_id: '10' }))

  await selectOption('全部分类')
  expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ page: 1, category_id: undefined }))
})

it.each([false, true])('imports checked products with automatic categories and ignores a hidden manual category (fallback=%s)', async fallback => {
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  i18n.global.locale.value = 'zh-CN'
  vi.spyOn(adminAPI, 'getSiteConnections').mockResolvedValue({ data: { data: [{ id: 1, name: 'CEOACC' }] } })
  vi.spyOn(adminAPI, 'getCategories').mockResolvedValue({ data: { data: [
    { id: 10, parent_id: 0, name: { 'zh-CN': '账号' } },
    { id: 11, parent_id: 10, name: { 'zh-CN': 'Facebook' } },
    { id: 12, parent_id: 11, name: { 'zh-CN': '老号' } },
  ] } })
  vi.spyOn(adminAPI, 'getProductMappings').mockResolvedValue({ data: { data: [] } })
  vi.spyOn(adminAPI, 'getUpstreamProducts').mockResolvedValue({ data: { data: {
    items: Array.from({ length: fallback ? 1 : 4 }, (_, i) => ({ id: 101+i, category_id: 52, title: { 'zh-CN': '测试商品' }, price_amount: '1', is_active: true })),
    total: fallback ? 1 : 4, mapped_ids: [], version: 'v1', complete: true,
  } } })
  vi.spyOn(adminAPI, 'getUpstreamCategories').mockResolvedValue({ data: { data: {
    supported: true, categories: [
      { id: 50, parent_id: 0, name: { 'zh-CN': '社交账号' } },
      { id: 51, parent_id: 50, name: { 'zh-CN': 'Facebook' } },
      { id: 52, parent_id: 51, name: { 'zh-CN': '老号' } },
    ],
  } } })
  vi.spyOn(adminAPI, 'getUpstreamCategoryCounts').mockResolvedValue({ data: { data: { counts: { 52: 1 } } } })
  const batch = vi.spyOn(adminAPI, 'batchImportUpstreamProducts')
  if (fallback) batch.mockRejectedValue({ response: { status: 404 } })
  else batch.mockImplementation(async input => {
    const ids = input.upstream_product_ids as number[]
    return { data: { data: { import_batch_id: input.import_batch_id, success_count: ids.length, results: ids.map(id => ({ upstream_product_id: id, success: true })) } } }
  })
  const single = vi.spyOn(adminAPI, 'importUpstreamProduct').mockResolvedValue({ data: { data: {} } })
  const container = document.createElement('div')
  document.body.append(container)
  app = createApp(ProductMappings)
  app.component('RouterLink', { template: '<a><slot /></a>' })
  app.use(i18n).mount(container)
  await flush()
  ;[...document.querySelectorAll<HTMLButtonElement>('button')].find(el => el.textContent?.trim() === '从上游导入')!.click()
  await flush()
  const modal = document.querySelector<HTMLElement>('[role="dialog"]')!
  await selectOption('CEOACC', modal.querySelector<HTMLElement>('[role="combobox"]')!)
  await selectOption('账号 / Facebook / 老号', modal.querySelectorAll<HTMLElement>('[role="combobox"]')[1]!)
  modal.querySelector<HTMLButtonElement>('#auto-create-cat')!.click()
  await flush()
  expect(modal.textContent).toContain('社交账号 / Facebook / 老号')
  modal.querySelector<HTMLButtonElement>('[role="checkbox"]')!.click()
  await flush()
  ;[...modal.querySelectorAll<HTMLButtonElement>('button')].find(el => el.textContent?.trim() === `导入选中 (${fallback ? 1 : 4})`)!.click()
  await flush()
  expect(batch).toHaveBeenNthCalledWith(1, { import_batch_id: expect.stringMatching(/^[0-9a-f-]{36}$/), connection_id: 1, upstream_product_ids: fallback ? [101] : [101,102,103], auto_create_category: true, category_id: undefined })
  if (!fallback) expect(batch).toHaveBeenNthCalledWith(2, expect.objectContaining({ import_batch_id: batch.mock.calls[0]?.[0].import_batch_id, upstream_product_ids: [104] }))
  if (fallback) expect(single).toHaveBeenCalledWith({ import_batch_id: batch.mock.calls[0]?.[0].import_batch_id, connection_id: 1, upstream_product_id: 101, auto_create_category: true, category_id: undefined })
})

it('shares search across views and keeps the expanded category and scroll position after import', async () => {
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  i18n.global.locale.value = 'zh-CN'
  vi.spyOn(adminAPI, 'getSiteConnections').mockResolvedValue({ data: { data: [{ id: 1, name: '测试站' }] } })
  vi.spyOn(adminAPI, 'getCategories').mockResolvedValue({ data: { data: [] } })
  vi.spyOn(adminAPI, 'getProductMappings').mockResolvedValue({ data: { data: [] } })
  vi.spyOn(adminAPI, 'getUpstreamCategories').mockResolvedValue({ data: { data: { supported: true,
    categories: [{ id: 10, parent_id: 0, name: { 'zh-CN': '示例分类' } }],
  } } })
  const products = vi.spyOn(adminAPI, 'getUpstreamProducts').mockImplementation(async params => {
    const id = Number(params?.offset) + 1
    return { data: { data: { items: [{ id, category_id: 10, title: { 'zh-CN': `测试商品${id}` }, price_amount: '1', is_active: true }],
      total: 2, complete: id === 2, version: 'v1' } } }
  })
  const counts = vi.spyOn(adminAPI, 'getUpstreamCategoryCounts')
  const batch = vi.spyOn(adminAPI, 'batchImportByCategory').mockImplementation(async body => ({ data: { data: {
    import_batch_id: body.import_batch_id, total: 2, success_count: 2, mapped_ids: [1, 2], created_count: 2, existing_count: 0,
  } } }))
  const container = document.createElement('div')
  document.body.append(container)
  app = createApp(ProductMappings)
  app.component('RouterLink', { template: '<a><slot /></a>' })
  app.use(i18n).mount(container)
  await flush()
  const button = (label: string) => [...document.querySelectorAll<HTMLButtonElement>('button')].find(el => el.textContent?.trim() === label)!
  button('从上游导入').click()
  await flush()
  const modal = document.querySelector<HTMLElement>('[role="dialog"]')!
  await selectOption('测试站', modal.querySelector<HTMLElement>('[role="combobox"]')!)
  const search = async (text: string) => {
    const field = modal.querySelector<HTMLInputElement>('input[type=search]')!
    field.value = text
    field.dispatchEvent(new Event('input', { bubbles: true }))
    await flush()
  }
  await search('商品2')
  expect(button('导入此分类')).toBeUndefined()
  button('列表模式').click()
  await flush()
  expect(modal.textContent).toContain('测试商品2')
  expect(modal.textContent).not.toContain('测试商品1')
  await search('示例分类')
  expect(modal.textContent).toContain('测试商品1')
  await search('')
  button('按分类浏览').click()
  await flush()
  modal.querySelector<HTMLButtonElement>('#auto-create-cat')!.click()
  ;[...modal.querySelectorAll('span')].find(el => el.textContent === '示例分类')!.click()
  await flush()
  const scroll = modal.querySelector<HTMLElement>('.divide-y.overflow-y-auto')!
  scroll.scrollTop = 72
  button('导入此分类').click()
  await flush()
  expect(batch).toHaveBeenCalledWith(expect.objectContaining({ upstream_category_id: 10, catalog_version: 'v1' }))
  expect(button('导入此分类').disabled).toBe(true)
  expect(scroll.isConnected && scroll.scrollTop).toBe(72)
  expect(modal.textContent).toContain('测试商品2')
  expect(products).toHaveBeenCalledTimes(2)
  expect(counts).not.toHaveBeenCalled()
})

const upstreamTree = { data: { data: { supported: true, categories: [
  { id: 10, parent_id: 0, name: { 'zh-CN': '社交' } },
  { id: 20, parent_id: 0, name: { 'zh-CN': '邮箱' } },
] } } }
const item = (id: number, category_id = 10, name = '账号') => ({ id, category_id, title: { 'zh-CN': `${name}${id}` }, price_amount: '1', is_active: true })
const catalog = (items: ReturnType<typeof item>[], more = {}) => ({ data: { data: {
  version: 'v1', page: 1, items, total: items.length, complete: true, ...more,
} } })
const openCatalog = async () => {
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  i18n.global.locale.value = 'zh-CN'
  vi.spyOn(confirm, 'confirmAction').mockResolvedValue(true)
  vi.spyOn(notify, 'notifySuccess').mockImplementation(() => {})
  vi.spyOn(notify, 'notifyError').mockImplementation(() => {})
  vi.spyOn(adminAPI, 'getSiteConnections').mockResolvedValue({ data: { data: [{ id: 1, name: '测试站' }] } })
  vi.spyOn(adminAPI, 'getCategories').mockResolvedValue({ data: { data: [] } })
  vi.spyOn(adminAPI, 'getProductMappings').mockResolvedValue({ data: { data: [] } })
  const container = document.createElement('div')
  document.body.append(container)
  app = createApp(ProductMappings)
  app.component('RouterLink', { template: '<a><slot /></a>' })
  app.use(i18n).mount(container)
  await flush()
  const button = (label: string) => [...document.querySelectorAll<HTMLButtonElement>('button')].find(el => el.textContent?.trim() === label)!
  button('从上游导入').click()
  await flush()
  const modal = document.querySelector<HTMLElement>('[role="dialog"]')!
  await selectOption('测试站', modal.querySelector<HTMLElement>('[role="combobox"]')!)
  const search = async (text: string) => {
    const field = modal.querySelector<HTMLInputElement>('input[type=search]')!
    field.value = text
    field.dispatchEvent(new Event('input', { bubbles: true }))
    await flush()
  }
  return { modal, button, search }
}

it('商品首屏尚未返回时可查找分类，暂停不会清空分类', async () => {
  vi.spyOn(adminAPI, 'getUpstreamCategories').mockResolvedValue(upstreamTree)
  const products = vi.spyOn(adminAPI, 'getUpstreamProducts').mockImplementation(() => new Promise(() => {}))
  const { modal, button, search } = await openCatalog()
  expect(modal.textContent).toContain('等待加载')
  expect(modal.textContent).toContain('第 1 页，已等待 0 秒')
  await search('社交')
  expect(modal.textContent).toContain('社交')
  expect(modal.textContent).not.toContain('邮箱')
  button('暂停加载').click()
  await flush()
  expect(products.mock.calls[0]?.[1]?.aborted).toBe(true)
  expect(modal.textContent).toContain('社交')
  button('继续加载').click()
  await flush()
  expect(products).toHaveBeenCalledTimes(2)
})

it('分类失败降级列表，单独重试分类不重复加载商品', async () => {
  const tree = vi.spyOn(adminAPI, 'getUpstreamCategories').mockRejectedValueOnce(new Error()).mockResolvedValue(upstreamTree)
  const products = vi.spyOn(adminAPI, 'getUpstreamProducts').mockResolvedValue(catalog([item(1)]))
  const { modal, button } = await openCatalog()
  expect(modal.textContent).toContain('账号1')
  button('重试分类').click()
  await flush()
  expect(tree).toHaveBeenCalledTimes(2)
  expect(products).toHaveBeenCalledTimes(1)
  expect(modal.textContent).toContain('社交')
  expect(modal.textContent).toContain('暂无商品')
})

it('仅导入当前分类匹配的未映射商品，阻止重复点击，结束后续载并保留其他勾选', async () => {
  vi.spyOn(adminAPI, 'getUpstreamCategories').mockResolvedValue(upstreamTree)
  const products = vi.spyOn(adminAPI, 'getUpstreamProducts')
    .mockResolvedValueOnce(catalog([item(1, 20), item(2), item(3), item(4, 10, '其他')], { complete: false, total: 5, mapped_ids: [3] }))
    .mockImplementationOnce(() => new Promise(() => {}))
    .mockResolvedValueOnce(catalog([item(5)], { page: 2, total: 5 }))
  const batch = vi.spyOn(adminAPI, 'batchImportUpstreamProducts').mockImplementation(async input => ({ data: { data: {
    import_batch_id: input.import_batch_id, results: [{ upstream_product_id: 2, success: true }],
  } } }))
  const { modal, button, search } = await openCatalog()
  modal.querySelector<HTMLButtonElement>('#auto-create-cat')!.click()
  modal.querySelector<HTMLButtonElement>('[aria-label="邮箱"]')!.click()
  await search('账号')
  const scroll = modal.querySelector<HTMLElement>('.divide-y.overflow-y-auto')!
  scroll.scrollTop = 45
  const submit = button('导入当前筛选的 1 件')
  submit.click()
  submit.click()
  await flush()
  expect(batch).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ expected_upstream_category_id: 10, upstream_product_ids: [2] }))
  expect(products.mock.calls[1]?.[1]?.aborted).toBe(true)
  expect(products.mock.calls[2]?.[0]?.offset).toBe(4)
  expect(scroll.isConnected && scroll.scrollTop).toBe(45)
  expect(modal.querySelector<HTMLInputElement>('input[type=search]')!.value).toBe('账号')
  expect(button('导入选中 (1)').disabled).toBe(false)
  expect(modal.textContent).toContain('新建 1')
})

it('目录变化后禁止整类导入，分类请求 404 不回退单件，重试仍复核分类', async () => {
  vi.spyOn(adminAPI, 'getUpstreamCategories').mockResolvedValue(upstreamTree)
  vi.spyOn(adminAPI, 'getUpstreamProducts').mockResolvedValue(catalog([item(6)], { changed: true, reason: 'total_changed' }))
  const batch = vi.spyOn(adminAPI, 'batchImportUpstreamProducts').mockRejectedValueOnce({ httpStatus: 404, message: '404' })
    .mockImplementation(async input => ({ data: { data: { import_batch_id: input.import_batch_id, results: [{ upstream_product_id: 6, success: true }] } } }))
  const single = vi.spyOn(adminAPI, 'importUpstreamProduct')
  const { modal, button } = await openCatalog()
  expect(button('导入此分类')).toBeUndefined()
  expect(modal.textContent).toContain('上游商品总数有变化')
  modal.querySelector<HTMLButtonElement>('#auto-create-cat')!.click()
  await flush()
  button('导入已加载的 1 件').click()
  await flush()
  expect(single).not.toHaveBeenCalled()
  expect(button('导入选中 (1)')).toBeTruthy()
  button('重试失败的 1 件').click()
  await flush()
  expect(batch).toHaveBeenCalledTimes(2)
  for (const [body] of batch.mock.calls) expect(body).toMatchObject({ expected_upstream_category_id: 10, upstream_product_ids: [6] })
  expect(button('重试失败的 1 件')).toBeUndefined()
})

it('手动暂停后导入超时不自动续载，未核实商品锁定至本地映射确认', async () => {
  vi.spyOn(adminAPI, 'getUpstreamCategories').mockResolvedValue(upstreamTree)
  const products = vi.spyOn(adminAPI, 'getUpstreamProducts')
    .mockResolvedValueOnce(catalog([item(8)], { complete: false, total: 3 }))
    .mockImplementationOnce(() => new Promise(() => {}))
    .mockResolvedValueOnce({ data: { data: { mapped_ids: [] } } })
    .mockResolvedValueOnce({ data: { data: { mapped_ids: [8] } } })
  const batch = vi.spyOn(adminAPI, 'batchImportUpstreamProducts').mockRejectedValue(new Error('timeout'))
  const members = vi.spyOn(adminAPI, 'getProducts').mockImplementation(async params => ({ data: {
    import_batch: { id: params?.import_batch_id, created_count: members.mock.calls.length > 1 ? 1 : 0 },
  } }))
  const { modal, button } = await openCatalog()
  button('暂停加载').click()
  modal.querySelector<HTMLButtonElement>('#auto-create-cat')!.click()
  await flush()
  button('导入已加载的 1 件').click()
  await flush()
  expect(button('导入已加载的 1 件')).toBeUndefined()
  expect(button('继续加载')).toBeTruthy()
  expect(products).toHaveBeenLastCalledWith({ connection_id: '1', mapped_only: 1 })
  button('核对 1 件待确认商品').click()
  await flush()
  expect(button('核对 1 件待确认商品')).toBeUndefined()
  expect(modal.textContent).toContain('新建 1')
  expect(modal.textContent).toContain('已映射')
  expect(batch).toHaveBeenCalledTimes(1)
  expect(products).toHaveBeenCalledTimes(4)
})

it('整分类部分失败只重试未映射的失败项，保留预期分类', async () => {
  vi.spyOn(adminAPI, 'getUpstreamCategories').mockResolvedValue(upstreamTree)
  vi.spyOn(adminAPI, 'getUpstreamProducts').mockResolvedValue(catalog([item(1), item(2), item(3)]))
  vi.spyOn(adminAPI, 'batchImportByCategory').mockImplementation(async input => ({ data: { data: {
    import_batch_id: input.import_batch_id, total: 3, success_count: 2, created_count: 1, existing_count: 1,
    mapped_ids: [1, 2], errors: [{ upstream_product_id: 3, error: 'failed' }],
  } } }))
  const batch = vi.spyOn(adminAPI, 'batchImportUpstreamProducts').mockImplementation(async input => ({ data: { data: {
    import_batch_id: input.import_batch_id, results: [{ upstream_product_id: 3, success: true }],
  } } }))
  const { modal, button } = await openCatalog()
  modal.querySelector<HTMLButtonElement>('#auto-create-cat')!.click()
  await flush()
  button('导入此分类').click()
  await flush()
  expect(modal.textContent).toContain('新建 1，已存在 1，失败 1')
  button('重试失败的 1 件').click()
  await flush()
  expect(batch).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ upstream_product_ids: [3], expected_upstream_category_id: 10 }))
  expect(button('导入此分类').disabled).toBe(true)
  expect(button('重试失败的 1 件')).toBeUndefined()
})

it('刷新目录后已移除的商品不能通过旧勾选提交，仍在目录的勾选予以保留', async () => {
  const tree = vi.spyOn(adminAPI, 'getUpstreamCategories').mockResolvedValue(upstreamTree)
  vi.spyOn(adminAPI, 'getUpstreamProducts')
    .mockResolvedValueOnce(catalog([item(1), item(2)]))
    .mockResolvedValueOnce(catalog([item(2)], { version: 'v2' }))
  const { modal, button } = await openCatalog()
  modal.querySelector<HTMLButtonElement>('[aria-label="社交"]')!.click()
  await flush()
  expect(button('导入选中 (2)')).toBeTruthy()
  button('刷新目录').click()
  await flush()
  expect(tree.mock.calls[0]?.[0]).toEqual({ connection_id: '1', catalog: 1 })
  expect(tree.mock.calls[0]?.[1]?.aborted).toBe(true)
  expect(button('导入选中 (1)')).toBeTruthy()
})

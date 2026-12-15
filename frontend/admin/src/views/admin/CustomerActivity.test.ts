import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createApp, nextTick, type App } from 'vue'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import { adminAPI } from '@/api/admin'
import { customerActivity } from '@/i18n/customerActivity'
import { loginLogFilters, logTimeParam } from '@/utils/loginLogFilters'
import CustomerActivity from './CustomerActivity.vue'

const permissions = vi.hoisted(() => new Set<string>())
vi.mock('@/api/admin', () => ({ adminAPI: { getCustomerActivity: vi.fn() } }))
vi.mock('@/stores/auth', () => ({ useAdminAuthStore: () => ({ hasPermission: (key: string) => permissions.has(key) }) }))

let app: App
let root: HTMLDivElement
const get = vi.mocked(adminAPI.getCustomerActivity)
const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:pathMatch(.*)*', component: { template: '<div />' } }] })
const common = { refresh: '刷新', pageInfo: '分页', pageSize: '每页', jumpPlaceholder: '页码', jumpTo: '跳转', prevPage: '上一页', nextPage: '下一页' }

async function mount() {
  root = document.createElement('div')
  document.body.appendChild(root)
  app = createApp(CustomerActivity)
  app.use(router)
  app.use(createI18n({ legacy: false, locale: 'zh-CN', messages: { 'zh-CN': { admin: { common, customerActivity: customerActivity['zh-CN'] } } } }))
  app.mount(root)
  await vi.waitFor(() => expect(root.textContent).toContain('USD 12.50'))
}

function button(text: string) {
  return [...root.querySelectorAll('button')].find(el => el.textContent?.includes(text))!
}

beforeEach(() => {
  vi.spyOn(Date, 'now').mockReturnValue(Date.parse('2026-03-30T16:01:00Z'))
  get.mockResolvedValue({ data: { data: {
    currencies: ['CNY', 'USD'], summary: { active_repeat: 1 }, total: 25,
    trend: [{ date: '2026-03-01', logins: 0, buyers: 1, repeat_buyers: 1 }],
    items: [{ user_id: 42, email: 'repeat@example.test', tags: ['active_repeat'], net_spend: { USD: '12.50', CNY: '1.00' }, login_days: 0 }],
  } } })
})

afterEach(() => {
  app.unmount()
  root.remove()
  permissions.clear()
  vi.restoreAllMocks()
  get.mockReset()
})

describe('客户活跃', () => {
  it('以北京时间默认近 30 日，含首尾 90 日可查，91 日禁止请求', async () => {
    await mount()
    expect(get).toHaveBeenLastCalledWith(expect.objectContaining({ from: '2026-03-02', to: '2026-03-31' }))
    button('近 90 日').click()
    await nextTick()
    expect(get).toHaveBeenLastCalledWith(expect.objectContaining({ from: '2026-01-01', to: '2026-03-31' }))
    const start = root.querySelector<HTMLInputElement>('input[type=date]')!
    start.value = '2025-12-31'
    start.dispatchEvent(new Event('input'))
    await nextTick()
    start.dispatchEvent(new Event('change'))
    await nextTick()
    expect(root.querySelector('[role=alert]')?.textContent).toContain('90')
    expect(get).toHaveBeenCalledTimes(2)
  })

  it('卡片可切换，分页沿用标签，净消费按选定币种排序，未授权时隐藏链接', async () => {
    await mount()
    expect(root.querySelectorAll('a')).toHaveLength(0)
    expect(root.querySelector('[role=img]')?.getAttribute('aria-label')).toContain('跨日复购: 1')
    button('活跃老客').click()
    await nextTick()
    expect(get).toHaveBeenLastCalledWith(expect.objectContaining({ segment: 'active_repeat', page: 1 }))
    button('下一页').click()
    await nextTick()
    expect(get).toHaveBeenLastCalledWith(expect.objectContaining({ segment: 'active_repeat', page: 2 }))
    button('累计净消费').click()
    expect(get).toHaveBeenLastCalledWith(expect.objectContaining({ sort_by: 'net_spend', currency: 'CNY', sort_order: 'desc', page: 1 }))
    button('活跃老客').click()
    expect(get).toHaveBeenLastCalledWith(expect.objectContaining({ segment: undefined }))
  })

  it('独立控制详情、订单和日志链接，保留末秒的原始精度', async () => {
    permissions.add('GET:/admin/user-login-logs')
    permissions.add('GET:/admin/orders')
    await mount()
    const links = [...root.querySelectorAll('a')].map(a => router.resolve(a.getAttribute('href')!))
    expect(links.map(link => link.path)).toEqual(['/orders', '/user-login-logs'])
    const query = links[1]!.query
    const filters = loginLogFilters(query)
    expect(filters.userId).toBe('42')
    expect(logTimeParam(filters.createdFrom, query.created_from)).toBe('2026-03-02T00:00:00+08:00')
    expect(logTimeParam(filters.createdTo, query.created_to)).toBe('2026-03-31T23:59:59.999999999+08:00')
  })
})

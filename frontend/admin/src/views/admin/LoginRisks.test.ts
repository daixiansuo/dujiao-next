import { setImmediate } from 'node:timers'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createApp, nextTick, type App } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { adminAPI } from '@/api/admin'
import i18n from '@/i18n'
import LoginRisks from './LoginRisks.vue'

const { hasPermission } = vi.hoisted(() => ({ hasPermission: vi.fn() }))
vi.mock('@/stores/auth', () => ({ useAdminAuthStore: () => ({ hasPermission }) }))
const first = '2026-12-14T15:55:12.987123Z'
const last = '2026-12-14T16:01:22.789123Z'
let app: App
const flush = async () => {
  await new Promise<void>(resolve => setImmediate(resolve))
  await nextTick()
}
const link = () => new URL(document.querySelector<HTMLAnchorElement>('a')!.href).searchParams
const button = (text: string) => [...document.querySelectorAll<HTMLButtonElement>('button')].find(el => el.textContent?.trim() === text)!
const inputDate = async (index: number, date: string) => {
  const input = document.querySelectorAll<HTMLInputElement>('input[type=date]')[index]!
  input.value = date
  input.dispatchEvent(new Event('input', { bubbles: true }))
  await flush()
}
async function mount(readLogs = true) {
  hasPermission.mockImplementation((key: string) => readLogs && key === 'GET:/admin/user-login-logs')
  const router = createRouter({
    history: createMemoryHistory('/custom/'),
    routes: [{ path: '/', component: LoginRisks }, { path: '/user-login-logs', component: {} }],
  })
  await router.push('/')
  const root = document.createElement('div')
  document.body.append(root)
  app = createApp(LoginRisks)
  app.use(router).use(i18n).mount(root)
  await flush()
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date('2026-12-14T16:04:00Z'))
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  i18n.global.locale.value = 'zh-CN'
  vi.spyOn(adminAPI, 'getLoginRisks').mockImplementation(async params => ({ data: { data: {
    summary: { events: 1, reviews: 1 }, total: 21,
    events: [{ kind: 'email', value: 'a+b@example.org', rule: 'review', first_at: first, last_at: last, failures: 5 }],
    rankings: [{ kind: params?.segment === 'ip' ? 'client_ip' : 'email', value: '192.0.2.1', rules: [], failures: 2, last_at: last }],
  } } }))
})
afterEach(() => {
  app?.unmount()
  document.body.replaceChildren()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

describe('异常登录', () => {
  it('按北京时间默认近 7 天，事件链接保留原始精度，排行保留已查询的日期', async () => {
    await mount()
    expect(adminAPI.getLoginRisks).toHaveBeenCalledWith(expect.objectContaining({ from: '2026-12-09', to: '2026-12-15', segment: 'events' }))
    expect(document.body.textContent).toContain('失败后成功 · 优先核查')
    expect(Object.fromEntries(link())).toEqual({ email: 'a+b@example.org', created_from: first, created_to: last })
    button('IP 排行').click()
    await flush()
    expect(adminAPI.getLoginRisks).toHaveBeenLastCalledWith(expect.objectContaining({ segment: 'ip', sort_by: 'failures', page: 1 }))
    await inputDate(0, '2026-12-01')
    expect(Object.fromEntries(link())).toEqual({ client_ip: '192.0.2.1', created_from: '2026-12-09T00:00:00+08:00', created_to: '2026-12-15T23:59:59.999999999+08:00' })
    button(i18n.global.t('admin.common.nextPage')).click()
    await flush()
    expect(adminAPI.getLoginRisks).toHaveBeenLastCalledWith(expect.objectContaining({ segment: 'ip', page: 2 }))
  })
  it('含首尾 90 天可查询，91 天及倒序日期拦截', async () => {
    await mount()
    await inputDate(0, '2026-01-01')
    await inputDate(1, '2026-04-01')
    expect(button('查询').disabled).toBe(true)
    await inputDate(1, '2026-03-31')
    button('查询').click()
    await flush()
    expect(adminAPI.getLoginRisks).toHaveBeenLastCalledWith(expect.objectContaining({ from: '2026-01-01', to: '2026-03-31' }))
    await inputDate(0, '2026-04-02')
    expect(button('查询').disabled).toBe(true)
    expect(adminAPI.getLoginRisks).toHaveBeenCalledTimes(2)
  })
  it('无登录日志权限时事件和排行均隐藏入口，三语文案可用', async () => {
    await mount(false)
    expect(document.querySelector('a')).toBeNull()
    button('邮箱排行').click()
    await flush()
    expect(document.querySelector('a')).toBeNull()
    for (const locale of ['zh-CN', 'zh-TW', 'en-US'] as const) {
      i18n.global.locale.value = locale
      await nextTick()
      expect(document.body.textContent).not.toContain('admin.loginRisks.')
    }
  })
})

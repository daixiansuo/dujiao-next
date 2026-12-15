import { describe, expect, it } from 'vitest'
import { loginLogFilters, logTimeParam } from './loginLogFilters'

describe('登录明细联动', () => {
  it('保留事件的原始时刻以及无用户 ID 的邮箱和来源', () => {
    const end = '2026-12-01T12:00:01.123456+08:00'
    const filters = loginLogFilters({ email: 'user@example.test', client_ip: '::1', created_to: end })
    expect(filters).toMatchObject({ email: 'user@example.test', clientIp: '::1', userId: '', status: '__all__' })
    expect(new Date(filters.createdTo).getTime()).toBe(Date.parse(end))
    expect(logTimeParam(filters.createdTo, end)).toBe(end)
    expect(logTimeParam('', end)).toBeUndefined()
    expect(logTimeParam('2026-12-03T12:00', end)).toBe(new Date('2026-12-03T12:00').toISOString())
  })
  it('支持待验证和用户筛选，忽略非法时间或重复参数', () => {
    const filters = loginLogFilters({ user_id: '42', status: 'pending', created_from: 'bad', email: ['a', 'b'] })
    expect(filters).toMatchObject({ userId: '42', status: 'pending', createdFrom: '', email: '' })
  })
})

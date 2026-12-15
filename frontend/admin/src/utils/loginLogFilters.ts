import type { LocationQuery } from 'vue-router'

const text = (value: LocationQuery[string] | undefined) => typeof value === 'string' ? value.trim() : ''

function localInput(value: string) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ''
  return new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 23)
}

export function loginLogFilters(query: LocationQuery) {
  return {
    userId: text(query.user_id),
    email: text(query.email),
    clientIp: text(query.client_ip),
    status: text(query.status) || '__all__',
    failReason: text(query.fail_reason) || '__all__',
    createdFrom: localInput(text(query.created_from)),
    createdTo: localInput(text(query.created_to)),
  }
}

// 浏览器控件只保留毫秒，未经编辑的跳转条件沿用原始精度，确保事件末条也能查到。
export function logTimeParam(input: string, original: LocationQuery[string] | undefined) {
  if (!input) return undefined
  const raw = text(original)
  if (raw && localInput(raw) === input) return raw
  const date = new Date(input)
  return Number.isNaN(date.getTime()) ? undefined : date.toISOString()
}

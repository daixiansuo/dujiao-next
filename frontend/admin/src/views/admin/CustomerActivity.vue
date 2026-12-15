<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useDebounceFn } from '@vueuse/core'
import { useI18n } from 'vue-i18n'
import { ArrowDown, ArrowUp, ArrowUpDown, RefreshCw } from 'lucide-vue-next'
import { adminAPI } from '@/api/admin'
import { useAdminAuthStore } from '@/stores/auth'
import ListPagination from '@/components/ListPagination.vue'
import TableSkeleton from '@/components/TableSkeleton.vue'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'

interface Customer {
  user_id: number
  email: string
  tags: string[]
  registered_at: string
  login_days: number
  login_count: number
  last_login: string
  purchase_days: number
  order_count: number
  total_orders: number
  net_spend: Record<string, string>
  last_purchase: string
  inactive_days: number | null
}
interface Trend { date: string; logins: number; buyers: number; repeat_buyers: number }
interface Result {
  summary: Record<string, number>
  currencies: string[]
  trend: Trend[]
  items: Customer[]
  total: number
}

const { t } = useI18n()
const label = (key: string) => t(`admin.customerActivity.${key}`)
const auth = useAdminAuthStore()
const canViewUser = computed(() => auth.hasPermission('GET:/admin/users/:id'))
const canViewOrders = computed(() => auth.hasPermission('GET:/admin/orders'))
const canViewLogs = computed(() => auth.hasPermission('GET:/admin/user-login-logs'))
const cards = ['logged_in', 'frequent', 'buyer', 'active_repeat', 'unconverted', 'dormant']
const segments = [...cards, 'new', 'high_login', 'paid', 'repeat', 'high_repeat']
const columns = ['user_id', 'registered_at', 'login_days', 'login_count', 'last_login', 'purchase_days', 'order_count', 'total_orders', 'net_spend', 'last_purchase', 'inactive_days'] as const
type Column = typeof columns[number]
const series = [
  { key: 'logins', color: 'bg-primary' },
  { key: 'buyers', color: 'bg-emerald-500' },
  { key: 'repeat_buyers', color: 'bg-amber-500' },
] as const
const result = ref<Result>()
const loading = ref(false)
const failed = ref(false)
const page = ref(1)
const pageSize = ref(20)
const sortBy = ref<Column>('last_purchase')
const sortOrder = ref<'asc' | 'desc'>('desc')
const currency = ref('')
const segment = ref('all')
const keyword = ref('')

// 固定北京时间自然日，避免浏览器位于其他时区时快捷日期与服务端错日。
const dayMs = 86400000
function recent(days: number) {
  const now = Date.now() + 8 * 3600000
  return { from: new Date(now - (days - 1) * dayMs).toISOString().slice(0, 10), to: new Date(now).toISOString().slice(0, 10) }
}
const range = reactive(recent(30))
const valid = computed(() => {
  const diff = Date.parse(range.to) - Date.parse(range.from)
  return diff >= 0 && diff < 90 * dayMs
})
const maxValue = computed(() => Math.max(1, ...(result.value?.trend.flatMap(point => series.map(s => point[s.key])) ?? [])))
const tooltip = (point: Trend) => [point.date, ...series.map(s => `${label(s.key)}: ${point[s.key]}`)].join('\n')
const logLink = (id: number) => ({ path: '/user-login-logs', query: {
  user_id: id, created_from: `${range.from}T00:00:00+08:00`, created_to: `${range.to}T23:59:59.999999999+08:00`,
} })

// 筛选和搜索可能并发返回，仅接受最近一次请求的结果。
let request = 0
async function load(target = 1) {
  const current = ++request
  failed.value = false
  loading.value = valid.value
  if (!valid.value) {
    result.value = undefined
    return
  }
  try {
    const response = await adminAPI.getCustomerActivity({
      ...range, page: target, page_size: pageSize.value, keyword: keyword.value.trim() || undefined,
      segment: segment.value === 'all' ? undefined : segment.value, sort_by: sortBy.value,
      sort_order: sortOrder.value, currency: sortBy.value === 'net_spend' ? currency.value : undefined,
    })
    if (current !== request) return
    const data: Result = response.data.data
    result.value = data
    page.value = target
    if (sortBy.value !== 'net_spend' && !data.currencies.includes(currency.value)) currency.value = data.currencies[0] ?? ''
  } catch {
    if (current === request) {
      failed.value = true
      result.value = undefined
    }
  } finally {
    if (current === request) loading.value = false
  }
}
const search = useDebounceFn(() => load(), 300)
function preset(days: number) {
  Object.assign(range, recent(days))
  load()
}
function selectSegment(value: string) {
  segment.value = value
  load()
}
function sort(key: Column) {
  sortOrder.value = sortBy.value === key && sortOrder.value === 'desc' ? 'asc' : 'desc'
  sortBy.value = key
  load()
}
function sortCurrency(code: string) {
  currency.value = code
  sortBy.value = 'net_spend'
  sortOrder.value = 'desc'
  load()
}
onMounted(() => load())
</script>

<template>
  <div class="space-y-5" :aria-busy="loading">
    <div class="flex items-center justify-between gap-3">
      <h1 class="text-2xl font-semibold">{{ label('title') }}</h1>
      <Button size="sm" variant="outline" :disabled="loading || !valid" @click="load(page)">
        <RefreshCw :class="{ 'animate-spin': loading }" />{{ t('admin.common.refresh') }}
      </Button>
    </div>
    <div class="space-y-3 rounded-xl border bg-card p-4 shadow-sm">
      <div class="flex flex-wrap items-center gap-2">
        <Button v-for="days in [7, 30, 90]" :key="days" size="sm"
          :variant="range.from === recent(days).from && range.to === recent(days).to ? 'default' : 'outline'"
          @click="preset(days)">{{ t('admin.customerActivity.range', { days }) }}</Button>
        <Input v-model="range.from" type="date" class="w-full sm:w-auto" :aria-label="label('from')" @change="load()" />
        <Input v-model="range.to" type="date" class="w-full sm:w-auto" :aria-label="label('to')" @change="load()" />
        <Input v-model="keyword" type="search" class="w-full sm:ml-auto sm:w-60" :placeholder="label('search')" :aria-label="label('search')" @update:model-value="search" />
      </div>
      <p v-if="!valid" role="alert" class="text-sm text-destructive">{{ label('invalid') }}</p>
      <div class="flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground">
        <span>{{ label('dates') }}</span>
        <details class="flex-1 basis-48">
          <summary class="cursor-pointer text-primary">{{ label('rules') }}</summary>
          <p v-for="key in ['ruleLogin', 'ruleOrder', 'ruleRepeat', 'ruleOther']" :key="key" class="mt-2 leading-relaxed">{{ label(key) }}</p>
        </details>
      </div>
    </div>
    <p v-if="failed" role="alert" class="text-sm text-destructive">{{ label('error') }}</p>
    <div v-if="valid && !failed" class="grid grid-cols-2 gap-3 md:grid-cols-3 xl:grid-cols-6">
      <button v-for="key in cards" :key="key" type="button" :aria-pressed="segment === key"
        class="rounded-xl border bg-card p-4 text-left shadow-sm transition-colors hover:border-primary/60 aria-pressed:border-primary aria-pressed:bg-primary/5"
        @click="selectSegment(segment === key ? 'all' : key)">
        <span class="text-sm text-muted-foreground">{{ label(`tags.${key}`) }}</span>
        <span class="mt-2 block text-2xl font-semibold tabular-nums">{{ result ? result.summary[key] ?? 0 : '—' }}</span>
      </button>
    </div>
    <section v-if="result && valid" class="rounded-xl border bg-card p-4 shadow-sm">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <h2 class="font-semibold">{{ label('trend') }}</h2>
        <div class="flex flex-wrap gap-3 text-xs">
          <span v-for="s in series" :key="s.key" class="inline-flex items-center gap-1.5"><span class="size-2 rounded-full" :class="s.color" />{{ label(s.key) }}</span>
        </div>
      </div>
      <p class="mt-1 text-xs text-muted-foreground">{{ label('trendNote') }}</p>
      <div class="mt-4 flex gap-2">
        <div class="flex h-32 flex-col justify-between text-xs text-muted-foreground"><span>{{ maxValue }}</span><span>0</span></div>
        <div class="flex flex-1 overflow-x-auto pb-1">
          <div v-for="point in result.trend" :key="point.date" class="min-w-10 flex-1 text-center" :title="tooltip(point)" :aria-label="tooltip(point)" role="img">
            <div class="flex h-32 items-end justify-center gap-0.5 border-b hover:bg-muted/50">
              <div v-for="s in series" :key="s.key" class="w-1/5 max-w-3 rounded-t-sm" :class="s.color"
                :style="{ height: `${point[s.key] / maxValue * 100}%` }" />
            </div>
            <span class="text-[11px] text-muted-foreground">{{ point.date.slice(5) }}</span>
          </div>
        </div>
      </div>
    </section>
    <section v-if="valid && !failed" class="overflow-hidden rounded-xl border bg-card shadow-sm">
      <div class="flex flex-wrap items-center gap-3 p-4">
        <Select :model-value="segment" @update:model-value="selectSegment(String($event))">
          <SelectTrigger class="w-full sm:w-52" :aria-label="label('segment')"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value="all">{{ label('all') }}</SelectItem>
            <SelectItem v-for="key in segments" :key="key" :value="key">{{ label(`tags.${key}`) }}</SelectItem>
          </SelectContent>
        </Select>
        <template v-if="currency">
          <span class="text-xs text-muted-foreground sm:ml-auto">{{ label('currency') }}</span>
          <Select :model-value="currency" @update:model-value="sortCurrency(String($event))">
            <SelectTrigger class="w-28" :aria-label="label('currency')"><SelectValue /></SelectTrigger>
            <SelectContent><SelectItem v-for="code in result?.currencies" :key="code" :value="code">{{ code }}</SelectItem></SelectContent>
          </Select>
        </template>
      </div>
      <Table class="whitespace-nowrap text-xs tabular-nums">
        <TableHeader class="bg-muted/40">
          <TableRow>
            <TableHead v-for="key in columns" :key="key" :aria-sort="sortBy !== key ? 'none' : sortOrder === 'asc' ? 'ascending' : 'descending'">
              <button class="flex items-center gap-1 hover:text-primary" :disabled="key === 'net_spend' && !currency" @click="sort(key)">
                {{ label(`columns.${key}`) }}<component :is="sortBy !== key ? ArrowUpDown : sortOrder === 'asc' ? ArrowUp : ArrowDown" class="size-3" />
              </button>
            </TableHead>
            <TableHead v-if="canViewOrders || canViewLogs">{{ label('actions') }}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          <TableRow v-if="loading"><TableCell :colspan="columns.length + 1" class="p-0"><TableSkeleton :columns="columns.length" :rows="5" /></TableCell></TableRow>
          <TableRow v-else-if="!result?.items.length"><TableCell :colspan="columns.length + 1" class="py-8 text-center text-muted-foreground">{{ label('empty') }}</TableCell></TableRow>
          <template v-else>
            <TableRow v-for="row in result.items" :key="row.user_id">
              <TableCell v-for="key in columns" :key="key">
                <template v-if="key === 'user_id'">
                  <RouterLink v-if="canViewUser" class="text-primary hover:underline" :to="`/users/${row.user_id}`">#{{ row.user_id }} {{ row.email }}</RouterLink>
                  <span v-else>#{{ row.user_id }} {{ row.email }}</span>
                  <div class="mt-1 flex max-w-64 flex-wrap gap-1">
                    <span v-for="tag in row.tags" :key="tag" class="rounded bg-muted px-1.5 py-0.5 text-[11px]" :class="{ 'bg-primary/10 text-primary': tag === segment }">{{ label(`tags.${tag}`) }}</span>
                  </div>
                </template>
                <template v-else-if="key === 'net_spend'">
                  <div v-for="(amount, code) in row.net_spend" :key="code" :class="{ 'font-semibold': currency === code }">{{ code }} {{ amount }}</div>
                  <span v-if="!Object.keys(row.net_spend).length">—</span>
                </template>
                <template v-else>{{ row[key] === '' ? '—' : row[key] ?? '—' }}</template>
              </TableCell>
              <TableCell v-if="canViewOrders || canViewLogs" class="space-x-3 text-primary">
                <RouterLink v-if="canViewOrders" class="hover:underline" :to="{ path: '/orders', query: { user_id: row.user_id } }">{{ label('orders') }}</RouterLink>
                <RouterLink v-if="canViewLogs" class="hover:underline" :to="logLink(row.user_id)">{{ label('logs') }}</RouterLink>
              </TableCell>
            </TableRow>
          </template>
        </TableBody>
      </Table>
      <ListPagination v-if="result" :page="page" :page-size="pageSize" :page-size-options="[10, 20, 50, 100]" :total="result.total"
        :total-page="Math.ceil(result.total / pageSize)" @change-page="load" @change-page-size="pageSize = $event; load()" />
    </section>
  </div>
</template>

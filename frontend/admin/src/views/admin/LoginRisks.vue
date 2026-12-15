<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import { useAdminAuthStore } from '@/stores/auth'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import ListPagination from '@/components/ListPagination.vue'
import TableSkeleton from '@/components/TableSkeleton.vue'

const segments = ['events', 'ip', 'email'] as const
const metrics = ['events', 'reviews', 'credentials', 'two_factor', 'captcha', 'system', 'account', 'other'] as const
interface Subject {
  kind: 'email' | 'client_ip' | 'user_id'
  value: string
  failures: number
  last_at: string
}
interface RiskEvent extends Subject { rule: string; first_at: string }
interface Ranking extends Subject {
  successes: number
  failure_days: number
  peers: number
  last_success: string | null
  rules: string[]
}
interface RiskResult {
  summary: Record<typeof metrics[number], number>
  events: RiskEvent[]
  rankings: Ranking[]
  total: number
}

const { t, locale } = useI18n()
const label = (key: string) => t(`admin.loginRisks.${key}`)
const auth = useAdminAuthStore()
const canReadLogs = computed(() => auth.hasPermission('GET:/admin/user-login-logs'))
const segment = ref<typeof segments[number]>('events')
const isEvents = computed(() => segment.value === 'events')
const columns = computed(() => (isEvents.value ? 5 : 8) + Number(canReadLogs.value))
const results = ref<RiskResult>()
const loading = ref(false)
const failed = ref(false)
const page = ref(1)
const pageSize = ref(20)
const sortBy = ref<'last_at' | 'failures'>('last_at')
const descending = ref(true)
const keyword = ref('')
const dayMs = 86_400_000
// 预设日期固定按北京时间计算，不依赖浏览器所在时区。
function period(days: number) {
  const now = Date.now() + 8 * 3600_000
  return { from: new Date(now - (days - 1) * dayMs).toISOString().slice(0, 10), to: new Date(now).toISOString().slice(0, 10) }
}
const dates = ref(period(7))
const applied = ref({ ...dates.value, keyword: '' })
const validRange = computed(() => {
  const span = Date.parse(dates.value.to) - Date.parse(dates.value.from)
  return span >= 0 && span < 90 * dayMs
})
const formatTime = computed(() => new Intl.DateTimeFormat(locale.value, {
  timeZone: 'Asia/Shanghai', dateStyle: 'short', timeStyle: 'medium', hour12: false,
}))
const time = (stamp: string | null) => stamp ? formatTime.value.format(new Date(stamp)) : '—'

// 事件保留原始精度。排行使用已提交的查询区间，避免编辑中的日期改变跳转条件。
function logLink(row: RiskEvent | Ranking) {
  return {
    path: '/user-login-logs',
    query: {
      [row.kind]: row.value,
      created_from: 'first_at' in row ? row.first_at : `${applied.value.from}T00:00:00+08:00`,
      created_to: 'first_at' in row ? row.last_at : `${applied.value.to}T23:59:59.999999999+08:00`,
    },
  }
}

let requestId = 0
async function fetchPage(target = 1) {
  const id = ++requestId
  loading.value = true
  failed.value = false
  results.value = undefined
  try {
    const response = await adminAPI.getLoginRisks({
      ...applied.value, page: target, page_size: pageSize.value, segment: segment.value,
      sort_by: sortBy.value, sort_order: descending.value ? 'desc' : 'asc',
    })
    if (id !== requestId) return
    results.value = response.data.data
    page.value = target
  } catch {
    if (id === requestId) failed.value = true
  } finally {
    if (id === requestId) loading.value = false
  }
}
function search() {
  if (!validRange.value) return
  applied.value = { ...dates.value, keyword: keyword.value.trim() }
  fetchPage()
}
function selectSegment(value: typeof segments[number]) {
  if (segment.value === value) return
  segment.value = value
  sortBy.value = isEvents.value ? 'last_at' : 'failures'
  descending.value = true
  keyword.value = ''
  applied.value.keyword = ''
  fetchPage()
}
function sort(key: typeof sortBy.value) {
  descending.value = sortBy.value !== key || !descending.value
  sortBy.value = key
  fetchPage()
}
const sortMark = (key: string) => sortBy.value !== key ? '↕' : descending.value ? '↓' : '↑'
const badgeClass = (rule: string) => {
  if (['review', 'many_ips', 'many_emails', 'two_factor'].includes(rule)) return 'bg-rose-500/10 text-rose-700 dark:text-rose-300'
  if (rule === 'captcha') return 'bg-muted text-muted-foreground'
  return 'bg-amber-500/10 text-amber-800 dark:text-amber-300'
}
onMounted(() => fetchPage())
</script>

<template>
  <div class="space-y-5">
    <div>
      <h1 class="text-2xl font-semibold">{{ label('title') }}</h1>
      <p class="mt-1 text-sm text-muted-foreground">{{ label('notice') }}</p>
    </div>
    <form class="space-y-3 rounded-xl border bg-card p-4 shadow-sm" @submit.prevent="search">
      <div class="flex flex-wrap items-center gap-2">
        <span class="text-xs text-muted-foreground">{{ label('scope') }}</span>
        <Button v-for="days in [7, 30, 90]" :key="days" type="button" size="sm" variant="outline" @click="dates = period(days); search()">
          {{ t('admin.loginRisks.days', { days }) }}
        </Button>
        <Input v-model="dates.from" type="date" class="w-40" :aria-label="t('admin.userLoginLogs.filterCreatedFrom')" />
        <span class="text-muted-foreground">–</span>
        <Input v-model="dates.to" type="date" class="w-40" :aria-label="t('admin.userLoginLogs.filterCreatedTo')" />
        <Input v-model="keyword" type="search" class="min-w-56 flex-1" maxlength="320" :aria-label="label('filter')" :placeholder="label('filter')" />
        <Button type="submit" :disabled="!validRange || loading">{{ label('search') }}</Button>
      </div>
      <p v-if="!validRange" role="alert" class="text-sm text-destructive">{{ label('rangeError') }}</p>
      <details class="text-xs leading-6 text-muted-foreground">
        <summary class="cursor-pointer">{{ label('details') }}</summary>
        <ul class="list-disc pl-5">
          <li v-for="n in 4" :key="n">{{ label(`criteria.${n - 1}`) }}</li>
        </ul>
      </details>
    </form>
    <div class="grid grid-cols-2 gap-3 sm:grid-cols-4 2xl:grid-cols-8">
      <div v-for="metric in metrics" :key="metric" class="rounded-xl border bg-card p-4">
        <div class="text-xs text-muted-foreground">{{ label(`summary.${metric}`) }}</div>
        <div class="mt-2 text-2xl font-semibold tabular-nums" :class="{ 'text-rose-600 dark:text-rose-300': metric === 'reviews' && results?.summary.reviews }">
          {{ results?.summary[metric] ?? '—' }}
        </div>
      </div>
    </div>
    <section class="overflow-hidden rounded-xl border bg-card">
      <div class="space-y-3 p-4">
        <div class="flex flex-wrap gap-2">
          <Button v-for="key in segments" :key="key" size="sm" :aria-pressed="key === segment" :variant="key === segment ? 'default' : 'outline'" @click="selectSegment(key)">
            {{ label(`segments.${key}`) }}
          </Button>
        </div>
        <p class="text-xs text-muted-foreground">{{ label(isEvents ? 'eventNote' : 'rankNote') }}</p>
      </div>
      <div class="overflow-x-auto">
        <Table :class="isEvents ? 'min-w-[800px]' : 'min-w-[1060px]'">
          <TableHeader class="bg-muted/40 text-xs">
            <TableRow>
              <TableHead class="pl-4">{{ label('subject') }}</TableHead>
              <TableHead>{{ label('rule') }}</TableHead>
              <TableHead><button @click="sort('failures')">{{ label('failures') }} {{ sortMark('failures') }}</button></TableHead>
              <TableHead v-if="isEvents">{{ label('first') }}</TableHead>
              <template v-else>
                <TableHead>{{ label('successes') }}</TableHead>
                <TableHead>{{ label('failureDays') }}</TableHead>
                <TableHead>{{ label(segment === 'ip' ? 'emails' : 'ips') }}</TableHead>
                <TableHead>{{ label('lastSuccess') }}</TableHead>
              </template>
              <TableHead><button @click="sort('last_at')">{{ label(isEvents ? 'last' : 'lastFailure') }} {{ sortMark('last_at') }}</button></TableHead>
              <TableHead v-if="canReadLogs" />
            </TableRow>
          </TableHeader>
          <TableBody class="text-sm tabular-nums">
            <TableRow v-if="loading"><TableCell :colspan="columns"><TableSkeleton :columns="columns" :rows="5" /></TableCell></TableRow>
            <TableRow v-else-if="!results?.total">
              <TableCell :colspan="columns" class="py-10 text-center text-muted-foreground">{{ label(failed ? 'failed' : 'empty') }}</TableCell>
            </TableRow>
            <TableRow v-for="(row, index) in (isEvents ? results?.events : results?.rankings)" :key="index">
              <TableCell class="max-w-60 break-all py-3 pl-4">
                <div class="text-xs text-muted-foreground">{{ label(`kind.${row.kind}`) }}</div>
                {{ row.value }}
              </TableCell>
              <TableCell class="max-w-64">
                <div class="flex flex-wrap gap-1">
                  <span v-for="rule in ('rule' in row ? [row.rule] : row.rules)" :key="rule" class="rounded-md px-2 py-1 text-xs" :class="badgeClass(rule)">
                    {{ label(`rules.${rule}`) }}
                  </span>
                  <span v-if="'rules' in row && !row.rules.length" class="text-muted-foreground">—</span>
                </div>
              </TableCell>
              <TableCell>{{ row.failures }}</TableCell>
              <TableCell v-if="'first_at' in row" class="text-xs">{{ time(row.first_at) }}</TableCell>
              <template v-else>
                <TableCell>{{ row.successes }}</TableCell>
                <TableCell>{{ row.failure_days }}</TableCell>
                <TableCell>{{ row.peers }}</TableCell>
                <TableCell class="text-xs">{{ time(row.last_success) }}</TableCell>
              </template>
              <TableCell class="text-xs">{{ time(row.last_at) }}</TableCell>
              <TableCell v-if="canReadLogs" class="pr-4 text-right">
                <RouterLink :to="logLink(row)" class="whitespace-nowrap text-primary hover:underline">{{ label('logs') }}</RouterLink>
              </TableCell>
            </TableRow>
          </TableBody>
        </Table>
      </div>
      <ListPagination v-if="results" :page="page" :page-size="pageSize" :total="results.total" :total-page="Math.ceil(results.total / pageSize)"
        :page-size-options="[10, 20, 50, 100]" @change-page="fetchPage" @change-page-size="pageSize = $event; fetchPage()" />
    </section>
  </div>
</template>

import { computed, onScopeDispose, ref, shallowRef } from 'vue'
import { adminAPI } from '@/api/admin'

interface UpstreamSku {
  id: number
  sku_code?: string
  spec_values?: Record<string, string>
  price_amount: number | string
  stock_status: string
  is_active: boolean
}

export interface UpstreamProduct {
  id: number
  title: Record<string, string>
  price_amount: number | string
  currency?: string
  is_active: boolean
  category_id?: number
  skus?: UpstreamSku[]
}

interface CatalogPage {
  version: string
  items: UpstreamProduct[] | null
  total: number
  complete: boolean
  incomplete: boolean
  page?: number
  changed?: boolean
  reason?: string
  retry_after?: number
  retry_reason?: string
  mapped_ids?: number[]
}

// 每次只请求一个增量。切换连接、刷新或关闭弹窗后，旧请求和冷却计时器都不能再推进目录。
export function useUpstreamCatalog() {
  const upstreamProducts = shallowRef<UpstreamProduct[]>([])
  const mappedUpstreamIds = ref(new Set<number>())
  const upstreamTotal = ref(0)
  const version = ref('')
  const status = ref<'loading' | 'waiting' | 'timeout' | 'paused' | 'failed' | 'incomplete' | 'complete'>('loading')
  const active = computed(() => ['loading', 'waiting', 'timeout'].includes(status.value))
  const loadingUpstream = computed(() => !upstreamProducts.value.length && active.value)
  const remaining = ref(0)
  const page = ref(1)
  const changed = ref(false)
  const reason = ref('')
  const elapsed = ref(0)
  const retryCount = ref(0)
  // 分类随弹窗会话取消，暂停预加载只中断商品请求及其计时器。
  let session: AbortController | undefined
  let products: AbortController | undefined
  let timer: ReturnType<typeof setTimeout> | undefined
  let connection = ''
  let refreshPending = false
  const cooldowns = new Map<string, { until: number, status: 'timeout' | 'waiting' }>()

  function cancelProducts() {
    products?.abort()
    clearTimeout(timer)
  }

  function stop() {
    session?.abort()
    cancelProducts()
  }
  onScopeDispose(stop)

  function start(id: string, refresh = false) {
    stop()
    session = new AbortController()
    connection = id
    refreshPending = refresh
    version.value = ''
    upstreamProducts.value = []
    upstreamTotal.value = 0
    mappedUpstreamIds.value = new Set()
    status.value = 'loading'
    page.value = 1
    changed.value = false
    reason.value = ''
    remaining.value = elapsed.value = retryCount.value = 0
    if (id) run()
    return session.signal
  }

  function pause() {
    if (!products || products.signal.aborted || !active.value) return false
    cancelProducts()
    status.value = 'paused'
    return true
  }

  function resume() {
    if (!session || session.signal.aborted || !connection) return
    if (status.value === 'failed') retryCount.value = 0
    else if (status.value !== 'paused') return
    run()
  }

  function run() {
    products = new AbortController()
    void load(products.signal)
  }

  // 按连接保存绝对截止时间，暂停、手动重试或切走再返回均不能提前发请求。
  function waitForCooldown(signal: AbortSignal) {
    const cooldown = cooldowns.get(connection)
    const delay = cooldown ? cooldown.until - Date.now() : 0
    if (cooldown && delay > 0) {
      status.value = cooldown.status
      remaining.value = Math.ceil(delay / 1000)
      timer = setTimeout(() => {
        if (!signal.aborted) void load(signal)
      }, Math.min(delay, 1000))
      return true
    }
    cooldowns.delete(connection)
    remaining.value = 0
    return false
  }

  async function load(signal: AbortSignal) {
    try {
      while (!signal.aborted && !waitForCooldown(signal)) {
        status.value = 'loading'
        elapsed.value = 0
        const started = Date.now()
        const tick = () => {
          if (signal.aborted) return
          elapsed.value = Math.floor((Date.now() - started) / 1000)
          timer = setTimeout(tick, 1000)
        }
        timer = setTimeout(tick, 1000)
        const offset = upstreamProducts.value.length
        const response = await adminAPI.getUpstreamProducts({ connection_id: connection, catalog: 1,
          offset, version: version.value || undefined, refresh: refreshPending ? 1 : undefined }, signal)
        if (signal.aborted) return
        clearTimeout(timer)
        refreshPending = false
        const data: CatalogPage = response.data.data
        if (!data.version || (version.value && version.value !== data.version) || data.reason === 'expired') {
          reason.value = data.version ? 'expired' : data.reason || 'expired'
          status.value = 'incomplete'
          return
        }
        version.value = data.version
        if (!offset && data.mapped_ids) mappedUpstreamIds.value = new Set(data.mapped_ids)
        if (data.items?.length) upstreamProducts.value = upstreamProducts.value.concat(data.items)
        upstreamTotal.value = data.total
        // 共享目录可能一次返回多个远端页。变动标记对整个版本有效，禁止恢复整类导入。
        changed.value ||= !!data.changed
        if (data.reason) reason.value = data.reason
        // 首次请求即鉴权失败时后端已取得 0 页，界面保留正在尝试的第 1 页。
        if (data.page) page.value = data.page
        if (data.incomplete) {
          status.value = 'incomplete'
          return
        }
        if (data.retry_after && data.retry_after > 0) {
          if (data.page != null) page.value = data.page + 1
          const transient = data.retry_reason === 'timeout' || data.retry_reason === 'gateway'
          const delay = transient && retryCount.value === 1 ? Math.max(4, data.retry_after) : data.retry_after
          // 限流即使耗尽重试次数也必须保留冷却，手动继续仍要等到上游允许。
          if (!transient || retryCount.value < 2) {
            cooldowns.set(connection, { until: Date.now() + delay * 1000, status: transient ? 'timeout' : 'waiting' })
          }
          if (retryCount.value >= 2) {
            status.value = 'failed'
            return
          }
          retryCount.value++
          continue
        }
        retryCount.value = 0
        if (data.complete || !data.items?.length) {
          status.value = data.complete && !changed.value && upstreamProducts.value.length === data.total ? 'complete' : 'incomplete'
          return
        }
        page.value++
      }
    } catch {
      if (signal.aborted) return
      clearTimeout(timer)
      status.value = 'failed'
    }
  }

  return { upstreamProducts, mappedUpstreamIds, upstreamTotal, version, status, loadingUpstream, remaining,
    page, changed, reason, elapsed, retryCount, start, pause, resume, stop }
}

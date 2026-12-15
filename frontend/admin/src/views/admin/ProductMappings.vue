<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useTimeoutFn } from '@vueuse/core'
import ImportBatchFilter from './components/ImportBatchFilter.vue'
import ImportBatchResult from './components/ImportBatchResult.vue'
import { adminAPI } from '@/api/admin'
import type { AdminProductMapping, AdminSiteConnection, AdminCategory, AdminProduct, AdminProductSKU } from '@/api/types'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Switch } from '@/components/ui/switch'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Dialog, DialogScrollContent, DialogHeader, DialogTitle, DialogDescription } from '@/components/ui/dialog'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { confirmAction } from '@/utils/confirm'
import { notifyError, notifySuccess } from '@/utils/notify'
import { getLocalizedText } from '@/utils/format'
import { buildAdminCategoryPath, createAdminCategoryChildCountMap, createAdminCategoryMap, flattenAdminCategories, isAdminProductCategorySelectable } from '@/utils/category'
import TableSkeleton from '@/components/TableSkeleton.vue'
import ListPagination from '@/components/ListPagination.vue'
import { useUpstreamCatalog, type UpstreamProduct } from '@/composables/useUpstreamCatalog'
import { useListRefresh, type ListFetchOptions } from '@/composables/useListRefresh'

const { t, te } = useI18n()
const loading = ref(true)
const { refreshing, refreshList } = useListRefresh()
const mappings = ref<(AdminProductMapping & { product?: AdminProduct })[]>([])
const connections = ref<AdminSiteConnection[]>([])
const categories = ref<AdminCategory[]>([])
const categoryMap = computed(() => createAdminCategoryMap(categories.value))
const categoryChildCountMap = computed(() => createAdminCategoryChildCountMap(categories.value))
const categoryOptions = computed(() => flattenAdminCategories(categories.value).map((item) => ({
  ...item,
  selectable: isAdminProductCategorySelectable(item.category, categoryChildCountMap.value),
})))
const pagination = reactive({ page: 1, page_size: 20, total: 0, total_page: 1 })
const filters = reactive({ connection_id: '__all__', category_id: '__all__', upstream_status: '__all__', product_status: '__all__', search: '', product_id: '', import_batch_id: '' })
const syncingId = ref<number | null>(null)

// Expand detail
const expandedMappingId = ref<number | null>(null)
const detailLoading = ref(false)

interface SkuMapping {
  local_sku_id: number
  upstream_sku_id: number
  upstream_price: number
  upstream_stock: number
  upstream_is_active: boolean
}

interface MappingDetail {
  mapping: AdminProductMapping
  sku_mappings: SkuMapping[]
}

interface UpstreamCategory {
  id: number
  parent_id: number
  slug: string
  name: Record<string, string>
  icon: string
  sort_order: number
}

const detailData = ref<MappingDetail | null>(null)

// Import dialog
const showImportModal = ref(false)
const importConnectionId = ref('')
const importCategoryId = ref('__none__')
const { upstreamProducts, mappedUpstreamIds, upstreamTotal, version: catalogVersion, status: catalogStatus,
  page: catalogPage, changed: catalogChanged, reason: catalogReason, elapsed, retryCount,
  loadingUpstream, remaining, pause: pauseCatalog, start: startCatalog, resume: resumeCatalog, stop: stopCatalog } = useUpstreamCatalog()
const catalogSearch = ref('')
const keyword = computed(() => catalogSearch.value.trim().toLowerCase())
const catalogComplete = computed(() => catalogStatus.value === 'complete' && !catalogChanged.value && !!catalogVersion.value)
const wholeCategory = computed(() => catalogComplete.value && !keyword.value)
const catalogActive = computed(() => ['loading', 'waiting', 'timeout'].includes(catalogStatus.value))
const catalogHint = computed(() => {
  const key = `productMappings.import.catalogReason.${catalogReason.value}`
  if (catalogReason.value && te(key)) return t(key)
  return catalogChanged.value ? t('productMappings.import.catalogChanged') : ''
})
const selectedProductIds = ref<Set<number>>(new Set())
const importExpandedIds = ref<Set<number>>(new Set())
const importing = ref(false)
const batchResult = ref<{ id: string; created: number; existing: number; failed: number; uncertain: number }>()

const importProgress = ref({ done: 0, total: 0, success: 0 })

// Upstream categories (for "by category" mode)
const importViewMode = ref<'category' | 'flat'>('category')
const upstreamCategories = ref<UpstreamCategory[]>([])
const upstreamCategoriesSupported = ref(false)
const loadingUpstreamCategories = ref(false)
const expandedCategoryIds = ref<Set<number>>(new Set())
const autoCreateCategory = ref(false)
const categoryImporting = ref(false)
const categoryFailed = ref(false)
let catalogSession: AbortSignal | undefined

// 请求失联不代表写入失败。切换连接或重新打开弹窗时仍隔离待核对的 ID。
const pendingByConnection = new Map<string, Set<number>>()
const pendingIds = ref(new Set<number>())
const checking = ref(false)
const busy = computed(() => importing.value || categoryImporting.value || checking.value)
const failureIds = ref<number[]>([])
const failedCategory = new Map<number, number>()
const canImport = (id: number) => !mappedUpstreamIds.value.has(id) && !pendingIds.value.has(id)
// 刷新后保留勾选意图，但仅允许提交新目录中已经重新出现的商品。
const loadedIds = computed(() => new Set(upstreamProducts.value.map(p => p.id)))
const availableSelection = (id: number) => loadedIds.value.has(id) && canImport(id)
const selectedIds = computed(() => [...selectedProductIds.value].filter(availableSelection))
const retryIds = computed(() => failureIds.value.filter(availableSelection))

watch(importViewMode, mode => {
  if (mode === 'flat') autoCreateCategory.value = false
})

const normalizeFilterValue = (value: string) => (value === '__all__' ? '' : value)

// --- List helpers ---

const getLocalProductTitle = (mapping: AdminProductMapping & { product?: AdminProduct }) => {
  if (!mapping.product) return `#${mapping.local_product_id}`
  return getLocalizedText(mapping.product.title)
}

const getLocalPriceRange = (mapping: AdminProductMapping & { product?: AdminProduct }) => {
  const p = mapping.product
  if (!p) return '-'
  if (!p.skus || p.skus.length === 0) return p.price_amount || '-'
  const skus = p.skus as AdminProductSKU[]
  const prices = skus.map((s) => parseFloat(String(s.price_amount))).filter((v) => !isNaN(v) && v > 0)
  if (prices.length === 0) return p.price_amount || '-'
  const min = Math.min(...prices)
  const max = Math.max(...prices)
  return min === max ? `${min}` : `${min} ~ ${max}`
}

const getLocalSkuCount = (mapping: AdminProductMapping & { product?: AdminProduct }) => mapping.product?.skus?.length || 0

const formatTime = (raw?: string) => {
  if (!raw) return '-'
  const d = new Date(raw)
  return Number.isNaN(d.getTime()) ? '-' : d.toLocaleString()
}

const formatSpecValues = (specValues: Record<string, string> | undefined | null) => {
  if (!specValues || typeof specValues !== 'object') return '-'
  const entries = Object.entries(specValues)
  if (entries.length === 0) return '-'
  return entries.map(([k, v]) => `${k}: ${getLocalizedText(v)}`).join(' / ')
}

const getConnectionName = (connectionId: number) => {
  const conn = connections.value.find((c) => c.id === connectionId)
  return conn?.name || `#${connectionId}`
}

const getCategoryOptionLabel = (category: AdminCategory) => {
  return buildAdminCategoryPath(category, categoryMap.value, (item) => getLocalizedText(item.name))
}

// --- Detail expand ---

const toggleMappingExpand = async (mapping: AdminProductMapping & { product?: AdminProduct }) => {
  if (expandedMappingId.value === mapping.id) {
    expandedMappingId.value = null
    detailData.value = null
    return
  }
  expandedMappingId.value = mapping.id
  detailLoading.value = true
  detailData.value = null
  try {
    const res = await adminAPI.getProductMapping(mapping.id)
    detailData.value = res.data.data as unknown as MappingDetail
  } catch {
    detailData.value = null
  } finally {
    detailLoading.value = false
  }
}

// Build a lookup: local_sku_id -> sku_mapping
const skuMappingByLocalId = computed(() => {
  const map: Record<number, SkuMapping> = {}
  if (detailData.value?.sku_mappings) {
    for (const sm of detailData.value.sku_mappings) {
      map[sm.local_sku_id] = sm
    }
  }
  return map
})

const getConnectionExchangeRate = (connectionId: number): number => {
  const conn = connections.value.find((c) => c.id === connectionId)
  return conn?.exchange_rate || 1
}

// 上游价格 × 汇率 = 本地币种等价
const toLocalCurrency = (upstreamPrice: number, connectionId: number): number => {
  return upstreamPrice * getConnectionExchangeRate(connectionId)
}

// --- Fetch ---

const fetchConnections = async () => {
  try {
    const res = await adminAPI.getSiteConnections({ page_size: 100 })
    connections.value = res.data.data || []
  } catch { connections.value = [] }
}

const fetchCategories = async () => {
  try {
    const res = await adminAPI.getCategories()
    categories.value = res.data.data || []
  } catch { categories.value = [] }
}

let mappingRequest = 0
const fetchMappings = async (page = 1, options: ListFetchOptions = {}) => {
  if (!options.preserveRows) loading.value = true
  const request = ++mappingRequest
  expandedMappingId.value = null
  detailData.value = null
  selectedMappingIds.value = new Set()
  try {
    const connId = normalizeFilterValue(filters.connection_id)
    const us = normalizeFilterValue(filters.upstream_status)
    const ps = normalizeFilterValue(filters.product_status)
    const res = await adminAPI.getProductMappings({
      page, page_size: pagination.page_size,
      connection_id: connId || undefined,
      category_id: normalizeFilterValue(filters.category_id) || undefined,
      upstream_status: us || undefined,
      product_status: ps || undefined,
      product_id: filters.product_id.trim() || undefined,
      import_batch_id: filters.import_batch_id || undefined,
      search: filters.search || undefined,
    })
    if (request !== mappingRequest) return
    mappings.value = (res.data.data as (AdminProductMapping & { product?: AdminProduct })[]) || []
    const p = res.data.pagination
    if (p) { pagination.page = p.page; pagination.page_size = p.page_size; pagination.total = p.total; pagination.total_page = p.total_page }
  } catch {
    if (request !== mappingRequest) return
    if (!options.preserveRows) { mappings.value = []; pagination.total = 0; pagination.total_page = 0 }
  } finally {
    if (request === mappingRequest) loading.value = false
  }
}

const refresh = () => {
  refreshList(() => fetchMappings(pagination.page, { preserveRows: true }))
}

const changePage = (page: number) => { if (page >= 1 && page <= pagination.total_page) fetchMappings(page) }

const pageSizeOptions = [10, 20, 50, 100]

const changePageSize = (size: number) => {
  if (size === pagination.page_size) return
  pagination.page_size = size
  fetchMappings(1)
}

const { start: debouncedSearch, stop: cancelSearch } = useTimeoutFn(() => fetchMappings(1), 300, { immediate: false })
const handleFilterChange = () => {
  cancelSearch()
  return fetchMappings(1)
}

// --- Batch selection ---
const selectedMappingIds = ref<Set<number>>(new Set())
const batchOperating = ref(false)

const allMappingsSelected = computed(() => {
  if (mappings.value.length === 0) return false
  return mappings.value.every((m) => selectedMappingIds.value.has(m.id))
})

const toggleMappingSelect = (id: number) => {
  const next = new Set(selectedMappingIds.value)
  next.has(id) ? next.delete(id) : next.add(id)
  selectedMappingIds.value = next
}

const toggleAllMappings = () => {
  selectedMappingIds.value = allMappingsSelected.value
    ? new Set()
    : new Set(mappings.value.map((m) => m.id))
}

const handleBatchSync = async () => {
  const ids = Array.from(selectedMappingIds.value)
  if (ids.length === 0) return
  batchOperating.value = true
  try {
    const res = await adminAPI.batchSyncProductMappings(ids)
    const data = res.data.data as { success_count?: number } | null
    notifySuccess(t('productMappings.batch.syncResult', { success: data?.success_count || 0, total: ids.length }))
    selectedMappingIds.value = new Set()
    fetchMappings(pagination.page)
  } catch (err: any) { notifyError(err?.response?.data?.message || err?.message) } finally { batchOperating.value = false }
}

const handleBatchStatus = async (isActive: boolean) => {
  const ids = Array.from(selectedMappingIds.value)
  if (ids.length === 0) return
  batchOperating.value = true
  try {
    const res = await adminAPI.batchUpdateProductMappingStatus(ids, isActive)
    const data = res.data.data as { success_count?: number } | null
    notifySuccess(t('productMappings.batch.statusResult', { success: data?.success_count || 0, total: ids.length }))
    selectedMappingIds.value = new Set()
    fetchMappings(pagination.page)
  } catch (err: any) { notifyError(err?.response?.data?.message || err?.message) } finally { batchOperating.value = false }
}

const handleBatchDelete = async () => {
  const ids = Array.from(selectedMappingIds.value)
  if (ids.length === 0) return
  const confirmed = await confirmAction({
    description: t('productMappings.batch.deleteConfirm', { count: ids.length }),
    confirmText: t('admin.common.delete'),
    variant: 'destructive',
  })
  if (!confirmed) return
  batchOperating.value = true
  try {
    const res = await adminAPI.batchDeleteProductMappings(ids)
    const data = res.data.data as { success_count?: number } | null
    notifySuccess(t('productMappings.batch.deleteResult', { success: data?.success_count || 0, total: ids.length }))
    selectedMappingIds.value = new Set()
    fetchMappings(pagination.page)
  } catch (err: any) { notifyError(err?.response?.data?.message || err?.message) } finally { batchOperating.value = false }
}

// --- Actions ---

const handleSync = async (mapping: AdminProductMapping) => {
  syncingId.value = mapping.id
  try {
    await adminAPI.syncProductMapping(mapping.id)
    notifySuccess(t('productMappings.sync.success'))
    fetchMappings(pagination.page)
  } catch (err: any) {
    notifyError(t('productMappings.sync.failed') + ': ' + (err?.response?.data?.message || err?.message || ''))
  } finally { syncingId.value = null }
}

const handleToggleStatus = async (mapping: AdminProductMapping) => {
  try {
    await adminAPI.updateProductMappingStatus(mapping.id, { is_active: !mapping.is_active })
    fetchMappings(pagination.page)
    notifySuccess()
  } catch (err: any) { notifyError(err?.response?.data?.message || err?.message) }
}

const handleDelete = async (mapping: AdminProductMapping) => {
  const confirmed = await confirmAction({
    description: t('productMappings.delete.confirm', { id: mapping.id }),
    confirmText: t('admin.common.delete'),
    variant: 'destructive',
  })
  if (!confirmed) return
  try {
    await adminAPI.deleteProductMapping(mapping.id)
    fetchMappings(pagination.page)
    notifySuccess()
  } catch (err: any) { notifyError(err?.response?.data?.message || err?.message) }
}

// --- Import dialog ---

const selectableProducts = computed(() => visibleProducts.value.filter((p) => canImport(p.id)))

const allSelected = computed(() => {
  if (selectableProducts.value.length === 0) return false
  return selectableProducts.value.every((p) => selectedProductIds.value.has(p.id))
})

const toggleSelectAll = () => {
  const ids = new Set(selectedProductIds.value)
  for (const p of selectableProducts.value) {
    if (allSelected.value) ids.delete(p.id)
    else ids.add(p.id)
  }
  selectedProductIds.value = ids
}

const toggleProduct = (id: number) => {
  if (busy.value || !canImport(id)) return
  const next = new Set(selectedProductIds.value)
  next.has(id) ? next.delete(id) : next.add(id)
  selectedProductIds.value = next
}

const toggleImportExpand = (id: number) => {
  const next = new Set(importExpandedIds.value)
  next.has(id) ? next.delete(id) : next.add(id)
  importExpandedIds.value = next
}

const getSkuPriceRange = (product: UpstreamProduct) => {
  if (!product.skus || product.skus.length === 0) return product.price_amount || '-'
  const prices = product.skus.map((s) => parseFloat(String(s.price_amount))).filter((p: number) => !isNaN(p) && p > 0)
  if (prices.length === 0) return product.price_amount || '-'
  const min = Math.min(...prices)
  const max = Math.max(...prices)
  return min === max ? `${min}` : `${min} ~ ${max}`
}

const isSkuAvailable = (status: string) =>
  status === 'in_stock' || status === 'low_stock' || status === 'unlimited'

const getSkuStockSummary = (product: UpstreamProduct) => {
  if (!product.skus || product.skus.length === 0) return '-'
  const total = product.skus.length
  const inStock = product.skus.filter((s) => isSkuAvailable(s.stock_status)).length
  if (inStock === total) return t('productMappings.import.stockAllInStock')
  if (inStock === 0) return t('productMappings.import.stockAllOutOfStock')
  return t('productMappings.import.stockPartial', { inStock, total })
}

const getSkuStockClass = (product: UpstreamProduct) => {
  if (!product.skus || product.skus.length === 0) return 'text-muted-foreground'
  const total = product.skus.length
  const inStock = product.skus.filter((s) => isSkuAvailable(s.stock_status)).length
  if (inStock === total) return 'text-emerald-600'
  if (inStock === 0) return 'text-red-500'
  return 'text-amber-600'
}

const openImportModal = () => {
  importConnectionId.value = ''
  importCategoryId.value = '__none__'
  showImportModal.value = true
}

const closeImportModal = () => { showImportModal.value = false }

// 商品预览暂停和重试不会中断分类请求。切换连接时两条请求分别取消。
const fetchUpstreamCategories = async () => {
  const signal = catalogSession
  if (!signal || signal.aborted) return
  const connectionId = importConnectionId.value
  const retry = categoryFailed.value
  categoryFailed.value = false
  loadingUpstreamCategories.value = true
  try {
    const res = await adminAPI.getUpstreamCategories({ connection_id: connectionId, catalog: 1 }, signal)
    if (signal.aborted) return
    upstreamCategories.value = res.data.data?.categories || []
    upstreamCategoriesSupported.value = !!res.data.data?.supported
    if (!upstreamCategoriesSupported.value) importViewMode.value = 'flat'
    else if (retry) importViewMode.value = 'category'
  } catch {
    if (signal.aborted) return
    categoryFailed.value = true
    upstreamCategoriesSupported.value = false
    importViewMode.value = 'flat'
  } finally { if (!signal.aborted) loadingUpstreamCategories.value = false }
}

const categoryPaths = computed(() => {
  const cats = new Map(upstreamCategories.value.map(c => [c.id, c]))
  const paths = new Map([[0, t('productMappings.import.uncategorized')]])
  for (const cat of cats.values()) paths.set(cat.id, buildAdminCategoryPath(cat, cats, item => getLocalizedText(item.name)))
  return paths
})

// 两种视图共用搜索结果，筛选只影响可见行和全选范围，不清空之前的选择。
const visibleProducts = computed(() => {
  const q = keyword.value
  if (!q) return upstreamProducts.value
  return upstreamProducts.value.filter(p => String(p.id) === q ||
    categoryPaths.value.get(p.category_id || 0)?.toLowerCase().includes(q) ||
    Object.values(p.title || {}).some(title => String(title).toLowerCase().includes(q)))
})

const productsByCategory = computed(() => {
  const groups = new Map<number, UpstreamProduct[]>()
  for (const product of visibleProducts.value) {
    const id = product.category_id || 0
    if (!groups.has(id)) groups.set(id, [])
    groups.get(id)!.push(product)
  }
  return groups
})

const categoryDisplayList = computed(() => {
  const result = []
  for (const [id, path] of categoryPaths.value) {
    const products = productsByCategory.value.get(id) || []
    if (!products.length && (!id || !path.toLowerCase().includes(keyword.value))) continue
    const ids = products.filter(p => canImport(p.id)).map(p => p.id)
    const mapped = products.filter(p => mappedUpstreamIds.value.has(p.id)).length
    result.push({ id, path, productCount: products.length, ids, mapped, pending: products.length - ids.length - mapped })
  }
  return result
})

const markMapped = (ids: number[]) => {
  mappedUpstreamIds.value = new Set([...mappedUpstreamIds.value, ...ids])
}

// 超时后只核对本地映射，避免从上游重新拉取第一页。
const reconcileMapped = async () => {
  const id = importConnectionId.value
  try {
    const res = await adminAPI.getUpstreamProducts({ connection_id: id, mapped_only: 1 })
    if (importConnectionId.value === id) markMapped(res.data.data?.mapped_ids || [])
  } catch { /* 请求错误由 API 层提示，保留当前选择。 */ }
}

const toggleCategoryExpand = (catId: number) => {
  const s = new Set(expandedCategoryIds.value)
  if (s.has(catId)) s.delete(catId); else s.add(catId)
  expandedCategoryIds.value = s
}

const selectAllInCategory = (catId: number, v: boolean | 'indeterminate') => {
  const products = productsByCategory.value.get(catId) || []
  const s = new Set(selectedProductIds.value)
  const nonMapped = products.filter(p => canImport(p.id))
  if (v === true) {
    for (const p of nonMapped) s.add(p.id)
  } else {
    for (const p of nonMapped) s.delete(p.id)
  }
  selectedProductIds.value = s
}

const isCategoryAllSelected = (catId: number) => {
  const products = productsByCategory.value.get(catId) || []
  const nonMapped = products.filter(p => canImport(p.id))
  return nonMapped.length > 0 && nonMapped.every(p => selectedProductIds.value.has(p.id))
}

function importOutcomeUnknown(error: { businessCode?: number; httpStatus?: number; response?: { status?: number } } | undefined): boolean {
  const status = error?.businessCode ?? error?.httpStatus ?? error?.response?.status
  return status === undefined || status < 400 || status >= 500
}

// 按持久化的批次成员校正统计。具体商品是否已映射仍需按 ID 核对。
const reconcileBatch = async (result: NonNullable<typeof batchResult.value>) => {
  try {
    const res = await adminAPI.getProducts({ import_batch_id: result.id, page_size: 1 })
    const batch = res.data.import_batch
    if (batch?.id !== result.id || batch.created_count < result.created) return
    const additional = batch.created_count - result.created
    result.created = batch.created_count
    const resolved = Math.min(result.uncertain, additional)
    result.uncertain -= resolved
    result.existing = Math.max(0, result.existing - (additional - resolved))
  } catch { /* An unconfirmed result remains visible with the batch link. */ }
}

function newImportBatchID(): string {
  if (crypto.randomUUID) return crypto.randomUUID()
  // Intranet HTTP dashboards may only expose getRandomValues.
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = ((bytes[6] ?? 0) & 0x0f) | 0x40
  bytes[8] = ((bytes[8] ?? 0) & 0x3f) | 0x80
  const hex = Array.from(bytes, value => value.toString(16).padStart(2, '0')).join('')
  return [hex.slice(0, 8), hex.slice(8, 12), hex.slice(12, 16), hex.slice(16, 20), hex.slice(20)].join('-')
}

const handleImportCategory = async (catId: number, ids: number[]) => {
  if (busy.value || !wholeCategory.value || !importConnectionId.value || !ids.length) return
  // Validate: must have autoCreateCategory or a selected local category
  const localCatId = !autoCreateCategory.value && importCategoryId.value !== '__none__' ? Number(importCategoryId.value) : 0
  if (!autoCreateCategory.value && localCatId === 0) {
    notifyError(t('productMappings.import.selectCategoryFirst'))
    return
  }
  // 上游「未分类」组没有分类可供自动创建，必须指定本地分类
  if (catId === 0 && localCatId === 0) {
    notifyError(t('productMappings.import.uncategorizedNeedsLocalCategory'))
    return
  }
  const batchID = newImportBatchID()
  batchResult.value = undefined
  categoryImporting.value = true
  const paused = pauseCatalog()
  failureIds.value = []
  try {
    const res = await adminAPI.batchImportByCategory({
      import_batch_id: batchID,
      connection_id: Number(importConnectionId.value),
      upstream_category_id: catId,
      catalog_version: catalogVersion.value,
      auto_create_category: autoCreateCategory.value,
      local_category_id: localCatId || undefined,
    })
    const data = res.data.data as { errors?: { upstream_product_id: number; error: string }[]; mapped_ids?: number[]; total: number; success_count: number; import_batch_id: string; created_count: number; existing_count: number; category_name?: string } | null
    const total = data?.total || 0
    const success = data?.success_count || 0
    if (data?.import_batch_id === batchID) batchResult.value = { id: batchID, created: data.created_count, existing: data.existing_count, failed: total - success, uncertain: 0 }
    if (success === total) {
      notifySuccess(t('productMappings.import.categoryImportSuccess', { success, total }))
    } else {
      notifySuccess(t('productMappings.import.categoryImportPartial', { success, total }))
    }
    if (data?.mapped_ids) markMapped(data.mapped_ids)
    else await reconcileMapped()
    recordFailures(data?.errors || [], catId)
    fetchMappings(1)
    fetchCategories()
  } catch (err: any) {
    if (importOutcomeUnknown(err)) {
      for (const id of ids) pendingIds.value.add(id)
      batchResult.value = { id: batchID, created: 0, existing: 0, failed: 0, uncertain: ids.length }
      await checkResults()
    }
    notifyError(err?.response?.data?.message || err?.message)
  } finally {
    categoryImporting.value = false
    if (paused) resumeCatalog()
  }
}

function loadCatalog(refresh = false) {
  const id = importConnectionId.value
  catalogSession = startCatalog(id, refresh)
  if (!refresh) {
    pendingIds.value = pendingByConnection.get(id) || new Set()
    if (id) pendingByConnection.set(id, pendingIds.value)
    selectedProductIds.value = new Set()
    importExpandedIds.value = new Set()
    expandedCategoryIds.value = new Set()
    failureIds.value = []
    failedCategory.clear()
    autoCreateCategory.value = false
    catalogSearch.value = ''
    upstreamCategories.value = []
    upstreamCategoriesSupported.value = false
    categoryFailed.value = false
    importViewMode.value = 'category'
    batchResult.value = undefined
  }
  if (id) void fetchUpstreamCategories()
}

watch([showImportModal, importConnectionId], ([open]) => {
  if (open) loadCatalog()
  else stopCatalog()
})

// 新目录可能带回其他管理员刚建立的映射，已确认的 ID 不能再次提交。
watch(mappedUpstreamIds, mapped => {
  for (const id of mapped) {
    pendingIds.value.delete(id)
    failedCategory.delete(id)
    selectedProductIds.value.delete(id)
  }
})

const checkResults = async () => {
  checking.value = true
  try {
    if (batchResult.value) await reconcileBatch(batchResult.value)
    await reconcileMapped()
    void fetchMappings(1)
  } finally { checking.value = false }
}

const recordFailures = (failures: { upstream_product_id: number; error?: string }[], category?: number) => {
  failureIds.value = failures.map(r => r.upstream_product_id).filter(canImport)
  for (const id of failureIds.value) {
    selectedProductIds.value.add(id)
    if (category !== undefined) failedCategory.set(id, category)
  }
  if (failures.length) notifyError(failures.map(r => {
    const prod = upstreamProducts.value.find(p => p.id === r.upstream_product_id)
    return `${prod ? getLocalizedText(prod.title) : '#' + r.upstream_product_id}: ${r.error || t('productMappings.import.unknownError')}`
  }).join('\n'))
}

const BATCH_SIZE = 3

const handleBatchImport = async (source: Iterable<number>, category?: number) => {
  if (busy.value || !importConnectionId.value) return
  // 确认前固定可见范围。后续翻页、搜索或其他分类的勾选都不能扩大本批商品。
  const ids = Array.from(source).filter(canImport)
  if (ids.length === 0) return
  // 自动创建分类开关只在分类视图显示；平铺视图下即使状态残留也不能生效
  const inCategoryView = importViewMode.value === 'category' && upstreamCategoriesSupported.value
  const autoCreate = inCategoryView && autoCreateCategory.value
  const categoryId = !autoCreate && importCategoryId.value !== '__none__' ? Number(importCategoryId.value) : 0
  // 无分类商品无法上架（product_category_invalid），所以两种视图都必须有分类
  if (!autoCreate && categoryId === 0) {
    notifyError(t(inCategoryView ? 'productMappings.import.selectCategoryFirst' : 'productMappings.import.selectCategoryRequired'))
    return
  }
  if (autoCreate && ids.some(id => (category ?? failedCategory.get(id)) === 0)) {
    notifyError(t('productMappings.import.uncategorizedNeedsLocalCategory'))
    return
  }
  const batchID = newImportBatchID()
  importing.value = true
  const paused = pauseCatalog()
  importProgress.value = { done: 0, total: ids.length, success: 0 }
  const allResults: { upstream_product_id: number; success: boolean; already_exists?: boolean; uncertain?: boolean; error?: string }[] = []
  let successCount = 0
  let supportsBatch = true

  try {
    if (category !== undefined && !await confirmAction(t('productMappings.import.confirmLoaded', {
      name: categoryPaths.value.get(category), count: ids.length,
    }))) return
    batchResult.value = undefined
    failureIds.value = []
    // 重试分类失败项时也要复核原分类，不能与普通勾选项共用同一请求。
    for (let i = 0; i < ids.length;) {
      const expected = category ?? failedCategory.get(ids[i]!)
      const batchIds: number[] = []
      while (i < ids.length && batchIds.length < BATCH_SIZE && (category ?? failedCategory.get(ids[i]!)) === expected) {
        batchIds.push(ids[i++]!)
      }
      try {
        const res = await adminAPI.batchImportUpstreamProducts({
          import_batch_id: batchID,
          connection_id: Number(importConnectionId.value),
          upstream_product_ids: batchIds,
          expected_upstream_category_id: expected,
          category_id: categoryId || undefined,
          auto_create_category: autoCreate,
        })
        const result = res.data.data as { results?: typeof allResults; success_count?: number; import_batch_id?: string } | null
        if (result?.import_batch_id !== batchID) supportsBatch = false
        for (const id of batchIds) {
          const item = result?.results?.find(r => r.upstream_product_id === id)
          if (item?.success) successCount++
          allResults.push(item ?? { upstream_product_id: id, success: false, uncertain: true })
        }
      } catch (batchErr: any) {
        if (expected === undefined && (batchErr?.httpStatus ?? batchErr?.response?.status) === 404) {
          // 后端不支持批量接口，逐条导入
          for (const id of batchIds) {
            try {
              const single = await adminAPI.importUpstreamProduct({ import_batch_id: batchID, connection_id: Number(importConnectionId.value), upstream_product_id: id, category_id: categoryId || undefined, auto_create_category: autoCreate })
              if (single.data.data?.import_batch_id !== batchID) supportsBatch = false
              allResults.push({ upstream_product_id: id, success: true }); successCount++
            } catch (singleErr: any) {
              allResults.push({ upstream_product_id: id, success: false, uncertain: importOutcomeUnknown(singleErr), error: singleErr?.response?.data?.message || singleErr?.message })
            }
          }
        } else {
          // 整批失败
          for (const id of batchIds) {
            allResults.push({ upstream_product_id: id, success: false, uncertain: importOutcomeUnknown(batchErr), error: batchErr?.response?.data?.message || batchErr?.message })
          }
        }
      }
      importProgress.value = { done: i, total: ids.length, success: successCount }
    }

    const existing = allResults.filter(r => r.already_exists).length
    const uncertain = allResults.filter(r => r.uncertain)
    const failures = allResults.filter(r => !r.success && !r.already_exists && !r.uncertain)
    markMapped(allResults.filter(r => r.success || r.already_exists).map(r => r.upstream_product_id))
    for (const row of uncertain) {
      pendingIds.value.add(row.upstream_product_id)
      selectedProductIds.value.delete(row.upstream_product_id)
    }
    recordFailures(failures, category)
    const counts = { created: successCount, existing, failed: failures.length, uncertain: uncertain.length }
    if (supportsBatch) {
      batchResult.value = { id: batchID, ...counts }
      if (existing || uncertain.length) await reconcileBatch(batchResult.value)
    }
    if (uncertain.length) await reconcileMapped()
    const confirmed = batchResult.value ?? counts
    if (confirmed.created + confirmed.existing === ids.length) notifySuccess(t('productMappings.import.batchCounts', confirmed))
    else if (successCount) notifySuccess(t('productMappings.import.batchPartial', { success: successCount, total: ids.length }))
    void fetchMappings(1)
    if (autoCreate) void fetchCategories()
  } catch (err: any) {
    notifyError(err?.response?.data?.message || err?.message)
  } finally {
    importing.value = false
    if (paused) resumeCatalog()
  }
}

onMounted(() => { fetchConnections(); fetchCategories(); fetchMappings() })
</script>

<template>
  <div class="space-y-6">
    <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
      <h1 class="text-2xl font-semibold">{{ t('productMappings.title') }}</h1>
      <div class="flex w-full gap-2 sm:w-auto">
        <Button variant="outline" class="w-full sm:w-auto" :disabled="refreshing" @click="refresh">{{ t('productMappings.refresh') }}</Button>
        <Button class="w-full sm:w-auto" @click="openImportModal">{{ t('productMappings.importButton') }}</Button>
      </div>
    </div>

    <ImportBatchResult v-if="batchResult && !showImportModal" v-bind="batchResult" />

    <!-- Filter -->
    <div class="rounded-xl border border-border bg-card p-4 shadow-sm">
      <div class="flex flex-wrap items-center gap-3">
        <Select v-model="filters.connection_id" @update:modelValue="handleFilterChange">
          <SelectTrigger class="h-9 w-full sm:w-[220px]">
            <SelectValue :placeholder="t('productMappings.filter.connectionPlaceholder')" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="__all__">{{ t('productMappings.filter.allConnections') }}</SelectItem>
            <SelectItem v-for="conn in connections" :key="conn.id" :value="String(conn.id)">{{ conn.name }}</SelectItem>
          </SelectContent>
        </Select>
        <Select v-model="filters.category_id" @update:modelValue="handleFilterChange">
          <SelectTrigger class="h-9 w-full sm:w-[220px]">
            <SelectValue :placeholder="t('admin.products.filters.categoryPlaceholder')" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="__all__">{{ t('admin.products.filters.categoryAll') }}</SelectItem>
            <SelectItem
              v-for="item in categoryOptions"
              :key="item.category.id"
              :value="String(item.category.id)"
              class="max-w-[calc(100vw-2rem)] [overflow-wrap:anywhere]"
                    :style="{ paddingLeft: `${item.depth * 12 + 8}px` }"
            >
              {{ getCategoryOptionLabel(item.category) }}
            </SelectItem>
          </SelectContent>
        </Select>
        <div class="relative w-full sm:w-[220px]">
          <div class="absolute left-3 top-1/2 -translate-y-1/2 text-muted-foreground">
            <svg class="h-4 w-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
              <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M21 21l-6-6m2-5a7 7 0 11-14 0 7 7 0 0114 0z" />
            </svg>
          </div>
          <Input
            v-model="filters.search"
            :placeholder="t('productMappings.filter.searchPlaceholder')"
            class="pl-9 h-9"
            @update:modelValue="debouncedSearch"
          />
        </div>
        <Input v-model="filters.product_id" class="w-full sm:w-36" inputmode="numeric" type="search"
          :placeholder="t('productMappings.filter.localProductId')" :aria-label="t('productMappings.filter.localProductId')"
          @update:modelValue="debouncedSearch" @keydown.enter="handleFilterChange" />
        <ImportBatchFilter :model-value="filters.import_batch_id" @update:model-value="value => { filters.import_batch_id = value; handleFilterChange() }" />
        <Select v-model="filters.upstream_status" @update:modelValue="handleFilterChange">
          <SelectTrigger class="h-9 w-full sm:w-[180px]">
            <SelectValue :placeholder="t('productMappings.filter.upstreamStatusPlaceholder')" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="__all__">{{ t('productMappings.filter.allUpstreamStatus') }}</SelectItem>
            <SelectItem value="inactive">{{ t('productMappings.filter.upstreamInactive') }}</SelectItem>
            <SelectItem value="deleted">{{ t('productMappings.filter.upstreamDeleted') }}</SelectItem>
          </SelectContent>
        </Select>
        <Select v-model="filters.product_status" @update:modelValue="handleFilterChange">
          <SelectTrigger class="h-9 w-full sm:w-[180px]">
            <SelectValue :placeholder="t('productMappings.filter.productStatusPlaceholder')" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="__all__">{{ t('productMappings.filter.allProductStatus') }}</SelectItem>
            <SelectItem value="active">{{ t('productMappings.filter.productActive') }}</SelectItem>
            <SelectItem value="inactive">{{ t('productMappings.filter.productInactive') }}</SelectItem>
          </SelectContent>
        </Select>
      </div>
    </div>

    <!-- Batch action bar -->
    <div v-if="selectedMappingIds.size > 0" class="flex flex-wrap items-center gap-3 rounded-xl border border-primary/20 bg-primary/5 px-4 py-3">
      <span class="text-sm font-medium">{{ t('productMappings.batch.selected', { count: selectedMappingIds.size }) }}</span>
      <div class="flex flex-wrap gap-2">
        <Button size="sm" variant="outline" :disabled="batchOperating" @click="handleBatchSync">{{ t('productMappings.batch.sync') }}</Button>
        <Button size="sm" variant="outline" :disabled="batchOperating" @click="handleBatchStatus(true)">{{ t('productMappings.batch.enable') }}</Button>
        <Button size="sm" variant="outline" :disabled="batchOperating" @click="handleBatchStatus(false)">{{ t('productMappings.batch.disable') }}</Button>
        <Button size="sm" variant="destructive" :disabled="batchOperating" @click="handleBatchDelete">{{ t('productMappings.batch.delete') }}</Button>
      </div>
      <button class="ml-auto text-xs text-muted-foreground hover:text-foreground" @click="selectedMappingIds = new Set()">{{ t('productMappings.batch.clearSelection') }}</button>
    </div>

    <!-- Mapping list -->
    <div class="space-y-3">
      <div v-if="loading" class="rounded-xl border border-border bg-card overflow-hidden">
        <TableSkeleton :columns="5" :rows="5" />
      </div>
      <div v-else-if="mappings.length === 0" class="rounded-xl border border-border bg-card px-6 py-12 text-center text-muted-foreground">
        {{ t('productMappings.empty') }}
      </div>
      <div v-if="!loading && mappings.length > 0" class="flex items-center gap-2 px-1">
        <Checkbox :model-value="allMappingsSelected ? true : (selectedMappingIds.size > 0 ? 'indeterminate' : false)" @update:model-value="toggleAllMappings" />
        <span class="text-xs text-muted-foreground">{{ t('productMappings.batch.selectAll') }}</span>
      </div>

      <div
        v-for="mapping in mappings"
        :key="mapping.id"
        class="rounded-xl border border-border bg-card overflow-hidden transition-shadow"
        :class="expandedMappingId === mapping.id ? 'shadow-md ring-1 ring-primary/20' : 'shadow-sm'"
      >
        <!-- Collapsed row -->
        <div
          class="flex flex-col gap-3 px-5 py-4 cursor-pointer transition-colors hover:bg-muted/20 sm:flex-row sm:items-center sm:gap-4"
          @click="toggleMappingExpand(mapping)"
        >
          <!-- Checkbox -->
          <div @click.stop>
            <Checkbox :model-value="selectedMappingIds.has(mapping.id)" @update:model-value="() => toggleMappingSelect(mapping.id)" />
          </div>
          <!-- Expand arrow -->
          <svg
            class="h-4 w-4 shrink-0 text-muted-foreground transition-transform duration-200"
            :class="expandedMappingId === mapping.id ? 'rotate-90' : ''"
            xmlns="http://www.w3.org/2000/svg" viewBox="0 0 20 20" fill="currentColor"
          >
            <path fill-rule="evenodd" d="M7.21 14.77a.75.75 0 01.02-1.06L11.168 10 7.23 6.29a.75.75 0 111.04-1.08l4.5 4.25a.75.75 0 010 1.08l-4.5 4.25a.75.75 0 01-1.06-.02z" clip-rule="evenodd" />
          </svg>

          <!-- Product info -->
          <div class="min-w-0 flex-1">
            <div class="flex flex-wrap items-center gap-2">
              <span class="break-words text-sm font-medium text-foreground sm:truncate">{{ getLocalProductTitle(mapping) }}</span>
              <span class="shrink-0 text-[10px] font-mono text-muted-foreground">#{{ mapping.local_product_id }}</span>
              <span
                class="shrink-0 inline-flex rounded-full border px-2 py-0.5 text-[10px]"
                :class="mapping.is_active ? 'text-emerald-700 border-emerald-200 bg-emerald-50' : 'text-muted-foreground border-border bg-muted/30'"
              >
                {{ mapping.is_active ? t('productMappings.status.active') : t('productMappings.status.inactive') }}
              </span>
              <span
                v-if="mapping.upstream_status === 'inactive'"
                class="shrink-0 inline-flex rounded-full border border-amber-200 bg-amber-50 px-2 py-0.5 text-[10px] text-amber-700"
              >
                {{ t('productMappings.upstreamStatus.inactive') }}
              </span>
              <span
                v-else-if="mapping.upstream_status === 'deleted'"
                class="shrink-0 inline-flex rounded-full border border-red-200 bg-red-50 px-2 py-0.5 text-[10px] text-red-700"
              >
                {{ t('productMappings.upstreamStatus.deleted') }}
              </span>
            </div>
            <div class="mt-1 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
              <span>{{ t('productMappings.columns.connection') }}: <span class="text-foreground">{{ getConnectionName(mapping.connection_id) }}</span></span>
              <span>{{ t('productMappings.detail.upstreamId') }}: <span class="font-mono text-foreground">{{ mapping.upstream_product_id }}</span></span>
              <span>{{ t('productMappings.detail.localPrice') }}: <span class="font-mono text-foreground">{{ getLocalPriceRange(mapping) }}</span></span>
              <span>SKU: <span class="text-foreground">{{ getLocalSkuCount(mapping) }}</span></span>
              <span>{{ t('productMappings.columns.lastSynced') }}: {{ formatTime((mapping.last_synced_at ?? mapping.last_sync_at) as string | undefined) }}</span>
            </div>
          </div>

          <!-- Actions -->
          <div class="flex w-full flex-col gap-2 sm:w-auto sm:flex-row sm:items-center sm:gap-2 shrink-0" @click.stop>
            <Button size="sm" variant="outline" class="w-full sm:w-auto" :disabled="syncingId === mapping.id" @click="handleSync(mapping)">
              {{ syncingId === mapping.id ? t('productMappings.actions.syncing') : t('productMappings.actions.sync') }}
            </Button>
            <Button size="sm" variant="outline" class="w-full sm:w-auto" @click="handleToggleStatus(mapping)">
              {{ mapping.is_active ? t('productMappings.actions.disable') : t('productMappings.actions.enable') }}
            </Button>
            <Button size="sm" variant="destructive" class="w-full sm:w-auto" @click="handleDelete(mapping)">{{ t('admin.common.delete') }}</Button>
          </div>
        </div>

        <!-- Expanded detail -->
        <div v-if="expandedMappingId === mapping.id" class="border-t border-border bg-muted/10">
          <div v-if="detailLoading" class="px-6 py-8 text-center text-sm text-muted-foreground">
            {{ t('admin.common.loading') }}
          </div>
          <div v-else-if="!detailData" class="px-6 py-8 text-center text-sm text-muted-foreground">
            {{ t('productMappings.detail.loadFailed') }}
          </div>
          <div v-else class="px-5 py-4">
            <!-- SKU comparison table -->
            <h4 class="mb-3 text-xs font-semibold uppercase tracking-wider text-muted-foreground">
              {{ t('productMappings.detail.skuComparison') }}
            </h4>
            <div class="overflow-x-auto rounded-lg border border-border">
              <table class="min-w-[860px] w-full text-xs">
                <thead>
                  <tr class="bg-muted/50 text-muted-foreground">
                    <th class="min-w-[160px] px-3 py-2.5 text-left font-medium">{{ t('productMappings.detail.skuCode') }}</th>
                    <th class="min-w-[220px] px-3 py-2.5 text-left font-medium">{{ t('productMappings.import.skuSpec') }}</th>
                    <th class="min-w-[120px] px-3 py-2.5 text-right font-medium">{{ t('productMappings.detail.localPrice') }}</th>
                    <th class="min-w-[120px] px-3 py-2.5 text-right font-medium">{{ t('productMappings.detail.upstreamPrice') }}</th>
                    <th class="min-w-[120px] px-3 py-2.5 text-right font-medium">{{ t('productMappings.detail.costPrice') }}</th>
                    <th class="min-w-[120px] px-3 py-2.5 text-center font-medium">{{ t('productMappings.detail.priceDiff') }}</th>
                    <th class="min-w-[120px] px-3 py-2.5 text-center font-medium">{{ t('productMappings.detail.upstreamStock') }}</th>
                    <th class="min-w-[120px] px-3 py-2.5 text-center font-medium">{{ t('productMappings.detail.upstreamActive') }}</th>
                  </tr>
                </thead>
                <tbody class="divide-y divide-border">
                  <tr v-if="!mapping.product?.skus?.length" >
                    <td colspan="8" class="px-3 py-6 text-center text-muted-foreground">{{ t('productMappings.detail.noSkus') }}</td>
                  </tr>
                  <tr
                    v-for="sku in (mapping.product?.skus as AdminProductSKU[] | undefined) || []"
                    :key="sku.id"
                    class="hover:bg-muted/20"
                  >
                    <td class="min-w-[160px] px-3 py-2.5 font-mono text-muted-foreground break-all">{{ sku.sku_code }}</td>
                    <td class="min-w-[220px] px-3 py-2.5 text-foreground break-words">{{ formatSpecValues(sku.spec_values) }}</td>
                    <td class="min-w-[120px] px-3 py-2.5 text-right font-mono text-foreground">{{ sku.price_amount }}</td>
                    <td class="min-w-[120px] px-3 py-2.5 text-right font-mono">
                      <template v-if="skuMappingByLocalId[sku.id]">
                        <span class="text-foreground">{{ skuMappingByLocalId[sku.id]?.upstream_price }}</span>
                        <span v-if="getConnectionExchangeRate(mapping.connection_id) !== 1" class="ml-0.5 text-[10px] text-muted-foreground">&times;{{ getConnectionExchangeRate(mapping.connection_id) }}</span>
                      </template>
                      <span v-else class="text-muted-foreground">-</span>
                    </td>
                    <td class="min-w-[120px] px-3 py-2.5 text-right font-mono">
                      <template v-if="skuMappingByLocalId[sku.id]">
                        <span class="text-foreground">{{ toLocalCurrency(Number(skuMappingByLocalId[sku.id]?.upstream_price), mapping.connection_id).toFixed(2) }}</span>
                      </template>
                      <span v-else class="text-muted-foreground">-</span>
                    </td>
                    <td class="px-3 py-2.5 text-center">
                      <template v-if="skuMappingByLocalId[sku.id]">
                        <span
                          v-if="Number(sku.price_amount) !== toLocalCurrency(Number(skuMappingByLocalId[sku.id]?.upstream_price), mapping.connection_id)"
                          class="inline-flex rounded-full px-1.5 py-0.5 text-[10px] font-medium border"
                          :class="Number(sku.price_amount) > toLocalCurrency(Number(skuMappingByLocalId[sku.id]?.upstream_price), mapping.connection_id) ? 'text-emerald-700 bg-emerald-50 border-emerald-200' : 'text-red-700 bg-red-50 border-red-200'"
                        >
                          {{ Number(sku.price_amount) > toLocalCurrency(Number(skuMappingByLocalId[sku.id]?.upstream_price), mapping.connection_id) ? '+' : '' }}{{ (Number(sku.price_amount) - toLocalCurrency(Number(skuMappingByLocalId[sku.id]?.upstream_price), mapping.connection_id)).toFixed(2) }}
                        </span>
                        <span v-else class="text-emerald-600">-</span>
                      </template>
                      <span v-else class="text-muted-foreground">-</span>
                    </td>
                    <td class="px-3 py-2.5 text-center">
                      <template v-if="skuMappingByLocalId[sku.id]">
                        <span
                          class="inline-flex rounded-full px-1.5 py-0.5 text-[10px]"
                          :class="(skuMappingByLocalId[sku.id]?.upstream_stock ?? 0) !== 0
                            ? 'text-emerald-700 bg-emerald-50'
                            : 'text-red-600 bg-red-50'"
                        >
                          {{ (skuMappingByLocalId[sku.id]?.upstream_stock ?? 0) !== 0 ? ((skuMappingByLocalId[sku.id]?.upstream_stock ?? 0) < 0 ? t('productMappings.import.unlimited') : t('productMappings.import.inStock')) : t('productMappings.import.outOfStock') }}
                        </span>
                      </template>
                      <span v-else class="text-muted-foreground">-</span>
                    </td>
                    <td class="px-3 py-2.5 text-center">
                      <template v-if="skuMappingByLocalId[sku.id]">
                        <span
                          class="inline-block h-2 w-2 rounded-full"
                          :class="skuMappingByLocalId[sku.id]?.upstream_is_active ? 'bg-emerald-500' : 'bg-gray-300'"
                        />
                      </template>
                      <span v-else class="text-muted-foreground">-</span>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>

            <!-- Mapping metadata -->
            <div class="mt-4 flex flex-wrap gap-x-6 gap-y-1 text-xs text-muted-foreground">
              <span>{{ t('productMappings.detail.mappingId') }}: <span class="font-mono text-foreground">{{ mapping.id }}</span></span>
              <span>{{ t('productMappings.detail.createdAt') }}: {{ formatTime(mapping.created_at) }}</span>
              <span>{{ t('productMappings.detail.updatedAt') }}: {{ formatTime(mapping.updated_at) }}</span>
              <span v-if="mapping.product?.fulfillment_type">
                {{ t('productMappings.detail.fulfillmentType') }}:
                <span class="text-foreground">{{ mapping.product.fulfillment_type }}</span>
              </span>
            </div>
          </div>
        </div>
      </div>

      <!-- Pagination -->
      <ListPagination
        :page="pagination.page"
        :total-page="pagination.total_page"
        :total="pagination.total"
        :page-size="pagination.page_size"
        :page-size-options="pageSizeOptions"
        @change-page="changePage"
        @change-page-size="changePageSize"
      />
    </div>

    <!-- Import Dialog -->
    <Dialog :open="showImportModal" @update:open="(value: boolean) => { if (!value && !busy) closeImportModal() }">
      <DialogScrollContent class="my-2 flex max-h-[90dvh] w-[calc(100vw-1rem)] max-w-5xl flex-col gap-3 p-4 sm:p-6" @interact-outside="(e: Event) => e.preventDefault()">
        <DialogHeader>
          <DialogTitle>{{ t('productMappings.importTitle') }}</DialogTitle>
          <DialogDescription class="sr-only">{{ t('productMappings.import.selectConnectionFirst') }}</DialogDescription>
        </DialogHeader>
        <!-- 优先让商品区使用剩余高度。极矮窗口允许表单滚动，底部操作始终留在弹窗内。 -->
        <div class="-mx-1 flex min-h-0 flex-col gap-3 overflow-y-auto p-1">
          <ImportBatchResult v-if="batchResult" v-bind="batchResult" class="shrink-0" />
          <div v-if="retryIds.length || pendingIds.size" class="flex shrink-0 flex-wrap items-center gap-2 text-xs">
            <Button v-if="retryIds.length" size="sm" variant="outline" :disabled="busy" @click="handleBatchImport(retryIds)">{{ t('productMappings.import.retryFailed', { count: retryIds.length }) }}</Button>
            <Button v-if="pendingIds.size" size="sm" variant="outline" :disabled="busy" @click="checkResults">{{ t('productMappings.import.recheck', { count: pendingIds.size }) }}</Button>
          </div>
          <!-- Connection selector + view mode toggle -->
          <div class="flex shrink-0 flex-col gap-3 lg:flex-row lg:items-end">
            <div class="min-w-[200px] flex-1">
              <label class="mb-1.5 block text-xs font-medium text-muted-foreground">{{ t('productMappings.import.selectConnection') }}</label>
              <Select v-model="importConnectionId" :disabled="busy">
                <SelectTrigger class="h-9 w-full"><SelectValue :placeholder="t('productMappings.import.selectConnectionPlaceholder')" /></SelectTrigger>
                <SelectContent>
                  <SelectItem v-for="conn in connections" :key="conn.id" :value="String(conn.id)">{{ conn.name }}</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <!-- View mode tabs (only show when categories are supported) -->
            <div v-if="importConnectionId && upstreamCategoriesSupported" class="flex items-center gap-1 rounded-lg border border-border p-0.5">
              <button
                :disabled="busy" class="rounded-md px-3 py-1.5 text-xs font-medium transition-colors"
                :class="importViewMode === 'category' ? 'bg-primary text-primary-foreground' : 'text-muted-foreground hover:text-foreground'"
                @click="importViewMode = 'category'"
              >{{ t('productMappings.import.byCategory') }}</button>
              <button
                :disabled="busy" class="rounded-md px-3 py-1.5 text-xs font-medium transition-colors"
                :class="importViewMode === 'flat' ? 'bg-primary text-primary-foreground' : 'text-muted-foreground hover:text-foreground'"
                @click="importViewMode = 'flat'"
              >{{ t('productMappings.import.flatList') }}</button>
            </div>
          </div>

          <!-- Category options: auto-create + local category selector -->
          <div v-if="importConnectionId" class="flex shrink-0 flex-col gap-3 lg:flex-row lg:items-end">
            <div v-if="importViewMode === 'category' && upstreamCategoriesSupported" class="flex items-center gap-2">
              <Switch id="auto-create-cat" v-model="autoCreateCategory" :disabled="busy" />
              <Label for="auto-create-cat" class="text-xs font-medium text-muted-foreground cursor-pointer">{{ t('productMappings.import.autoCreateCategory') }}</Label>
            </div>
            <div v-if="!autoCreateCategory || importViewMode === 'flat'" class="min-w-[200px] flex-1">
              <label class="mb-1.5 block text-xs font-medium text-muted-foreground">{{ t('productMappings.import.category') }}</label>
              <Select v-model="importCategoryId" :disabled="busy">
                <SelectTrigger class="h-9 w-full"><SelectValue :placeholder="t('productMappings.import.categoryPlaceholder')" /></SelectTrigger>
                <SelectContent>
                  <SelectItem value="__none__">{{ t('productMappings.import.noCategory') }}</SelectItem>
                  <SelectItem
                    v-for="item in categoryOptions"
                    :key="item.category.id"
                    :value="String(item.category.id)"
                    :disabled="!item.selectable"
                    class="max-w-[calc(100vw-2rem)] [overflow-wrap:anywhere]"
                    :style="{ paddingLeft: `${item.depth * 12 + 8}px` }"
                  >
                    {{ getCategoryOptionLabel(item.category) }}
                  </SelectItem>
                </SelectContent>
              </Select>
            </div>
          </div>

          <div v-if="importConnectionId" class="shrink-0 space-y-2">
            <div class="flex items-center gap-2">
              <Input v-model="catalogSearch" type="search" class="h-9 min-w-0" :placeholder="t('productMappings.import.catalogSearch')" />
              <Button size="sm" variant="outline" :disabled="busy" @click="loadCatalog(true)">{{ t('productMappings.import.refreshCatalog') }}</Button>
            </div>
            <div class="flex flex-wrap items-center gap-2 text-xs text-muted-foreground" role="status">
              <span class="font-medium tabular-nums">{{ upstreamProducts.length }} / {{ upstreamTotal || (catalogComplete ? 0 : '—') }}</span>
              <span :class="{ 'text-amber-600': ['failed', 'incomplete'].includes(catalogStatus) }">{{ t(`productMappings.import.catalogStatus.${catalogStatus}`, { seconds: remaining }) }}</span>
              <span v-if="catalogStatus === 'loading'" class="tabular-nums" :class="{ 'text-amber-600': elapsed >= 10 }">{{ t('productMappings.import.pageElapsed', { page: catalogPage, seconds: elapsed }) }}</span>
              <span v-else-if="!catalogComplete">{{ t('productMappings.import.pageNumber', { page: catalogPage }) }}</span>
              <span v-if="retryCount && catalogActive">{{ t('productMappings.import.retryCount', { count: retryCount }) }}</span>
              <span v-if="keyword">{{ t('productMappings.import.searchMatches', { count: visibleProducts.length }) }}</span>
              <button v-if="catalogActive" class="ml-auto font-medium text-primary hover:underline" :disabled="busy" @click="pauseCatalog">{{ t('productMappings.import.pauseCatalog') }}</button>
              <button v-else-if="catalogStatus === 'failed' || catalogStatus === 'paused'" class="ml-auto font-medium text-primary hover:underline" :disabled="busy" @click="resumeCatalog">{{ t('productMappings.import.resumeCatalog') }}</button>
            </div>
            <p v-if="catalogHint" class="text-xs text-amber-600">{{ catalogHint }}</p>
            <div v-if="categoryFailed" class="flex flex-wrap items-center gap-2 text-xs text-amber-600">
              {{ t('productMappings.import.categoryFailed') }}
              <button class="font-medium text-primary hover:underline" :disabled="busy" @click="fetchUpstreamCategories">{{ t('productMappings.import.retryCategories') }}</button>
            </div>
            <p v-else-if="!loadingUpstreamCategories && !upstreamCategoriesSupported" class="text-xs text-muted-foreground">{{ t('productMappings.import.categoryUnsupported') }}</p>
            <div v-if="upstreamTotal && catalogStatus !== 'complete'" class="h-1 overflow-hidden rounded-full bg-muted">
              <div class="h-full bg-primary transition-all" :style="{ width: `${Math.min(100, 100 * upstreamProducts.length / upstreamTotal)}%` }" />
            </div>
          </div>

          <!-- ===== Category View Mode ===== -->
          <div v-if="importViewMode === 'category' && upstreamCategoriesSupported" class="flex min-h-36 flex-col overflow-hidden rounded-lg border border-border">
            <div v-if="categoryDisplayList.length === 0" class="px-6 py-12 text-center text-sm text-muted-foreground">{{ t('productMappings.import.noMatches') }}</div>
            <div v-else class="min-h-0 divide-y divide-border overflow-y-auto overscroll-contain">
              <div v-for="catItem in categoryDisplayList" :key="catItem.id">
                <!-- Category header -->
                <div class="flex flex-wrap items-center gap-2 px-3 py-2.5 bg-muted/30 cursor-pointer hover:bg-muted/50 transition-colors" @click="toggleCategoryExpand(catItem.id)">
                  <svg class="h-4 w-4 shrink-0 text-muted-foreground transition-transform duration-200" :class="expandedCategoryIds.has(catItem.id) ? 'rotate-90' : ''" xmlns="http://www.w3.org/2000/svg" viewBox="0 0 20 20" fill="currentColor">
                    <path fill-rule="evenodd" d="M7.21 14.77a.75.75 0 01.02-1.06L11.168 10 7.23 6.29a.75.75 0 111.04-1.08l4.5 4.25a.75.75 0 010 1.08l-4.5 4.25a.75.75 0 01-1.06-.02z" clip-rule="evenodd" />
                  </svg>
                  <div class="min-w-0 flex-1 basis-40 [overflow-wrap:anywhere]">
                    <span class="text-sm font-medium text-foreground">{{ catItem.path }}</span>
                    <span class="ml-2 text-xs text-muted-foreground">{{ catItem.productCount
                      ? t(catalogComplete ? 'productMappings.import.productsCount' : 'productMappings.import.loadedCount', { count: catItem.productCount })
                      : t(catalogComplete ? 'productMappings.import.emptyCategory' : 'productMappings.import.waitingCategory') }}</span>
                    <span v-if="catItem.mapped" class="ml-1 text-xs text-amber-600">({{ catItem.mapped }} {{ t('productMappings.import.alreadyMapped') }})</span>
                  </div>
                  <div v-if="catItem.productCount" class="ml-auto flex max-w-full items-center gap-2" @click.stop>
                    <Checkbox :disabled="busy || !catItem.ids.length" :aria-label="catItem.path"
                      :model-value="isCategoryAllSelected(catItem.id)"
                      @update:model-value="(v) => selectAllInCategory(catItem.id, v)"
                    />
                    <Button v-if="wholeCategory" size="sm" variant="outline" class="h-7 text-xs"
                      :disabled="busy || !catItem.ids.length || !!catItem.pending"
                      @click="handleImportCategory(catItem.id, catItem.ids)"
                    >{{ t('productMappings.import.importCategory') }}</Button>
                    <Button v-else-if="catItem.ids.length" size="sm" variant="outline" class="h-7 text-xs"
                      :disabled="busy" @click="handleBatchImport(catItem.ids, catItem.id)"
                    >{{ t(keyword ? 'productMappings.import.importFiltered' : 'productMappings.import.importLoaded', { count: catItem.ids.length }) }}</Button>
                  </div>
                </div>

                <!-- Expanded product list under this category -->
                <div v-if="expandedCategoryIds.has(catItem.id)">
                  <div
                    v-for="product in (productsByCategory.get(catItem.id) || [])"
                    :key="product.id"
                    class="transition-colors border-t border-border/30"
                    :class="[selectedProductIds.has(product.id) ? 'bg-primary/5' : '', mappedUpstreamIds.has(product.id) ? 'opacity-50' : '']"
                  >
                    <div class="flex items-center gap-3 px-4 pl-11 py-2.5" :class="busy || !canImport(product.id) ? 'cursor-not-allowed' : 'cursor-pointer hover:bg-muted/20'" @click="toggleProduct(product.id)">
                      <div @click.stop>
                        <Checkbox :model-value="selectedProductIds.has(product.id)" :disabled="busy || !canImport(product.id)" @update:model-value="() => toggleProduct(product.id)" />
                      </div>
                      <div class="min-w-0 flex-1">
                        <div class="flex flex-wrap items-center gap-2">
                          <span class="break-words text-sm text-foreground sm:truncate">{{ getLocalizedText(product.title) }}</span>
                          <span class="shrink-0 text-[10px] font-mono text-muted-foreground">#{{ product.id }}</span>
                          <span v-if="pendingIds.has(product.id)" class="text-xs text-amber-600">{{ t('productMappings.import.pending') }}</span>
                          <span v-else-if="mappedUpstreamIds.has(product.id)" class="shrink-0 inline-flex rounded-full border border-amber-200 bg-amber-50 px-2 py-0.5 text-[10px] text-amber-700">
                            {{ t('productMappings.import.alreadyMapped') }}
                          </span>
                        </div>
                        <div class="mt-0.5 flex flex-wrap items-center gap-3 text-xs text-muted-foreground">
                          <span>{{ getSkuPriceRange(product) }}<span v-if="product.currency" class="ml-0.5">{{ product.currency }}</span></span>
                          <span>SKU: {{ product.skus?.length || 0 }}</span>
                          <span :class="getSkuStockClass(product)">{{ getSkuStockSummary(product) }}</span>
                        </div>
                      </div>
                    </div>
                  </div>
                </div>
              </div>
            </div>
          </div>

          <!-- ===== Flat List View Mode ===== -->
          <div v-if="importViewMode === 'flat' || !upstreamCategoriesSupported" class="flex min-h-36 flex-col overflow-hidden rounded-lg border border-border">
            <div v-if="!importConnectionId" class="px-6 py-12 text-center text-sm text-muted-foreground">{{ t('productMappings.import.selectConnectionFirst') }}</div>
            <div v-else-if="loadingUpstream" class="px-6 py-12 text-center text-sm text-muted-foreground">{{ t('productMappings.import.upstreamProductLoading') }}</div>
            <div v-else-if="visibleProducts.length === 0" class="px-6 py-12 text-center text-sm text-muted-foreground">{{ t(keyword || !catalogComplete ? 'productMappings.import.noMatches' : 'productMappings.import.noUpstreamProducts') }}</div>
            <template v-else>
              <div class="flex shrink-0 items-center gap-3 border-b border-border bg-muted/40 px-4 py-2.5">
                <Checkbox :disabled="busy || !selectableProducts.length" :model-value="allSelected ? true : (selectedIds.length > 0 ? 'indeterminate' : false)" @update:model-value="toggleSelectAll" />
                <span class="text-xs font-medium text-muted-foreground">{{ t('productMappings.import.selectAll') }} ({{ selectableProducts.length }})</span>
              </div>
              <div class="min-h-0 divide-y divide-border overflow-y-auto overscroll-contain">
                <div v-for="product in visibleProducts" :key="product.id" class="transition-colors" :class="[selectedProductIds.has(product.id) ? 'bg-primary/5' : '', mappedUpstreamIds.has(product.id) ? 'opacity-50' : '']">
                  <div class="flex items-center gap-3 px-4 py-3" :class="busy || !canImport(product.id) ? 'cursor-not-allowed' : 'cursor-pointer hover:bg-muted/20'" @click="toggleProduct(product.id)">
                    <div @click.stop>
                      <Checkbox :model-value="selectedProductIds.has(product.id)" :disabled="busy || !canImport(product.id)" @update:model-value="() => toggleProduct(product.id)" />
                    </div>
                    <div class="min-w-0 flex-1">
                      <div class="flex flex-wrap items-center gap-2">
                        <span class="break-words text-sm font-medium text-foreground sm:truncate">{{ getLocalizedText(product.title) }}</span>
                        <span class="shrink-0 text-[10px] font-mono text-muted-foreground">#{{ product.id }}</span>
                        <span class="shrink-0 inline-flex rounded-full border px-2 py-0.5 text-[10px]" :class="product.is_active ? 'text-emerald-700 border-emerald-200 bg-emerald-50' : 'text-muted-foreground border-border bg-muted/30'">
                          {{ product.is_active ? t('productMappings.status.active') : t('productMappings.status.inactive') }}
                        </span>
                        <span v-if="pendingIds.has(product.id)" class="text-xs text-amber-600">{{ t('productMappings.import.pending') }}</span>
                          <span v-else-if="mappedUpstreamIds.has(product.id)" class="shrink-0 inline-flex rounded-full border border-amber-200 bg-amber-50 px-2 py-0.5 text-[10px] text-amber-700">
                          {{ t('productMappings.import.alreadyMapped') }}
                        </span>
                      </div>
                      <div class="mt-1 flex flex-wrap items-center gap-4 text-xs text-muted-foreground">
                        <span>{{ t('productMappings.import.colPrice') }}: <span class="font-mono text-foreground">{{ getSkuPriceRange(product) }}</span><span v-if="product.currency" class="ml-0.5">{{ product.currency }}</span></span>
                        <span>SKU: <span class="text-foreground">{{ product.skus?.length || 0 }}</span></span>
                        <span :class="getSkuStockClass(product)">{{ getSkuStockSummary(product) }}</span>
                      </div>
                    </div>
                    <button v-if="product.skus && product.skus.length > 0" class="shrink-0 rounded p-1 text-muted-foreground hover:bg-muted hover:text-foreground transition-colors" @click.stop="toggleImportExpand(product.id)" :title="t('productMappings.import.toggleSkuDetails')">
                      <svg class="h-4 w-4 transition-transform duration-200" :class="importExpandedIds.has(product.id) ? 'rotate-180' : ''" xmlns="http://www.w3.org/2000/svg" viewBox="0 0 20 20" fill="currentColor">
                        <path fill-rule="evenodd" d="M5.23 7.21a.75.75 0 011.06.02L10 11.168l3.71-3.938a.75.75 0 111.08 1.04l-4.25 4.5a.75.75 0 01-1.08 0l-4.25-4.5a.75.75 0 01.02-1.06z" clip-rule="evenodd" />
                      </svg>
                    </button>
                  </div>
                  <div v-if="importExpandedIds.has(product.id) && product.skus && product.skus.length > 0" class="border-t border-border/50 bg-muted/20 px-4 py-2">
                    <div class="ml-7 overflow-x-auto">
                      <div class="grid min-w-[640px] grid-cols-[1fr_auto_auto_auto] gap-x-4 text-xs">
                        <div class="font-medium text-muted-foreground py-1.5 border-b border-border/30">{{ t('productMappings.import.skuSpec') }}</div>
                        <div class="font-medium text-muted-foreground py-1.5 border-b border-border/30 text-right">{{ t('productMappings.import.skuPrice') }}</div>
                        <div class="font-medium text-muted-foreground py-1.5 border-b border-border/30 text-center">{{ t('productMappings.import.skuStock') }}</div>
                        <div class="font-medium text-muted-foreground py-1.5 border-b border-border/30 text-center">{{ t('productMappings.import.skuActive') }}</div>
                        <template v-for="sku in product.skus" :key="sku.id">
                          <div class="py-1.5 text-foreground">
                            <span v-if="sku.sku_code" class="mr-2 break-all font-mono text-muted-foreground">{{ sku.sku_code }}</span>
                            <span>{{ formatSpecValues(sku.spec_values) }}</span>
                          </div>
                          <div class="py-1.5 text-right font-mono text-foreground">{{ sku.price_amount }}<span v-if="product.currency" class="text-muted-foreground ml-0.5">{{ product.currency }}</span></div>
                          <div class="py-1.5 text-center">
                            <span class="inline-flex rounded-full px-1.5 py-0.5 text-[10px]" :class="isSkuAvailable(sku.stock_status) ? 'text-emerald-700 bg-emerald-50' : 'text-red-600 bg-red-50'">
                              {{ isSkuAvailable(sku.stock_status) ? t('productMappings.import.inStock') : t('productMappings.import.outOfStock') }}
                            </span>
                          </div>
                          <div class="py-1.5 text-center"><span class="inline-block h-2 w-2 rounded-full" :class="sku.is_active ? 'bg-emerald-500' : 'bg-gray-300'" /></div>
                        </template>
                      </div>
                    </div>
                  </div>
                </div>
              </div>
            </template>
          </div>
        </div>

        <!-- Footer: selected count + action buttons -->
        <div class="flex shrink-0 flex-col gap-2 border-t border-border pt-3 sm:flex-row sm:items-center sm:justify-between">
          <span v-if="selectedIds.length > 0" class="text-sm text-muted-foreground">{{ t('productMappings.import.selectedCount', { count: selectedIds.length }) }}</span>
          <span v-else />
          <div class="flex flex-col-reverse gap-3 sm:flex-row">
            <Button variant="outline" class="w-full sm:w-auto" :disabled="busy" @click="closeImportModal">{{ t('admin.common.cancel') }}</Button>
            <Button class="w-full sm:w-auto" :disabled="selectedIds.length === 0 || !importConnectionId || busy" @click="handleBatchImport(selectedIds)">
              {{ categoryImporting ? t('productMappings.import.importing') : importing ? t('productMappings.import.importingProgress', { done: importProgress.done, total: importProgress.total, success: importProgress.success }) : t('productMappings.import.submitBatch', { count: selectedIds.length }) }}
            </Button>
          </div>
        </div>
      </DialogScrollContent>
    </Dialog>
  </div>
</template>

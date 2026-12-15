import type { ApiResponse } from '../api/client'

/** 按公开接口的单页上限顺序取全，保留后台给出的商品顺序。切换查询后不再请求后续页。 */
export async function loadHomeCatalog<T extends { id: number }>(
  fetchPage: (params: { page: number; page_size: number }) => Promise<Pick<ApiResponse<T[]>, 'data' | 'pagination'>>,
  isCurrent: () => boolean,
): Promise<T[] | undefined> {
  const products: T[] = []
  let total: number | undefined
  let pages = 1
  for (let page = 1; page <= pages; page++) {
    const { data, pagination } = await fetchPage({ page, page_size: 200 })
    if (!isCurrent()) return
    if (!pagination || pagination.page !== page || !Array.isArray(data)) {
      throw new Error(`Invalid catalog page ${page}`)
    }
    if (page === 1) {
      total = pagination.total
      pages = pagination.total_page
    }
    // 上下架可能改变后续页的偏移量，不能把缺失或重复的批次作为完整货架展示。
    if (pagination.total !== total || pagination.total_page !== pages || (!data.length && total !== 0)) {
      throw new Error(`Catalog changed on page ${page}`)
    }
    products.push(...data)
  }
  if (products.length !== total || new Set(products.map(product => product.id)).size !== total) {
    throw new Error(`Incomplete catalog: received ${products.length} of ${total} products`)
  }
  return products
}

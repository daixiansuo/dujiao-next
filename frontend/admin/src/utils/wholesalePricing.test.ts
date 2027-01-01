import { describe, expect, it } from 'vitest'
import { hasMappedPriceBelowCost } from './wholesalePricing'

describe('对接商品的亏损提示', () => {
  const sku = { id: 1, price_amount: '9.90', cost_price_amount: '9.90' }
  const below = { id: 2, sku_code: 'B', price_amount: 12, cost_price_amount: 15 }
  it('按规格逐个检查，忽略已停用规格和非对接商品', () => {
    expect(hasMappedPriceBelowCost({ is_mapped: true, skus: [sku, below] })).toBe(true)
    expect(hasMappedPriceBelowCost({ is_mapped: true, skus: [sku, { ...below, is_active: false }] })).toBe(false)
    expect(hasMappedPriceBelowCost({ skus: [below] })).toBe(false)
  })
  it('阶梯按规格匹配，专用阶梯优先于通用阶梯', () => {
    const product = { is_mapped: true, skus: [sku] }
    const all = { min_quantity: 10, unit_price: '8.50' }
    expect(hasMappedPriceBelowCost({ ...product, wholesale_prices: [all] })).toBe(true)
    expect(hasMappedPriceBelowCost({ ...product, wholesale_prices: [all, { ...all, sku_id: 1, unit_price: '9.90' }] })).toBe(false)
    expect(hasMappedPriceBelowCost({ ...product, wholesale_prices: [{ ...all, sku_id: 2 }] })).toBe(false)
  })
})

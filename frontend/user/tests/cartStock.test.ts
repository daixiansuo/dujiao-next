import assert from 'node:assert/strict'
import test from 'node:test'
import { createPinia } from 'pinia'
import { useCartStore } from '../src/stores/cart.ts'

test('自动发货的无限库存经过加入、持久化和库存刷新后仍能与零库存区分', (t) => {
  let saved = ''
  const original = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: {
      getItem: () => saved,
      setItem: (_key: string, value: string) => { saved = value },
    },
  })
  t.after(() => {
    if (original) Object.defineProperty(globalThis, 'localStorage', original)
    else Reflect.deleteProperty(globalThis, 'localStorage')
  })

  const cart = useCartStore(createPinia())
  const item = {
    productId: 1, skuId: 2, title: '测试商品', slug: 'auto', priceAmount: '1.00',
    fulfillmentType: 'auto', quantity: 1, skuAutoStockAvailable: -1,
  }
  cart.addItem(item)
  assert.equal(cart.items[0]?.skuAutoStockAvailable, -1)
  cart.updateQuantity(1, 3, 2)
  const restored = useCartStore(createPinia())
  assert.equal(restored.items[0]?.skuAutoStockAvailable, -1)
  for (const [stock, expected] of [[0, 0], [-1, -1], [2, 2], [-2, 0], [-0.5, 0]] as const) {
    restored.patchItem(1, 2, { skuAutoStockAvailable: stock })
    assert.equal(restored.items[0]?.skuAutoStockAvailable, expected)
    assert.equal(restored.items[0]?.quantity, 3)
  }
})

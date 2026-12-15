## Why

已线下退款或人工补发的商品仍可能关联已付款或部分退款订单，导致管理员无法清理商品。

## What Changes

- 单删、批量删除均取消订单和支付状态限制，保留可用和预占卡密校验。
- 保留订单快照、支付和交付记录，不改变订单状态。

## Capabilities

### New Capabilities

无。

### Modified Capabilities

- `product-deletion` 删除资格仅受卡密库存限制。

## Impact

后台商品删除服务及其订单查询依赖。沿用现有商品清理流程，删除上游映射会影响后续自动采购。无接口或数据库结构变更。

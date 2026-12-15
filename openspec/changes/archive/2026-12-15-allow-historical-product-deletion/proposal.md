# Proposal

## Why

已下架且上游已移除的商品因历史订单明细永久无法删除。

## What Changes

单删和批量删除按订单履约状态判断，保留库存保护、历史订单及交付内容。不引入订单清理。

## Capabilities

### New Capabilities
- `product-deletion` 商品删除的订单与库存校验。

### Modified Capabilities

无。

## Impact

调整商品管理、订单查询和三语错误提示。沿用现有接口及表结构。

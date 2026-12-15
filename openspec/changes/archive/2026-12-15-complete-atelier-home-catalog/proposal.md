## Why

Atelier 首页先按全站商品分页再分组，同类商品分散在不同页，分类标题的数量也仅反映当前页。用户在首页可能漏看另一款商品，误以为没有其他选择。

## What Changes

- 无筛选首页按现有公开接口分批加载完整商品，按分类顺序展示，保留组内排序。
- 分类、搜索和商品中心保留分页。加载不完整时可重试。

## Capabilities

### Modified Capabilities

- `storefront-customization`：补充 Atelier 首页商品完整展示要求。

## Impact

仅影响用户端商品列表加载及 Atelier 首页展示，复用原接口与可售性判断。

## Why
后台按分类浏览反复扫描上游，导入后退回首页。不同站点的分页上限和速率限制使重复等待更明显。

## What Changes
- 逐页自动展示、搜索并短期复用目录，保留导入后的浏览状态。
- 适配分页上限和限流，区分完整目录和部分数据，预加载让出交易额度。

## Capabilities
### New Capabilities
- `upstream-import-catalog`：上游目录预览、恢复和导入一致性。

### Modified Capabilities
无。

## Impact
后台商品映射页面、映射查询与分类导入、上游请求节流。沿用现有路由和权限，无数据库变更。

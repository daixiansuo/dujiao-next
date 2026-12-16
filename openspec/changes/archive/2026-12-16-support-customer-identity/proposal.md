## Why
客服群只有 Telegram 数字 ID，客服要到后台手工查找关联账号，常规身份解析还可能改写用户资料。

## What Changes
- 增加签名渠道只读查询，按 Telegram 数字 ID 返回最少的商城账号信息。
- Bot 在咨询和订单摘要中显示身份，通过授权回调查看脱敏详情，保持引用回复。

## Capabilities
### New Capabilities
- `support-customer-identity`：客服识别咨询人及其关联的商城账号。

### Modified Capabilities
无。

## Impact
主站渠道接口、身份服务和独立 Telegram Bot。无需数据库迁移，不改变已有解析、注册或绑定行为。

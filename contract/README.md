# 契约黄金消息样本

Go 后端与 Python worker 之间的线缆消息（Unix socket，4 字节大端长度前缀 JSON 帧）的**单一事实来源**。

双端各自的一致性测试读取同一份样本：

- Go：`internal/worker/contract_test.go`
- Python：`python-worker/tests/test_contract.py`

## 变更纪律

任何一端修改消息定义（`internal/worker/messages.go` 或 `python-worker/main.py` 的编码逻辑），**必须同步更新本目录样本**，否则对方的一致性测试会红。新增字段优先向后兼容（只加不改名）；`seq/symbol/ts/o/h/l/c/v/account` 短键名是冻结契约，不得改名。

## 样本清单

| 文件 | 方向 | 内容 |
| --- | --- | --- |
| `bar_msg_full.json` | Go → Python | 含两个持仓（含碎股数量）的完整 bar 消息 |
| `bar_msg_empty_positions.json` | Go → Python | 空持仓必须编码为 `{}`（不得为 null） |
| `worker_response_ok.json` | Python → Go | 无订单响应 |
| `worker_response_order.json` | Python → Go | 含市价单与限价单（`limit_price`）的订单响应 |
| `worker_response_error.json` | Python → Go | 策略错误响应 |

## 锁定要点

- `ts` 为 epoch **毫秒**（UTC）；样本值 1704205800000 = 2024-01-02 14:30:00 UTC
- `condition` 取值集合：`OK` / `ORDER` / `ERROR`
- 上行响应的 `seq` 必须回显下行请求的 `seq`
- 订单字段：`symbol` / `side`(BUY/SELL) / `type`(MARKET/LIMIT) / `qty`；限价单另带 `limit_price`
- 单帧上限 16 MiB（双端各自锁定）

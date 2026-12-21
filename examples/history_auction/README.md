# 历史集合竞价过程

在仓库根目录运行，日期必填，市场取 0（深）、1（沪）或 2（京）。代码保留六位。

```sh
go run ./examples/history_auction -market 0 -code 000572 -date 20261218
go run ./examples/history_auction -market 1 -code 600877 -date 20261218
```

示例将快照数组写入标准输出，节点和条数写入标准错误。默认逐个使用 `HistoryAuctionHostAddresses()` 中的专用主站，连接失败或返回空时换站。可用 `-host 地址:端口` 指定单个节点。全部失败或为空时以非零状态退出。普通主站可能无历史记录，空结果不能证明当天没有竞价。节点来自此前按 [eltdx 主站清单](https://github.com/electkismet/eltdx/blob/main/src/eltdx/money_flow_servers.json) 验证的回补配置，留存范围以节点实际响应为准。

## 在 Go 中调用

```go
host := gotdx.HistoryAuctionHostAddresses()[0]
client := gotdx.New(gotdx.WithTCPAddress(host), gotdx.WithTCPAddressPool(), gotdx.WithPoolSize(1), gotdx.WithTimeoutSec(4))
defer client.Disconnect()
rows, err := client.StockHistoryAuction(20261218, 0, "000572", 0, 500)
```

- 依次传交易日、市场、代码、起点、条数。一次只查一页，条数为 0 时按 500 请求。需要响应条数和列表时用同参数的 `GetHistoryAuction`。批量回补可复用同一客户端。方法沿用调用者配置的主站，空响应保留为空，不会回退到当日。日期 0 会报错，当日查询仍用 `StockAuction`。
- `Time` 为时分秒，`Price` 为元，`Matched` 为虚拟匹配量，`Unmatched` 为未匹配量绝对值，数量沿用协议原值。未匹配量非零时 `Flag` 为 1 表示买侧，−1 表示卖侧。响应不回显日期，保存时应同时记录请求日期和股票代码。
- 保留原始次序、同秒记录和尾盘。复现竞价仓早盘范围时仅取 `09:15:00 <= Time < 09:26:00`。即使时间为 09:25，过程快照也不能替代历史分笔中的正式成交。

## 上游接替

本地扩展仅在 [历史请求构造](../../proto/history_auction.go) 中把交易日写入 `0x056a` 请求体的第 8 至 11 字节（`Zero1`）。其余编解码沿用上游。同步 gotdx 时若上游已支持按日期查询竞价过程，用相同节点和股票对照不同日期的价格、量、方向、顺序、空结果及当日查询。确认等价后将调用方、示例及回归测试切换至上游，移除本地日期构造和重复的客户端方法，不保留双实现。

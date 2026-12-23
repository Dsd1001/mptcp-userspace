# 2.0.0 共享隧道

一台设备只建立一个 MPX 会话（8 台 Relay 各一条线路）到隧道 Landing，再由它按名称转发到各目的地。
Relay 不需要改动。目的地地址只写在隧道 Landing 上，客户端只能发送名称。2.0 与 1.x 互不兼容。

状态：核心、命令行客户端、Landing 已完成。Desk 界面和 Provisioning 仍使用 1.x 配置，尚未接入。

## Landing 配置（schema_version 2）

    {"schema_version":2,"listen":"0.0.0.0:8849","transport_key":"<64 位十六进制>","max_sessions":16,
     "scheduler_mode":"auto","routes":[{"name":"local","tcp":"127.0.0.1:20000","udp":"127.0.0.1:20000"},
     {"name":"other","tcp":"192.0.2.10:8443"}]}

## 客户端配置（schema_version 4，经标准输入传给 `mptcp-client run`）

    {"schema_version":4,"kind":"tunnel","transport_key":"<同上>","scheduler_mode":"weighted",
     "relays":[{"host":"192.0.2.1","port":8849,"download_mbps":94}],
     "entries":[{"route":"local","listen_port":11001,"udp":true},{"route":"other","listen_port":11002}]}

## 本地模拟

8 条共享线路，每条 94 Mbps，单向延迟 8–15 ms；第二段往返 5 ms、900 Mbps、BBR。
“直连”为 1.1.8 调度、每个目的地各一个会话。小请求为 32 KB。

| 场景 | 直连 Mbps | 隧道 Mbps | 下载时小请求中位数：直连 / 隧道 |
|---|---|---|---|
| 单流 | 746 | 747 | 45 / 53 ms |
| 8 流 | 747 | 747 | 45 / 52 ms |
| 150 流 | 746 | 735–743 | 46 / 55 ms |
| 150 流分到 3 个目的地 | 746 | 737 | 104 / 56 ms |
| 空闲 | – | – | 21 / 42 ms |

空闲时多出的约 20 ms 来自第二段的建连和 TCP 慢启动，属于转发的固有代价。

复现：`TestTunnelComparison`，环境变量 `TB_BACK`、`TB_MODE`、`TB_STREAMS`、`TB_SECONDS` 等见测试源码；
目的地需实现 `D` + 8 字节大端长度、返回相应字节数的协议。

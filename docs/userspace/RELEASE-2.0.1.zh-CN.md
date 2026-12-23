# MPTCP Userspace v2.0.1

2.0.1 改善 2.0 的单线程速度和起速。配置、同步地址和 2.0.0 完全兼容。

> **只升级程序不够。** 下载方向由落地机器发送数据，所以还要在每台落地机器上把系统默认的拥塞控制改成 `bbr`，命令见下方。

## 原因

2.0 的下载会先从落地到隧道出口，再进入隧道。“落地到出口”这一段每个下载只有一条普通 TCP 连接。落地使用 `cubic` 时，偶尔丢一个包就会大幅降速，恢复也慢。多线程有很多条连接分担，所以影响小。

## 改动

- **隧道出口连接落地时使用 `bbr`**，改善上传。内核没有 `bbr` 时使用系统默认。
- **隧道连接固定使用 `cubic`**，不受系统默认影响。所以出口机器的系统默认可以放心改成 `bbr`。
- 客户端和 Provisioning 只更新了版本号，功能没有变化。

## 真实线路结果

单线程下载，经 8 台 Relay，出口和落地之间往返约 6 ms。每种情况测 3 次，每次 4 秒：

| 落地使用 | 稳定速度 | 第 1 秒平均 |
|---|---|---|
| `cubic` | 353 / 737 / 754 Mbps | 566–704 Mbps |
| `bbr` | 826 / 840 / 881 Mbps | 658–693 Mbps |

单独测出口到落地的上传，第 1 秒平均从 633–716 Mbps 提高到 845–859 Mbps，稳定速度都在 900 Mbps 左右。

稳定速度的改善明显，下载起速的改善较小。

## 升级

1. 在隧道出口替换 `mptcp-landing` 并重启，设备会断开几秒。
2. 确认出口的 `net.ipv4.tcp_allowed_congestion_control` 包含 `reno cubic bbr`。
3. 在每台落地上执行下面的命令。出口机器在完成第 1、2 步之后也可以执行：

```sh
echo tcp_bbr > /etc/modules-load.d/bbr.conf && modprobe tcp_bbr
echo 'net.ipv4.tcp_congestion_control = bbr' > /etc/sysctl.d/99-bbr.conf && sysctl -p /etc/sysctl.d/99-bbr.conf
```

只对新建的连接生效。同一台机器上如果还有 1.x 的 Landing，它的新连接也会变成 `bbr`。Relay 不用改。详见[拥塞控制说明](https://github.com/Dsd1001/mptcp-userspace/blob/v2.0.1/docs/userspace/TUNNEL-2.0.0.zh-CN.md#拥塞控制)。

## 已知限制

其余限制与 [v2.0.0](https://github.com/Dsd1001/mptcp-userspace/releases/tag/v2.0.0) 相同：2.0 与 1.x 不兼容；Windows 版没有在真实电脑上做人工测试；macOS 版使用自签名证书，未经 Apple 公证。

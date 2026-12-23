# MPTCP Desk v2.0.1

MPTCP Desk 是 MPTCP Userspace 的 macOS GUI Client，当前使用 **MPX/4 Protocol Version 4 Stable**。

```text
App Version:       2.0.1
Protocol Release:  protocol-v4.0.0
Protocol Source:   44f587fd279ed2238b070dd68114c76822353f4d
Capability Rev:    8
```

## 配置来源

填写 Provision「隧道」页的隧道同步地址和落地同步地址，或导入配置文件（`tunnel.example.json`）。一台 Mac 只建立一条隧道，
每个落地对应一个 `127.0.0.1` 端口，可以在首页单独停用。首页还能添加只属于这台 Mac 的本地落地（本地端口、目标地址、目标端口）。整体设计见 `docs/userspace/TUNNEL-2.0.0.zh-CN.md`。

同步地址、导入的配置和远程管理凭据保存在钥匙串，不写入偏好设置或日志。上次同步的配置以加密形式缓存，Provision
不可用时仍可启动。运行中每分钟检查一次更新：落地变化只影响该落地，隧道变化会重连一次。

最多 8 台 Relay。

## Scheduler

Auto / Aggregate / Protect / Weighted 是端点本地策略，不是 MPX/4 Stable Core 的 wire Scheduler ID。

Weighted 容量是 prior，不是固定百分比分流。实时 RTT、goodput、queue/outstanding、penalty 与路径健康仍会改变实际使用比例。

## v1.1.2 Queue-aware Admission / Userspace only

已彻底移除 Native/kernel MPTCP 传输、原生模式切换及修改系统 allow_aggregate 的管理员操作。旧 Native 配置必须手动转到 MPX/4 Userspace，不会自动透传或覆盖现有保存内容。

发送端对待调度 DATA 默认使用 32 MiB 的软目标，额外保护新 Stream 的首批 DATA，MPX_QUEUE_ADMISSION_MIB=0 可关闭；MPX/4 稳定协议与冻结 Keychain Broker v1 不变。

## v1.1.1 Flow Control

v1.1.1 以对端发布的 Stream/Session WINDOW 作为发送信用权威来源。历史 `txUsed` / `txGrowth` 只保留为兼容诊断账本，不再形成第二套 128 MiB send-admission。

本地 pending frame/byte、Carrier flight/budget 与 receiver memory 等资源保护仍然有效。

## 内置更新与远程管理

Sparkle 负责 App 更新通道和 EdDSA feed 验证。

远程管理默认关闭，只能本地开启并配置控制服务器。设备通过出站 HTTPS long poll 工作，因此不需要公网 IP。控制平面提供有限的产品操作，不提供远程 Shell。

## Keychain Broker

v1.1.1 继续复用冻结的 `MPTCPKeychainBroker` v1，SHA256：

```text
5df1fa0f97f976a7cae25733ce1e3e86f6dd77b7d7684dcd11a116a80dc83fc9
```

构建脚本在 App 构建前校验该值。不要在保持 v1 身份的情况下重建、重签或替换 Broker；未来如需改变 Broker，应通过新 Broker 版本和明确迁移流程完成。

## Linux 网络推荐与 Mac 的关系

当前生产拓扑推荐：

- **Landing 使用 CUBIC**；
- **Relay 使用 BBR**，优先 `fq`。

这是 Linux Landing/Relay 主机的部署建议。macOS Client 不适用 Linux `sysctl net.ipv4.tcp_congestion_control`，不要把 Relay 的 sysctl 机械复制到 Mac。

## 诊断

每个 Profile 的诊断重点包括：

- configured/effective Scheduler；
- Carrier connected/role；
- RTT / goodput；
- queue / outstanding；
- retransmit / reinjection；
- Stream/Session WINDOW；
- pending/resource 状态。

出现性能平台时，应同时检查 Relay CPU/BBR 与 Landing CPU/CUBIC，而不是只看 App 内 Scheduler。

更多信息见仓库根目录 `docs/`。

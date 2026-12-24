# 快速开始 — MPTCP Userspace v2.0.2

```text
设备 ─ 多台 Relay ─ 隧道 Landing（出口）─┬─ 出口本机服务
                                       └─ 其他落地
```

客户端、Landing、Provisioning 都要用 2.0，不能与 1.x 混用。先下载 v2.0.2 Release 并核对 SHA256。

## 1. 部署 Provisioning

`mpx-provision` 只监听本机，前面用 nginx 或 Caddy 提供 HTTPS，环境变量见 [PROVISIONING.md](../userspace/PROVISIONING.md)。登录 `/admin` 后：

1. 在「隧道」页创建隧道，填写每台 Relay 的地址和端口。
2. 在「落地」页添加落地：名称、设备本地端口、落地地址（IP 或域名加端口）。TCP 和 UDP 使用同一个地址。

隧道创建后有三个地址：隧道和落地两个给设备，出口地址只给隧道 Landing。三个都等同于密码。

## 2. 部署隧道 Landing

无参数运行 `mptcp-landing` 会进入中文菜单。也可以用配置文件安装：

```json
{"schema_version":2,"listen":"0.0.0.0:8849","provision_url":"https://config.example.com/v1/exit/<secret>","max_sessions":32,"scheduler_mode":"auto"}
```

```sh
chmod 600 landing.json
sudo ./mptcp-landing install --config ./landing.json --yes --start
sudo /usr/local/bin/mptcp-landing status
```

把这台机器的拥塞控制设为 **CUBIC**。其他落地不需要安装 `mptcp-landing`，只要允许隧道出口访问服务端口。

## 3. 配置 Relay

每台 Relay 把对外 TCP 端口原样转发到隧道 Landing 的监听端口，并使用 **BBR + `fq`**。Relay 不需要任何密钥。具体命令见 [网络调优](NETWORK-TUNING.zh-CN.md)。

## 4. 设备

- **macOS / Windows**：安装 MPTCP Desk，在设置里填写隧道同步地址和落地同步地址，然后启动。首页的“添加自定义落地”可以加只属于这台设备的落地。
- **Linux**：

```sh
./mptcp-client-linux-amd64 run-managed < managed.json
```

配置写法见 [LINUX-CLIENT.md](../userspace/LINUX-CLIENT.md)。应用连接 `127.0.0.1:<落地的本地端口>`。

## 5. 检查

1. 首页的隧道状态显示全部线路在线。
2. 每个落地都能打开。某个落地不通时，先在隧道出口上测试能否连到它的地址。
3. 不通时查看 `sudo mptcp-landing logs` 和客户端的日志页，再看 [故障排查](TROUBLESHOOTING.zh-CN.md)。

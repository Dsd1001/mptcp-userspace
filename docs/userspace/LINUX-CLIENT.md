# Linux Client — MPTCP Userspace v2.0.1

The headless Linux Client uses the same Go MPX/4 engine as MPTCP Desk. It keeps one shared tunnel and opens one local port per landing. See [TUNNEL-2.0.0.zh-CN.md](TUNNEL-2.0.0.zh-CN.md) for the whole design. It works only with a 2.0 Landing.

Published builds are static `CGO_ENABLED=0` ELF binaries:

```text
mptcp-client-linux-amd64
mptcp-client-linux-arm64
```

## Commands

```text
version
doctor
validate [route ...]
run [route ...]
validate-managed
run-managed
```

Configuration is read from stdin. Events are written to stdout as one JSON object per line.

## Managed configuration

```json
{"tunnel_url": "https://config.example.com/v1/tunnel/<secret>", "landing_url": "https://config.example.com/v1/landing/<secret>"}
```

```sh
./mptcp-client-linux-amd64 validate-managed < managed.json
./mptcp-client-linux-amd64 run-managed < managed.json
```

`run-managed` checks for changes every 60 seconds. A changed landing affects only its own local port; a changed tunnel (Relays, key, scheduler) reconnects once. When a check fails the running configuration stays in use. The Linux Client keeps no copy on disk, so it needs the server once at start and keeps retrying until it answers.

Add `"entries": ["<route>", ...]` to open only some landings.

Add `"local"` for landings of this device only. The tunnel exit connects to the address, so `127.0.0.1` means the exit itself:

```json
"local": [{"name": "nas", "listen_port": 1090, "address": "nas.example.com:8443"}]
```

`name` is optional; IPv6 needs brackets (`[2001:db8::1]:443`). A synced landing with the same port wins, and the local one reports `端口冲突`. `run` takes the same `local` list at the top level of its document.

Remote URLs require HTTPS. Loopback HTTP is accepted for development. Redirects are rejected. Both URLs must belong to the same tunnel. Treat them as passwords and keep the file at mode `0600`.

## Local configuration

`run` takes the tunnel document itself; `macos/tunnel.example.json` is an example. Each further document written to the same stdin replaces the running configuration. Closing stdin leaves the client running.

One to eight Relays are supported. Local ports listen on `127.0.0.1` only.

## systemd example

```ini
[Unit]
Description=MPTCP Userspace Client
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=/bin/sh -c 'exec /usr/local/bin/mptcp-client-linux-amd64 run-managed < /etc/mptcp-userspace/managed.json'
Restart=on-failure
RestartSec=3
LimitNOFILE=16384

[Install]
WantedBy=multi-user.target
```

Keep `/etc/mptcp-userspace/managed.json` readable only by the intended service/root account.

## Linux Client host TCP tuning

The project's **Landing=CUBIC / Relay=BBR** recommendation is specifically about Landing and Relay roles. A Linux Client may have its own network requirements; do not automatically copy the Relay sysctl profile onto every Client.

Tune the Client only after measuring it as a distinct endpoint.

# Provisioning — v2.0.0

Provisioning is the optional control plane. It hands out configuration and manages paired devices. Application traffic does **not** pass through it, and forwarding continues while it is down. The whole design is in [TUNNEL-2.0.0.zh-CN.md](TUNNEL-2.0.0.zh-CN.md).

2.0 starts from an empty data directory. It does not read 1.x data or serve 1.x clients.

## Documents

Each tunnel has three URLs. Each has its own 256-bit secret and can be rotated alone.

| URL | For | Content |
|---|---|---|
| `/v1/tunnel/[alias/]<secret>` | clients | Relays, transport key, scheduler |
| `/v1/landing/[alias/]<secret>` | clients | landing names, local ports, UDP |
| `/v1/exit/<secret>` | the tunnel Landing | transport key and the real address of every landing |

A client needs the first two, from the same tunnel; both carry the tunnel's `id`, and a client refuses a pair that does not match. Clients never receive a destination address. The alias is optional and only makes the URL readable: 1-64 lowercase letters, digits, `-` or `_`.

The two parts have separate revisions. A changed landing affects only its own local port. A changed Relay, key or scheduler reconnects the tunnel once.

Responses are an AES-GCM envelope `{"v":1,"n":"<nonce>","d":"<ciphertext>"}` whose key is derived from the secret in the URL. This limits accidental disclosure but does not replace HTTPS: anyone with the full URL can read the document.

## Running

```text
Internet HTTPS — nginx / Caddy — 127.0.0.1:8088 — mpx-provision
```

| Variable | Default |
|---|---|
| `MPX_PROVISION_LISTEN` | `127.0.0.1:8088` |
| `MPX_PROVISION_PUBLIC_BASE_URL` | taken from the request |
| `MPX_PROVISION_ADMIN_USER` | `admin` |
| `MPX_PROVISION_ADMIN_PASSWORD` | required at first start |
| `MPX_PROVISION_DATA_DIR` | `./provisioning-data` |
| `MPX_PROVISION_ADMIN_PASSWORD_FILE` | `admin-password` in the data directory |

The data directory holds `tunnels.json`, `devices.json` and, after a change in the console, `admin-password`. All are written with mode `0600` and contain secrets; back them up as such.

Reverse proxy: use HTTPS, do not log full `/v1/` paths or `Authorization` headers, and allow 35–60 seconds for upstream reads because devices use long polling.

## Device control

Optional, and enabled only on the device itself: turn on remote management, enter the HTTPS root of the server, then a pairing code that is valid for 10 minutes. The device polls outwards and needs no public address.

A paired device is assigned a tunnel and receives its two URLs automatically, also after a rotation. The console can start or stop forwarding, request a sync, a restart or a signed app update. There is no shell or arbitrary command.

Each device has its own credential; the server stores only a hash. Creating a new pairing code or deleting the device revokes it.

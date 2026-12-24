# MPTCP Userspace

MPTCP Userspace is an application-layer multipath transport for macOS and Linux. It combines multiple ordinary TCP Carrier connections into one authenticated **MPX/4 Protocol Version 4 Stable** Session, multiplexes many application Streams over those Carriers, and can retransmit or reinject reliable data when a path slows down or disappears.

Current release: **v2.0.3**
Protocol source: **MPX/4 `protocol-v4.0.0`** (`44f587fd279ed2238b070dd68114c76822353f4d`)

It is **not kernel MPTCP** and it is **not QUIC**. Relay nodes forward opaque Carrier bytes and do not need the MPX Transport Key. MPX authentication, encryption, Stream state, flow control, scheduling and reinjection are end-to-end between the Client and Landing.

[中文说明](README.zh-CN.md) · [Documentation](docs/README.md) · [Latest release](https://github.com/Dsd1001/mptcp-userspace/releases/tag/v2.0.3) · [MPX/4 specification](https://github.com/Dsd1001/MPX-4)

## Recommended production topology

```text
Application
    |
    v
MPTCP Desk (macOS / Windows) / Linux Client   one local port per landing
    |
    |  one shared tunnel, one TCP Carrier per Relay
    +--------> Relay A --+                     +--> service on the exit
    +--------> Relay B --+--> tunnel Landing --+--> landing B (IP or domain)
    +--------> Relay C --+                     +--> landing C (IP or domain)
```

For the current implementation, the recommended Linux TCP congestion-control baseline is:

- **Landing: CUBIC**
- **Relay: BBR** (prefer `fq` as the host qdisc)

This is a deployment recommendation, not an MPX/4 wire requirement. The split has proved more predictable for this architecture: Relay hosts benefit from BBR pacing and queue control on heterogeneous Carrier legs, while the convergence endpoint is kept on CUBIC so MPX/4's own multipath scheduler and flight control are not stacked on another model-based controller at Landing.

Do not blindly apply the same congestion controller to every host. See [Network tuning](docs/guides/NETWORK-TUNING.md) for verification, persistent sysctl examples and rollback guidance.

## Components

| Component | Purpose |
| --- | --- |
| **MPTCP Desk** | macOS and Windows GUI clients sharing the MPX/4 Userspace engine. Windows is userspace-only; both provide a shared tunnel with managed configuration, diagnostics, background recovery, updates and optional remote device control. |
| **Linux Client** | Headless client using the same MPX/4 engine as MPTCP Desk. |
| **Relay** | Opaque TCP forwarder between Client and Landing. It is not an MPX endpoint and does not need the Transport Key. |
| **Landing** | MPX/4 server endpoint. Terminates Carrier Sessions and, as the tunnel exit, forwards Streams to each landing. |
| **Provisioning** | Optional HTTPS configuration and remote-control service for tunnels, landings and managed devices. |

## What's new in v2.0

- **Shared tunnel**: a device keeps one Session, and the tunnel exit forwards to every landing.
- **Separate documents** for the tunnel and the landings. Landing addresses can be domain names.
- **Local landings** that exist only on one device.
- **Not compatible with 1.x**: use 2.0 clients, Landing and Provisioning together.

2.0.1 improves single-connection speed; 2.0.2 fixes the Windows installer; 2.0.3 stops uploads from stalling the tunnel. See the [v2.0.3](docs/userspace/RELEASE-2.0.3.md), [v2.0.2](docs/userspace/RELEASE-2.0.2.md), [v2.0.1](docs/userspace/RELEASE-2.0.1.md) and [v2.0.0 release notes](docs/userspace/RELEASE-2.0.0.md) and the [design (Chinese)](docs/userspace/TUNNEL-2.0.0.zh-CN.md).

## Implementation limits

- up to **8 active Carriers**;
- up to **2048 Streams**;
- **32 KiB** maximum STREAM_DATA payload;
- **16 MiB** maximum per-Stream receive window;
- **96 MiB** maximum Session window.

The Carrier ID namespace itself is not limited to eight IDs; eight is the current local active-Carrier implementation limit.

## Scheduler modes

The implementation provides four local scheduling policies:

- **Auto** — general-purpose policy that adapts to path health and load.
- **Aggregate** — favors using multiple eligible Carriers concurrently.
- **Protect** — limits unhealthy paths and keeps bounded probing for recovery.
- **Weighted** — combines configured directional capacity with live RTT, queue, delivery and penalty signals.

Scheduler mode is local endpoint policy, not an MPX/4 Stable Core negotiation value. Client and Landing can use different policies, although matching them is usually easier to operate. Weighted capacity is a prior, not a fixed traffic percentage or bandwidth guarantee.

## TCP, UDP and UoT

Application TCP uses MPX/4 Streams over authenticated TCP Carriers.

UDP uses **UoT**: datagrams travel through the same authenticated tunnel, and a landing has one address for TCP and UDP. 2.0 no longer uses the separate native UDP data plane.

## Quick start

1. Download the v2.0.3 artifacts and verify `MPTCP-Userspace-2.0.3-SHA256SUMS`.
2. Deploy Provisioning, create a tunnel with its Relays, and add landings.
3. Deploy the tunnel Landing with the exit URL and set it to **CUBIC**.
4. Point each Relay at the tunnel Landing and set it to **BBR**.
5. Enter the tunnel URL and the landing URL in MPTCP Desk or the Linux Client.
6. Start and check that the lines are online.

Detailed instructions: [Quick Start](docs/guides/QUICKSTART.md).

## Documentation

Start with:

- [Quick Start](docs/guides/QUICKSTART.md)
- [Network tuning: Landing CUBIC / Relay BBR](docs/guides/NETWORK-TUNING.md)
- [Architecture](docs/guides/ARCHITECTURE.zh-CN.md)
- [Deployment and rollback](docs/userspace/DEPLOYMENT.zh-CN.md)
- [Troubleshooting](docs/guides/TROUBLESHOOTING.zh-CN.md)
- [MPX/4 implementation profile](docs/userspace/PROTOCOL.md)
- [Scheduler modes](docs/userspace/SCHEDULER-MODES.md)
- [Linux Client](docs/userspace/LINUX-CLIENT.md)
- [Provisioning](docs/userspace/PROVISIONING.md)
- [v2.0.3 release notes](docs/userspace/RELEASE-2.0.3.md)
- [v2.0.2 release notes](docs/userspace/RELEASE-2.0.2.md)
- [v2.0.1 release notes](docs/userspace/RELEASE-2.0.1.md)
- [v2.0.0 release notes](docs/userspace/RELEASE-2.0.0.md)

Historical MPX/3 and pre-Stable documents are retained only for implementation archaeology and are clearly marked as historical in the documentation index.

## Security notes

- Treat the 64-hex-character Transport Key as a secret.
- Treat the full tunnel, landing and exit URLs as bearer credentials.
- Use HTTPS for non-loopback Provisioning.
- Do not log Transport Keys, Authorization headers or complete secret URLs.
- Landing private configuration must remain `0600`/`0400` or be delivered through the managed systemd credential path.

## Scope

MPTCP Userspace provides an application-layer multipath transport. It does not automatically tune every network hop, remove ISP congestion, or make aggregate throughput equal to the arithmetic sum of configured links. Carrier quality, RTT, loss, Relay CPU, queueing, backend capacity and Linux congestion-control choices all remain part of the end-to-end system.

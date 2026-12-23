# MPTCP Userspace v2.0.1

2.0.1 improves single-connection speed and ramp-up in 2.0. Configuration and sync URLs are fully compatible with 2.0.0.

> **Updating the software is not enough.** For downloads the landing server is the sender, so also make `bbr` the default congestion control on every landing server.

A 2.0 download travels from the landing to the tunnel exit in one ordinary TCP connection before it enters the tunnel. With `cubic` on the landing, one lost packet can slow it down sharply. Parallel downloads hide this.

## Changes

- The tunnel exit uses `bbr` for its connections to landings, which helps uploads. Without `bbr` in the kernel, the system default is used.
- Tunnel connections always use `cubic`, whatever the system default is.
- The clients and Provisioning only change their version number.

## Measured on real paths

One download through 8 Relays, about 6 ms round trip between exit and landing, three 4-second runs each:

| Landing uses | Steady speed | First-second average |
|---|---|---|
| `cubic` | 353 / 737 / 754 Mbps | 566–704 Mbps |
| `bbr` | 826 / 840 / 881 Mbps | 658–693 Mbps |

## Upgrade

1. Replace `mptcp-landing` on the tunnel exit and restart it. Devices disconnect for a few seconds.
2. Check that `net.ipv4.tcp_allowed_congestion_control` on the exit contains `reno cubic bbr`.
3. Run this on every landing, and on the exit after steps 1 and 2:

```sh
echo tcp_bbr > /etc/modules-load.d/bbr.conf && modprobe tcp_bbr
echo 'net.ipv4.tcp_congestion_control = bbr' > /etc/sysctl.d/99-bbr.conf && sysctl -p /etc/sysctl.d/99-bbr.conf
```

Only new connections are affected. A 1.x Landing on the same server also switches to `bbr`. Relays need no change. Other limitations are the same as in [v2.0.0](https://github.com/Dsd1001/mptcp-userspace/releases/tag/v2.0.0).

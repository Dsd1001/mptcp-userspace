# MPTCP Userspace v2.0.0

2.0.0 replaces one Session per landing with one shared tunnel per device. With 8 Relays and 3 landings, a device keeps 8 Carriers instead of 24. Relays need no change.

> **2.0 is not compatible with 1.x.** Replace the clients, the Landing and Provisioning together. 1.x configuration and sync URLs no longer work, and an upgraded 1.x client cannot connect until it has the new URLs. [v1.1.8](https://github.com/Dsd1001/mptcp-userspace/releases/tag/v1.1.8) stays available. Both can run on one server with different ports and data directories.

## New

- **Shared tunnel.** A device connects only to the tunnel exit, which forwards to each landing. A landing address can be an IP address or a domain name; changing it affects only that landing.
- **Separate tunnel and landing documents.** Provisioning issues three URLs per tunnel: two for devices and one for the exit. Each can be rotated alone. Devices never see the real address of a synced landing.
- **Local landings.** Add a local port, target address and target port on the device. Sync never changes them. The Linux client uses `local`.
- **One address for TCP and UDP.** UDP also travels through the tunnel.
- **New desktop interface** for macOS and Windows, with tunnel status, separate remote and local landings, and per-Relay latency and speed.
- **Forwarding continues while Provisioning is down.** The exit and the desktop clients keep the last good configuration. The Linux client stores nothing on disk and needs Provisioning when it starts.

## Removed

- 1.x single-landing Profiles, Bundles and sync endpoints.
- The separate native UDP data plane. UDP uses the tunnel.

## Known limits

- In shaped-loopback simulation with 8 paths of 94 Mbps the tunnel reached 746 Mbps with one Stream, 722 with 150 and 673–705 with 350 (1.1.8: 746, 733 and 712–721). On real paths only TCP and UDP connectivity was checked; speed was not measured again.
- An idle small request takes about 20 ms longer because of the second hop.
- Every landing depends on the tunnel exit.
- Changing Relays, scheduler or key reconnects the tunnel and drops open connections.
- The Windows build passed automated and silent-install tests, not manual testing on a real PC.
- The macOS app is self-signed and not notarized by Apple.

## Security

All three URLs are secrets. Anyone with the tunnel URL can reach any address the exit can reach, including its private network and local services. In a local landing, `127.0.0.1` means the exit itself.

## Deployment

See [Quick Start](https://github.com/Dsd1001/mptcp-userspace/blob/v2.0.0/docs/guides/QUICKSTART.md).

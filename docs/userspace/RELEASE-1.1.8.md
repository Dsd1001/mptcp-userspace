# MPTCP Userspace v1.1.8

v1.1.8 fixes Stream resets when one path becomes very slow, shortens the stall when a Relay fails, and lowers delay when several clients are busy at once. The MPX/4 Protocol Version 4 Stable wire format, configuration and keys are unchanged.

## Changes

- **Fixed Stream resets on one very slow path.** The receiver advertised a larger Session window than its real buffer budget, so a stalled path could reset a healthy download with `receive_allocated`. Both ends now respect the real budget, with a Session window of at most 96 MiB. The retransmission backoff in v1.1.7 made this easier to hit.
- **Silent Relays are avoided sooner.** After about 0.3 seconds without any answer (longer at high RTT), new DATA uses other paths and unconfirmed DATA is sent again elsewhere. The connection stays up and is used again as soon as it answers. This used to take 5 to 10 seconds.
- **Retransmissions avoid the Carrier that just timed out**, and the shortest timeout drops from 500 ms to 300 ms at low RTT.
- **Carriers that keep failing rest longer**: 2, 4, 8, then 16 seconds, unless most Carriers have trouble.
- **Shorter queues when clients share a Relay.** Landing counts the busy clients on each Relay and splits the flight floor between them.

## Shaped-loopback results

Eight 94 Mbps paths in a Linux container, with eight large downloads and a 32 KB request every 50 ms. Each case is one to a few rounds.

Longest stall of a large download when one Relay fails mid-transfer:

| Scenario | v1.1.7 | v1.1.8 |
|---|---|---|
| Relay hangs, connection stays open | 1.5–1.6 s | 0.36 s |
| Relay drops to 1 Mbps | 1.5–1.6 s, one Stream reset in 1 of 3 rounds | 0.36 s, no reset |

Four busy clients:

| Metric | Previous flight floor | v1.1.8 |
|---|---|---|
| Path RTT | 141–174 ms | 70–77 ms |
| Median 32 KB request | 330 ms | 174 ms |
| Total throughput | 745 Mbps | 745 Mbps |

150 Streams on healthy paths reached 744 Mbps. Sixty Streams over six 1 Mbps paths took about 87 seconds, as before. Both delivered every byte.

## Known limitations

- These are loopback simulations without loss or jitter. No real WAN acceptance was performed.
- With several busy clients and one Relay at 1 Mbps, a few small requests still take about one second.
- Uploads from several busy clients are not split, because clients cannot see each other.
- A single write blocked by the peer for more than 45 seconds still closes the Stream, as in earlier versions.
- The opt-in `TestWeightedReleaseHighBDP` is not used as acceptance evidence.
- The macOS App uses the stable self-signed identity and is not notarized.

## Upgrading

Either side can be upgraded first. Upgrading Landing alone brings the download fixes and the shorter shared queues. Clients send the requests, so upgrade them too for new requests to avoid a silent Relay. Provisioning only changes its version number and can be upgraded later. Restarting Landing ends existing Sessions. This release does not deploy anything. Use the v1.1.7 assets to roll back.

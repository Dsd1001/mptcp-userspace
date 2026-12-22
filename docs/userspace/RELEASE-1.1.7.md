# MPTCP Userspace v1.1.7

v1.1.7 fixes the high-concurrency regression in v1.1.6, plus Stream resets and truncation on slow paths. The MPX/4 Protocol Version 4 Stable wire format, configuration and keys are unchanged.

## Changes

- **Removed the Weighted high-fan-in fallback.** At 64 or more Streams, v1.1.6 returned to the v1.1.5 flight and cost-deferral policy, which left higher-latency paths idle and lengthened queues. The same adaptive flight policy now applies at any Stream count.
- **Fixed false 30-second resets.** A Stream was reset when a single frame had been pending for 30 seconds, and a late ACK could then close the whole Session with error 0x10. A Stream is now reset only after 30 seconds without any confirmation, and allocated reliable Transmissions are never dropped.
- **Retransmission timeouts now double per attempt**, up to 20 seconds.
- **Fixed truncation after 45 seconds of draining.** A Stream whose backend had finished was closed if its queued data needed more than 45 seconds to drain.

## Shaped-loopback results

Eight 94 Mbps paths in a Linux container. "Mixed" is 5, 10, 15, 25, 40, 50, 65 and 100 ms one-way. Values are throughput / median completion of a 32 KB request. v1.1.6 is the range of two rounds; v1.1.7 is one round of the release code.

| Scenario | v1.1.6 | v1.1.7 |
|---|---|---|
| 150 Streams, mixed | 540–542 Mbps / 207–219 ms | 731 Mbps / 75 ms |
| 350 Streams, mixed | 531–538 Mbps / 298–315 ms | 732 Mbps / 75 ms |
| 150 Streams, all 25 ms | 742 Mbps / 369–558 ms | 743 Mbps / 199 ms |
| 350 Streams, all 25 ms | 742 Mbps / 648–664 ms | 742 Mbps / 200 ms |

Five slow-path runs lasting 70–89 seconds and two runs with two Carriers cut mid-transfer all delivered every byte.

## Known limitations

- These are loopback simulations without loss or jitter. No real WAN acceptance was performed.
- A single write blocked by the peer for more than 45 seconds still closes the Stream, as in earlier versions.
- The fault-injection step of the opt-in `TestWeightedReleaseHighBDP` fails on both v1.1.6 and v1.1.7 and is not used as acceptance evidence.
- The macOS App uses the stable self-signed identity and is not notarized.

## Upgrading

Landing schedules downloads, so upgrade Landing to improve downloads and the client to improve uploads. Either side can be upgraded first. Provisioning only changes its version number and can be upgraded later. Restarting Landing ends existing Sessions. This release does not deploy anything. Use the v1.1.6 assets to roll back.

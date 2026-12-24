# MPTCP Userspace v2.0.3

2.0.3 stops uploads from stalling the tunnel and speeds up single downloads from some landings. Configuration and sync URLs do not change; it is fully compatible with 2.0.x.

> **Update both the clients and the tunnel exit.** The upload fix is in the client, the download improvements are in `mptcp-landing` on the exit.

## Uploads

All lines used to fill the uplink of the device together and then stall together, sometimes until lines were closed. The client now limits TCP uploads to **50 Mbps in total** over all lines. Downloads and UDP are not limited. There is no setting: a faster uplink is also limited to 50 Mbps, and an uplink below 50 Mbps can still be overfilled.

On a real path with an uplink of about 60 Mbps, an 8-second upload with small requests alongside:

| | 2.0.2 | 2.0.3 |
|---|---|---|
| Small request, median | 228 ms | 13 ms |
| Small request, longest | 1037 ms | 17 ms |
| Blocks sent again | 159 | 0 |
| Lines with errors | 7 of 8 | 0 of 8 |

## Downloads

- **Faster single downloads.** Data that reaches the exit in small pieces is now merged before it is sent. One affected landing went from about 500 to about 770 Mbps.
- **Shorter pauses.** When a line stops answering, its data moves to other lines earlier. In a local simulation with 200 ms stalls twice a second, the longest pause fell from 180 to 80 ms.
- **No more hang in `auto` and `protect` mode.** With every line demoted to backup, each one used to send a single block every few seconds. The best line now keeps sending. `weighted` mode was not affected.

## Upgrade

1. Replace `mptcp-landing` on the tunnel exit and restart it. Devices disconnect for a few seconds.
2. Update the macOS, Windows or Linux client.
3. Provisioning only changes its version number. Relays need no change.

Other limitations are the same as in [v2.0.0](https://github.com/Dsd1001/mptcp-userspace/releases/tag/v2.0.0).

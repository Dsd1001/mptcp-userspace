# MPTCP Userspace documentation — v2.0.3

This directory documents the current **MPTCP Userspace v2.0.3 / MPX/4 Protocol Version 4 Stable** implementation.

## Start here

1. [Quick Start](guides/QUICKSTART.md)
2. [Network tuning — Landing CUBIC / Relay BBR](guides/NETWORK-TUNING.md)
3. [Architecture](guides/ARCHITECTURE.zh-CN.md)
4. [Deployment / upgrade / rollback](userspace/DEPLOYMENT.zh-CN.md)
5. [Troubleshooting](guides/TROUBLESHOOTING.zh-CN.md)

## Components and operation

- [Linux Client](userspace/LINUX-CLIENT.md)
- [Provisioning and managed devices](userspace/PROVISIONING.md)
- [Windows MPTCP Desk](../windows/README.zh-CN.md)
- [macOS build guide](guides/BUILDING.md)
- [中文构建说明](guides/BUILDING.zh-CN.md)

## Protocol and scheduling

- [MPX/4 implementation profile](userspace/PROTOCOL.md)
- [Scheduler modes](userspace/SCHEDULER-MODES.md)
- [Flow-control model](userspace/ADAPTIVE-FLOW-CONTROL.md)
- [Delivery and release artifacts](userspace/DELIVERY.md)
- [Validation scope](userspace/VALIDATION.md)
- [Shared tunnel design (Chinese)](userspace/TUNNEL-2.0.0.zh-CN.md)
- [v2.0.3 release notes](userspace/RELEASE-2.0.3.md)
- [v2.0.2 release notes](userspace/RELEASE-2.0.2.md)
- [v2.0.1 release notes](userspace/RELEASE-2.0.1.md)
- [v2.0.0 release notes](userspace/RELEASE-2.0.0.md)

## Historical documents

The following files are retained for implementation archaeology only. They do **not** describe the current v2.0.3 behavior:

- `CREDIT-ADMISSION-0.7.1.md`
- `MPX3-CREDIT.md`
- `REV2-SHARED-CREDIT.md`
- `RELEASE-0.10.1.zh-CN.md`, `RELEASE.zh-CN.md`

When a historical document conflicts with current source or the current documents above, v2.0.3 source and current documents win.

## Production TCP baseline

For the current architecture, use **CUBIC on Landing** and **BBR on Relay** as the first production baseline. This is host tuning, not an MPX/4 protocol requirement.

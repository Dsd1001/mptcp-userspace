# MPTCP Userspace v2.0.2

2.0.2 fixes installing over an existing Windows version. Only the Windows client needs the update; the other components only change their version number.

- **"Error opening file for writing: mptcp-engine.exe".** The installer used to close the Desk but not its background engine, which kept the file locked. Choosing Ignore left the old engine in place, and the Desk then reported a failed engine check. The installer now closes both and waits until the files can be replaced.
- **No Ignore option.** If a file stays locked, the installer asks you to quit MPTCP Desk and retry.
- **The engine ends with the Desk**, even if the Desk crashes or is killed.

A PC that already shows the failed engine check only needs the 2.0.2 installer. Sync URLs and settings are kept. For the speed improvement, see [v2.0.1](https://github.com/Dsd1001/mptcp-userspace/releases/tag/v2.0.1).

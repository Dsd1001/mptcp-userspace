# Quick Start — MPTCP Userspace v2.0.1

```text
device - several Relays - tunnel Landing (exit) -+- service on the exit
                                                 +- other landings
```

Use 2.0 clients, Landing and Provisioning together; they do not work with 1.x. Download the v2.0.1 release and verify the SHA256 first.

## 1. Provisioning

Run `mpx-provision` on loopback behind an HTTPS proxy; see [PROVISIONING.md](../userspace/PROVISIONING.md). In `/admin`:

1. Create a tunnel and enter the address and port of each Relay.
2. Add landings: name, local port on the device, and address (IP or domain, with port). TCP and UDP use the same address.

The tunnel has three URLs: tunnel and landing for devices, exit for the tunnel Landing only. Treat all three as passwords.

## 2. Tunnel Landing

Run `mptcp-landing` without arguments for the (Chinese) menu, or install from a file:

```json
{"schema_version":2,"listen":"0.0.0.0:8849","provision_url":"https://config.example.com/v1/exit/<secret>","max_sessions":32,"scheduler_mode":"auto"}
```

```sh
chmod 600 landing.json
sudo ./mptcp-landing install --config ./landing.json --yes --start
sudo /usr/local/bin/mptcp-landing status
```

Set this host to **CUBIC**. Other landings do not need `mptcp-landing`; they only have to accept connections from the exit.

## 3. Relays

Each Relay forwards its public TCP port unchanged to the tunnel Landing and should use **BBR with `fq`**. Relays need no key. See [network tuning](NETWORK-TUNING.md).

## 4. Devices

- **macOS / Windows**: install MPTCP Desk, enter the tunnel URL and the landing URL in settings, and start. Local landings can be added on the home page.
- **Linux**:

```sh
./mptcp-client-linux-amd64 run-managed < managed.json
```

See [LINUX-CLIENT.md](../userspace/LINUX-CLIENT.md) for the file. Applications connect to `127.0.0.1:<local port of the landing>`.

## 5. Check

1. The home page shows every line online.
2. Each landing opens. If one does not, test its address from the exit first.
3. Otherwise read `sudo mptcp-landing logs` and the client log.

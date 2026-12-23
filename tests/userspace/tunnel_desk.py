#!/usr/bin/env python3
"""Runs the macOS Desk model against a private local Provisioning server, Landing and engine.

Everything uses temporary files and loopback ports; the installed app, the
Keychain and its preferences are not touched. Usage: tunnel_desk.py [OUTPUT_DIR]
"""
import base64, json, os, pathlib, secrets, socket, subprocess, sys, tempfile, time, urllib.request

ROOT = pathlib.Path(__file__).resolve().parents[2]
GO = os.environ.get("MPTCP_GO", "go")


def free_ports(n):
    held = [socket.socket() for _ in range(n)]
    for s in held:
        s.bind(("127.0.0.1", 0))
    ports = [s.getsockname()[1] for s in held]
    for s in held:
        s.close()
    return ports


def api(base, password, method, path, body=None):
    request = urllib.request.Request(base + path, method=method, data=None if body is None else json.dumps(body).encode(), headers={
        "Content-Type": "application/json", "Authorization": "Basic " + base64.b64encode(f"admin:{password}".encode()).decode()})
    data = urllib.request.urlopen(request, timeout=5).read()
    return json.loads(data) if data else None


if len(sys.argv) > 1 and sys.argv[1] == "move":
    state = json.loads(pathlib.Path(sys.argv[2]).read_text())
    tunnel = api(state["base"], state["password"], "GET", "/admin/api/tunnels")[0]
    landing = next(l for l in tunnel["landings"] if l["name"] == "icable")
    route = landing.pop("route")
    landing["name"] = "iCable"
    landing.setdefault("udp_address", "")
    api(state["base"], state["password"], "PUT", f"/admin/api/tunnels/{tunnel['id']}/landings/{route}", landing)
    sys.exit()

work = pathlib.Path(tempfile.mkdtemp(prefix="mptcp-tunnel-desk-"))
output = pathlib.Path(sys.argv[1] if len(sys.argv) > 1 else work / "out").resolve()
for name, folder, package in [("engine", "macos/engine", "."), ("landing", "macos/engine", "./cmd/mptcp-landing"), ("provision", "provisioning", ".")]:
    subprocess.run([GO, "build", "-o", str(work / name), package], cwd=ROOT / folder, check=True)
sparkle = ROOT / "macos/build/vendor/sparkle-2.10.0"
subprocess.run(["xcrun", "swiftc", "-swift-version", "5", "-parse-as-library", "-D", "UI_TEST", "-module-cache-path", "/tmp/mptcp-swift-cache",
                "-F", str(sparkle), "-framework", "Sparkle", "-Xlinker", "-rpath", "-Xlinker", str(sparkle),
                *[str(ROOT / "macos" / (n + ".swift")) for n in ("Lifecycle", "Profile", "RemoteControl", "UpdateController", "App")],
                str(ROOT / "tests/userspace/KeychainStub.swift"), str(ROOT / "tests/userspace/TunnelHarness.swift"),
                "-o", str(work / "mptcp-tunnel-harness")], check=True)
ports = free_ports(8)
base, password = f"http://127.0.0.1:{ports[0]}", secrets.token_hex(8)
children = []
try:
    children.append(subprocess.Popen([str(work / "provision")], stdout=open(work / "provision.log", "wb"), stderr=subprocess.STDOUT, env={
        **os.environ, "MPX_PROVISION_LISTEN": f"127.0.0.1:{ports[0]}", "MPX_PROVISION_ADMIN_PASSWORD": password, "MPX_PROVISION_DATA_DIR": str(work / "data")}))
    for attempt in range(50):
        try:
            api(base, password, "GET", "/admin/api/tunnels")
            break
        except OSError:
            time.sleep(0.1)
    # Eight loopback addresses are not available on macOS, so every carrier
    # goes through its own small forwarder port.
    forward = free_ports(8)
    children.append(subprocess.Popen([sys.executable, "-c", FORWARD := """
import asyncio, sys
target, ports = int(sys.argv[1]), [int(p) for p in sys.argv[2:]]
async def pump(r, w):
    try:
        while data := await r.read(65536):
            w.write(data); await w.drain()
    except OSError: pass
    w.close()
async def serve(r, w):
    try: a, b = await asyncio.open_connection('127.0.0.1', target)
    except OSError: return w.close()
    await asyncio.gather(pump(r, b), pump(a, w))
async def main():
    await asyncio.gather(*[(await asyncio.start_server(serve, '127.0.0.1', p)).serve_forever() for p in ports])
asyncio.run(main())
""", str(ports[1]), *map(str, forward)]))
    tunnel = api(base, password, "POST", "/admin/api/tunnels", {"name": "本地测试", "tunnel": {
        "transport_key": secrets.token_hex(32), "scheduler_mode": "weighted", "relays": [{"host": "127.0.0.1", "port": p, "download_mbps": 94} for p in forward]}})
    for i, name in enumerate(["hkbn", "hkt", "icable"]):
        tunnel = api(base, password, "POST", f"/admin/api/tunnels/{tunnel['id']}/landings", {
            "name": name, "address": "127.0.0.1:9", "udp": False, "udp_address": "", "listen_port": ports[2 + i], "enabled": True})
    config = work / "landing.json"
    config.write_text(json.dumps({"schema_version": 2, "listen": f"127.0.0.1:{ports[1]}", "provision_url": tunnel["exit_url"], "max_sessions": 8, "scheduler_mode": "auto"}))
    config.chmod(0o600)
    (work / "state").mkdir()
    children.append(subprocess.Popen([str(work / "landing"), "server", "--config", str(config), "--status-file", str(work / "status.json")],
                                     stdout=open(work / "landing.log", "wb"), stderr=subprocess.STDOUT, env={**os.environ, "STATE_DIRECTORY": str(work / "state")}))
    time.sleep(1)
    state = work / "admin.json"
    state.write_text(json.dumps({"base": base, "password": password}))
    entries = [{"route": l["route"], "name": l["name"], "listen_port": ports[5 + i]} for i, l in enumerate(tunnel["landings"])]
    imported = {"schema_version": 4, "kind": "tunnel", "name": "导入", "tunnel": tunnel["tunnel"], "landings": {"entries": entries}}
    harness_input = work / "input.json"
    harness_input.write_text(json.dumps({"tunnel_url": tunnel["tunnel_url"], "landing_url": tunnel["landing_url"], "imported": json.dumps(imported), "move": [sys.executable, __file__, "move", str(state)]}))
    result = subprocess.run([str(work / "mptcp-tunnel-harness"), str(output), str(harness_input)], timeout=120, env={**os.environ, "MPTCP_DESK_ENGINE": str(work / "engine")})
    print("output:", output)
    sys.exit(result.returncode)
finally:
    for child in children:
        child.terminate()

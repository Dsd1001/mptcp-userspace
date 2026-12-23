import AppKit
import SwiftUI
import Foundation

// Drives the Desk model against a local engine, Landing and Provisioning
// server, then renders the views. Usage:
//   TunnelHarness OUTPUT_DIR INPUT_JSON
// INPUT_JSON: {"tunnel_url", "landing_url", "imported", "move": [...]}. Uses KeychainStub, a
// private cache folder and its own preferences domain.
struct HarnessInput: Decodable { var tunnel_url: String; var landing_url: String; var imported: String; var move: [String] }

@main struct TunnelHarness {
    @MainActor static func wait(_ what: String, _ ok: () -> Bool) {
        for _ in 0..<150 {
            if ok() { return }
            RunLoop.main.run(until: Date(timeIntervalSinceNow: 0.1))
        }
        let m = Model.shared
        fatalError("\(what): \(m.status) / \(m.problem ?? "") / \(m.provisioningStatus)\n\(m.logs.joined(separator: "\n"))")
    }
    static func open(_ port: Int) -> Bool {
        let fd = socket(AF_INET, SOCK_STREAM, 0); defer { close(fd) }
        var a = sockaddr_in(); a.sin_family = sa_family_t(AF_INET); a.sin_port = in_port_t(port).bigEndian; a.sin_addr.s_addr = inet_addr("127.0.0.1")
        return withUnsafePointer(to: &a) { $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { connect(fd, $0, socklen_t(MemoryLayout<sockaddr_in>.size)) } } == 0
    }
    // The first ports may belong to an MPTCP Desk in use on this Mac.
    static func freePort() -> Int {
        let fd = socket(AF_INET, SOCK_STREAM, 0); defer { close(fd) }
        var address = sockaddr_in(); address.sin_family = sa_family_t(AF_INET); address.sin_addr.s_addr = inet_addr("127.0.0.1")
        var size = socklen_t(MemoryLayout<sockaddr_in>.size)
        withUnsafeMutablePointer(to: &address) { $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { _ = bind(fd, $0, size); _ = getsockname(fd, $0, &size) } }
        return Int(UInt16(bigEndian: address.sin_port))
    }
    // What a plain HTTP request to a local port answers.
    static func get(_ port: Int) -> String {
        let done = DispatchSemaphore(value: 0); var text = ""
        let direct = URLSessionConfiguration.ephemeral; direct.connectionProxyDictionary = [:]
        URLSession(configuration: direct).dataTask(with: URLRequest(url: URL(string: "http://127.0.0.1:\(port)/healthz")!, timeoutInterval: 5)) { data, _, error in
            text = data.map { String(decoding: $0, as: UTF8.self) } ?? "\(String(describing: error))"; done.signal()
        }.resume()
        done.wait(); return text
    }
    @MainActor static func saveLocal(_ route: String?, _ name: String, _ port: String, _ host: String, _ target: String) -> String? {
        var problem: String?, done = false
        Task { @MainActor in
            do { try await Model.shared.saveLocalLanding(route, name: name, port: port, host: host, targetPort: target) } catch { problem = error.localizedDescription }
            done = true
        }
        wait("save local") { done }
        return problem
    }
    @MainActor static func render(_ name: String, _ output: URL, adding: Bool = false, details: Bool = false, dark: Bool = false) throws {
        let host = NSHostingView(rootView: DesktopView(adding: adding, details: details))
        host.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
        let frame = NSRect(x: 0, y: 0, width: 860, height: 780)
        let window = NSWindow(contentRect: frame, styleMask: .borderless, backing: .buffered, defer: false)
        window.contentView = host; host.frame = frame; host.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date(timeIntervalSinceNow: 0.4))
        host.layoutSubtreeIfNeeded(); host.displayIfNeeded()
        guard let bitmap = host.bitmapImageRepForCachingDisplay(in: host.bounds) else { throw ProfileError("no bitmap") }
        host.cacheDisplay(in: host.bounds, to: bitmap)
        try bitmap.representation(using: .png, properties: [:])!.write(to: output.appendingPathComponent(name + ".png"))
        window.contentView = nil
    }
    @MainActor static func main() throws {
        setenv("MPTCP_DESK_SMOKE_TEST", "1", 1)
        NSApplication.shared.setActivationPolicy(.prohibited)
        let output = URL(fileURLWithPath: CommandLine.arguments[1], isDirectory: true)
        try FileManager.default.createDirectory(at: output, withIntermediateDirectories: true)
        setenv("MPTCP_DESK_CACHE_DIR", output.appendingPathComponent("cache").path, 1)
        let input = try JSONDecoder().decode(HarnessInput.self, from: Data(contentsOf: URL(fileURLWithPath: CommandLine.arguments[2])))

        for old in [#"{"schema_version":1}"#, #"{"schema_version":4,"kind":"landings"}"#, "[]"] {
            do { _ = try TunnelConfig.parse(Data(old.utf8)); fatalError("accepted \(old)") } catch is ProfileError {}
        }
        let m = Model.shared
        precondition(m.config == nil)
        m.startForwarding(); precondition(m.problem != nil && !m.busy)
        try render("empty", output)

        m.tunnelURLInput = input.tunnel_url; m.saveProvisioningURLs()
        precondition(!m.provisioned && m.problem != nil && !m.tunnelURLInput.isEmpty)
        m.tunnelURLInput = input.landing_url; m.landingURLInput = input.tunnel_url; m.saveProvisioningURLs()
        wait("swapped") { !m.provisioningSyncing }
        precondition(m.config == nil && m.problem != nil && !m.problem!.contains(input.tunnel_url))
        m.tunnelURLInput = " " + input.tunnel_url + "\n"; m.landingURLInput = input.landing_url; m.saveProvisioningURLs()
        wait("sync") { m.config != nil && !m.provisioningSyncing }
        precondition(m.tunnelURLInput.isEmpty && m.landingURLInput.isEmpty && m.config!.landings.entries.count == 3)
        let attributes = try FileManager.default.attributesOfItem(atPath: TunnelCacheStore.cacheURL().path)
        precondition((attributes[.posixPermissions] as? NSNumber)?.intValue == 0o600)
        let cache = try String(contentsOf: TunnelCacheStore.cacheURL(), encoding: .utf8)
        precondition(!cache.contains(m.config!.tunnel.transport_key))

        m.startForwarding()
        wait("listening") { m.running && m.entryStatus.count == 3 && m.paths == 8 }
        let entry = m.config!.landings.entries[1]
        precondition(open(entry.listen_port))
        m.setEntryEnabled(entry.route, false)
        wait("entry off") { m.entryStatus.count == 2 && !open(entry.listen_port) }
        m.setEntryEnabled(entry.route, true)
        wait("entry on") { m.entryStatus.count == 3 && open(entry.listen_port) }

        let before = m.config!.landings.revision
        let move = Process(); move.executableURL = URL(fileURLWithPath: input.move[0]); move.arguments = Array(input.move.dropFirst())
        try move.run(); move.waitUntilExit(); precondition(move.terminationStatus == 0)
        m.syncProvisioning(quiet: true)
        wait("landing change") { m.config!.landings.revision != before }
        precondition(m.running)
        let logged = m.logs.count
        m.syncProvisioning(quiet: true); wait("quiet") { !m.provisioningSyncing }
        precondition(m.logs.count == logged)
        wait("stats") { m.tcpPaths.count == 8 && m.resources != nil }

        let web = String(URL(string: input.tunnel_url)!.port!), port1 = freePort(), taken = m.config!.landings.entries[0].listen_port
        for (port, host, target) in [("80", "127.0.0.1", web), ("\(taken)", "127.0.0.1", web), ("\(port1)", "nas", "80"), ("\(port1)", "", "80"), ("\(port1)", "192.0.2.1", "0")] {
            precondition(saveLocal(nil, "bad", port, host, target) != nil && m.localLandings.isEmpty)
        }
        precondition(saveLocal(nil, "家里 NAS", " \(port1) ", "127.0.0.1", web) == nil)
        wait("local landing") { m.entryStatus.count == 4 && open(port1) }
        let answer = get(port1); precondition(answer.hasPrefix("ok"), answer)
        let mine = m.localLandings[0]
        precondition(mine.target! == ("127.0.0.1", web) && !m.portConflict(mine))
        m.setEntryEnabled(mine.route, false); wait("local off") { !open(port1) }
        m.setEntryEnabled(mine.route, true); wait("local on") { open(port1) }
        // A remote landing that takes the same port wins.
        precondition(m.config!.landings.entries.count == 3)
        let kept = m.config!
        m.config!.landings.entries[2].listen_port = port1; m.setEntryEnabled("none", true)
        wait("conflict") { m.entryStatus[mine.route]?.last_error == "端口冲突" }
        precondition(m.portConflict(mine))
        try render("conflict", output)
        m.config = kept; m.setEntryEnabled("none", true); wait("conflict solved") { (m.entryStatus[mine.route]?.last_error ?? "").isEmpty && open(port1) }
        precondition(saveLocal(mine.route, "", "\(port1)", "::1", "443") == nil && m.localLandings.count == 1 && m.localLandings[0].label == "[::1]:443")
        precondition(m.localLandings[0].target! == ("::1", "443"))
        precondition(saveLocal(mine.route, "家里 NAS", "\(port1)", "nas.example.com", "8443") == nil)

        wait("rates") { !m.pathRates.isEmpty && m.lineLimit(8) == 11_750_000 }
        m.receive(try JSONDecoder().decode(EngineEvent.self, from: Data(#"{"kind":"stats","received":0,"sent":0}"#.utf8)))
        usleep(1_000_000)
        m.receive(try JSONDecoder().decode(EngineEvent.self, from: Data(#"{"kind":"stats","received":50000000,"sent":0}"#.utf8)))
        precondition(m.rate.down > 30_000_000 && m.rate.down <= 50_000_000 && m.rate.up == 0)
        m.receive(try JSONDecoder().decode(EngineEvent.self, from: Data(#"{"kind":"listening"}"#.utf8)))
        precondition(m.rate == TransferRate())
        wait("stats again") { m.tcpPaths.count == 8 }
        try render("home", output)
        try render("home-adding", output, adding: true)
        try render("home-dark", output, dark: true)
        m.tab = 2; try render("lines", output, details: true)
        let line = String(decoding: try JSONSerialization.data(withJSONObject: ["kind": "stats", "paths": 7, "path_stats": (1...8).map { i in
            ["id": i, "address": "x", "connected": i != 4, "sent": 5_000_000 * i, "received": 300_000_000 + i, "rtt_ms": 12.4, "goodput_bps": 0, "outstanding_bytes": 0, "queue_bytes": 0, "errors": 0,
             "carrier_connections": i == 4 ? 3 : 1, "disconnected_at": i == 4 ? ISO8601DateFormatter().string(from: Date(timeIntervalSinceNow: -200)).replacingOccurrences(of: "Z", with: ".123456789Z") : ""] as [String: Any] }]), as: UTF8.self)
        let offline = try JSONDecoder().decode(EngineEvent.self, from: Data(line.utf8))
        m.receive(offline)
        precondition(DeskFormat.since(m.tcpPaths[3].disconnected_at) == "3 分钟前断开")
        m.pathRates = Dictionary(uniqueKeysWithValues: (1...8).map { ($0, TransferRate(down: 8_000_000 + 450_000 * Double($0), up: 120_000)) })
        try render("lines-offline", output)
        m.tab = 3; m.remoteManagementEnabled = true; try render("settings", output); m.remoteManagementEnabled = false
        m.tab = 1; try render("log", output); m.tab = 0
        m.removeLocalLanding(mine.route); precondition(m.localLandings.isEmpty)

        precondition(saveLocal(nil, "NAS", "\(port1)", "127.0.0.1", web) == nil)
        m.config = nil; m.localLandings = []; m.loadConfiguration()
        precondition(m.localLandings.count == 1)
        precondition(m.configFromCache && m.config!.landings.revision != before)

        let secret = m.config!.tunnel.transport_key
        precondition(!m.logs.contains { $0.contains(secret) || $0.contains(input.tunnel_url) || $0.contains(input.landing_url) })
        var imported: Error?, done = false
        Task { @MainActor in
            do { try await m.importTunnel(Data(input.imported.utf8)) } catch { imported = error }
            done = true
        }
        wait("import") { done }
        precondition(imported == nil && !m.provisioned)
        wait("import applied") { m.running && open(m.config!.landings.entries[0].listen_port) }

        m.remoteManagementEnabled = false
        m.applyRemoteDesiredState(RemoteDesiredState(revision: 9, desired_state: "stopped", tunnel_url: input.tunnel_url, landing_url: input.landing_url))
        precondition(!m.provisioned && m.running)

        let port = m.config!.landings.entries[0].listen_port
        m.stop(); wait("stop") { !m.running && !m.busy && !open(port) }
        m.launch("doctor"); wait("doctor") { !m.busy }
        precondition(m.problem == nil && m.status == "引擎环境检查通过")
        m.clearConfiguration(); precondition(m.config == nil && m.localLandings.count == 1)
        UserDefaults.standard.removePersistentDomain(forName: ProcessInfo.processInfo.processName)
        print("PASS: tunnel desk")
    }
}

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
    @MainActor static func render(_ name: String, _ output: URL) throws {
        let host = NSHostingView(rootView: DesktopView().environment(\.colorScheme, .light))
        let frame = NSRect(x: 0, y: 0, width: 820, height: 860)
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
        try render("overview", output)
        m.tab = 2; try render("lines", output); m.tab = 0

        m.config = nil; m.loadConfiguration()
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
        m.clearConfiguration(); precondition(m.config == nil)
        UserDefaults.standard.removePersistentDomain(forName: ProcessInfo.processInfo.processName)
        print("PASS: tunnel desk")
    }
}

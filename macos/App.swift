import SwiftUI
import Foundation
import AppKit
import Network
import ServiceManagement

final class Model: ObservableObject {
    static let shared = Model()
    @Published var config: TunnelConfig?
    @Published var configFromCache = false
    @Published var lastSync: Date?
    @Published var disabledRoutes = Set<String>()
    @Published var localLandings: [TunnelConfig.Entry] = []
    @Published var syncFailed = false
    @Published var entryStatus: [String: EntryStatus] = [:]
    @Published var provisioningURLs: ProvisioningURLs?
    @Published var tunnelURLInput = ""
    @Published var landingURLInput = ""
    @Published var provisioningSyncing = false
    @Published var provisioningStatus = "未配置"
    private var refreshTimer: Timer?
    private var engineInput: FileHandle?
    private static let disabledRoutesKey = "tunnel-disabled-routes-v1"
    private static let localLandingsKey = "tunnel-local-landings-v1"
    static let refreshInterval: TimeInterval = 60
    @Published var configuredSchedulerMode = ""
    @Published var effectiveSchedulerMode = ""
    @Published var schedulerModeSwitches: UInt64 = 0
    @Published var lastSchedulerModeReason = ""
    static func schedulerTitle(_ value: String) -> String { SchedulerPolicy(rawValue:value)?.title ?? "等待引擎回报" }
    var provisioned: Bool { provisioningURLs != nil }
    var enabledEntries: [TunnelConfig.Entry] { (config?.landings.entries ?? []).filter { !disabledRoutes.contains($0.route) } }
    @Published var tcpPaths: [PathMetric] = []
    @Published var reorderBytes = 0
    @Published var reorderPeak = 0
    @Published var pendingBytes = 0
    @Published var retransmits: UInt64 = 0
    @Published var resources: ResourceMetric?
    @Published var lifecycle: LifecycleMetric?
    @Published var windowWaits: UInt64 = 0
    @Published var rate = TransferRate()
    @Published var pathRates: [Int: TransferRate] = [:]
    private var rateSample: (at: TimeInterval, down: Double, up: Double, paths: [Int: TransferRate])?
    private var lastTransportEvent: UInt64 = 0
    @Published var running = false
    @Published var busy = false
    @Published var status = "未连接"
    @Published var problem: String?
    @Published var logs: [String] = []
    @Published var paths = 0
    @Published var connections = 0
    @Published var sent: Int64 = 0
    @Published var received: Int64 = 0
    @Published var tab = 0
    @Published var remoteManagementEnabled = false
    @Published var remoteControlServer = ""
    @Published var remotePairingCode = ""
    @Published var remoteControlStatus = "关闭"
    @Published var remoteControlConnected = false
    @Published var remoteDeviceID = ""
    @Published var remoteControlLastSeen: Date?
    var remoteControlRevision: UInt64 = 0
    var remoteRestartGeneration: UInt64 = 0
    var remoteSyncGeneration: UInt64 = 0
    var remoteUpdateGeneration: UInt64 = 0
    var remoteControlClient: RemoteControlClient?
    private var process: Process?
    private var reader: FileHandle?
    private var pending = Data()
    private var forwardingActivity: NSObjectProtocol?
    @Published var backgroundResident = false
    @Published var backgroundResidentStatus = "关闭"
    private let networkMonitor = NWPathMonitor()
    private let networkQueue = DispatchQueue(label: "org.mptcp.desktop.network-monitor")
    private var workspaceObservers: [NSObjectProtocol] = []
    private var recoveryWorkItem: DispatchWorkItem?
    private var recoveryAttempt = 0
    private var wantsForwarding = false
    private var sleeping = false
    private var quitting = false
    private var manualStopRequested = false
    private var needsRecovery = false
    private var networkAvailable = false
    private static let residentKey = "background-resident-v1"
    private static let wantsForwardingKey = "background-resident-wants-forwarding-v1"

    private func endForwardingActivity() {
        if let activity = forwardingActivity {
            ProcessInfo.processInfo.endActivity(activity)
            forwardingActivity = nil
        }
    }

    private func setWantsForwarding(_ value: Bool) {
        wantsForwarding = value
        UserDefaults.standard.set(value, forKey: Self.wantsForwardingKey)
    }
    private var shouldRecover: Bool {
        BackgroundRecoveryPolicy.shouldRecover(
            backgroundResident: backgroundResident,
            wantsForwarding: wantsForwarding,
            sleeping: sleeping,
            quitting: quitting,
            manualStopRequested: manualStopRequested
        )
    }
    func refreshLoginItemStatus() {
        switch SMAppService.mainApp.status {
        case .enabled: backgroundResidentStatus = "登录自启已启用"
        case .requiresApproval: backgroundResidentStatus = "需在系统设置允许登录项"
        case .notRegistered: backgroundResidentStatus = backgroundResident ? "登录项未注册" : "关闭"
        case .notFound: backgroundResidentStatus = "登录项不可用"
        @unknown default: backgroundResidentStatus = "登录项状态未知"
        }
    }
    func registerLoginItem() {
        do {
            if SMAppService.mainApp.status != .enabled { try SMAppService.mainApp.register() }
            refreshLoginItemStatus()
        } catch {
            backgroundResidentStatus = "登录项注册失败"
            problem = "后台常驻已开启，但登录自启注册失败：\(error.localizedDescription)"
        }
    }
    func setBackgroundResident(_ enabled: Bool) {
        backgroundResident = enabled
        UserDefaults.standard.set(enabled, forKey: Self.residentKey)
        recoveryWorkItem?.cancel(); recoveryWorkItem = nil
        if enabled {
            if running || busy { setWantsForwarding(true) }
            registerLoginItem()
            append("后台常驻已开启：登录自启、唤醒恢复和引擎异常恢复已启用")
            if wantsForwarding {
                needsRecovery = true
                requestRecovery(reason: "后台常驻恢复", immediate: true)
            }
        } else {
            needsRecovery = false
            setWantsForwarding(false)
            if remoteManagementEnabled {
                backgroundResidentStatus = "远程管理保持登录自启"
                refreshLoginItemStatus()
            } else {
                unregisterLoginItemIfUnused()
            }
            append("后台常驻已关闭；当前转发不会被强制停止，但之后不再自动恢复")
        }
    }
    func unregisterLoginItemIfUnused() {
        guard !backgroundResident && !remoteManagementEnabled else { refreshLoginItemStatus(); return }
        backgroundResidentStatus = "正在关闭登录项"
        Task { @MainActor [weak self] in
            do { try await SMAppService.mainApp.unregister() }
            catch { self?.problem = "关闭登录自启失败：\(error.localizedDescription)" }
            self?.refreshLoginItemStatus()
        }
    }
    private func startLifecycleObservers() {
        let center = NSWorkspace.shared.notificationCenter
        workspaceObservers.append(center.addObserver(forName: NSWorkspace.willSleepNotification, object: nil, queue: .main) { [weak self] _ in
            self?.handleWillSleep()
        })
        workspaceObservers.append(center.addObserver(forName: NSWorkspace.didWakeNotification, object: nil, queue: .main) { [weak self] _ in
            self?.handleDidWake()
        })
        networkMonitor.pathUpdateHandler = { [weak self] path in
            DispatchQueue.main.async {
                guard let self else { return }
                let wasAvailable = self.networkAvailable
                self.networkAvailable = path.status == .satisfied
                if self.networkAvailable && !wasAvailable && self.needsRecovery {
                    self.append("网络已恢复，准备重建转发")
                    self.requestRecovery(reason: "网络恢复", immediate: true)
                }
            }
        }
        networkMonitor.start(queue: networkQueue)
    }
    private func handleWillSleep() {
        sleeping = true
        recoveryWorkItem?.cancel(); recoveryWorkItem = nil
        if backgroundResident && wantsForwarding {
            needsRecovery = true
            append("系统即将睡眠；唤醒并恢复网络后将重建转发")
        }
    }
    private func handleDidWake() {
        sleeping = false
        guard backgroundResident && wantsForwarding else { return }
        recoveryAttempt = 0
        needsRecovery = true
        networkAvailable = false
        status = "唤醒后等待网络"
        append("系统已唤醒；将丢弃睡眠前连接并重建转发")
        requestRecovery(reason: "系统唤醒", forceRestart: true)
        DispatchQueue.main.asyncAfter(deadline: .now() + 1.0) { [weak self] in
            guard let self, self.shouldRecover else { return }
            self.networkAvailable = self.networkMonitor.currentPath.status == .satisfied
            if self.networkAvailable { self.requestRecovery(reason: "唤醒网络确认", immediate: true) }
            else { self.status = "等待网络恢复" }
        }
    }
    private func requestRecovery(reason: String, immediate: Bool = false, forceRestart: Bool = false) {
        guard shouldRecover else { return }
        guard BackgroundRecoveryPolicy.canRetry(attempt: recoveryAttempt) else {
            needsRecovery = false
            status = "需要处理"
            problem = "后台自动恢复连续失败，请检查配置、钥匙串、本地端口和网络后手动启动"
            append("后台自动恢复已达到本轮 5 次上限，已停止重试")
            return
        }
        needsRecovery = true
        if forceRestart, let child = process, child.isRunning {
            status = "正在重建转发"
            child.terminate()
            DispatchQueue.main.asyncAfter(deadline: .now() + 2) { if child.isRunning { kill(child.processIdentifier, SIGKILL) } }
            return
        }
        guard networkAvailable else { status = "等待网络恢复"; return }
        guard process == nil && !busy && !running else { return }
        recoveryWorkItem?.cancel()
        let delay = immediate ? 0.25 : BackgroundRecoveryPolicy.retryDelay(attempt: recoveryAttempt)
        let item = DispatchWorkItem { [weak self] in
            guard let self, self.shouldRecover, self.networkAvailable, self.process == nil, !self.busy, !self.running else { return }
            self.status = "后台恢复中"
            self.append("后台常驻自动启动转发 · \(reason)")
            self.startForwarding(automatic: true)
        }
        recoveryWorkItem = item
        DispatchQueue.main.asyncAfter(deadline: .now() + delay, execute: item)
    }

    init() {
        if ProcessInfo.processInfo.environment["MPTCP_DESK_SMOKE_TEST"] == "1" { return }
        loadConfiguration()
        backgroundResident = UserDefaults.standard.bool(forKey: Self.residentKey)
        wantsForwarding = UserDefaults.standard.bool(forKey: Self.wantsForwardingKey)
        if !backgroundResident { wantsForwarding = false }
        startLifecycleObservers()
        startRefreshing()
        if backgroundResident {
            registerLoginItem()
            if wantsForwarding {
                needsRecovery = true
                status = "等待网络恢复"
            }
        } else {
            refreshLoginItemStatus()
        }
        initializeRemoteManagement()
    }
    func loadConfiguration() {
        localLandings = UserDefaults.standard.data(forKey: Self.localLandingsKey).flatMap { try? JSONDecoder().decode([TunnelConfig.Entry].self, from: $0) } ?? []
        disabledRoutes = Set(UserDefaults.standard.stringArray(forKey: Self.disabledRoutesKey) ?? [])
        do {
            provisioningURLs = try ProvisioningURLStore.load()
            if let provisioningURLs {
                provisioningStatus = "等待同步"
                if let cached = try TunnelCacheStore.load(provisioningURLs) {
                    config = cached.config; lastSync = cached.fetchedAt; configFromCache = true
                    provisioningStatus = "使用上次同步的配置"
                }
            } else if let imported = try ImportedTunnelStore.load() {
                config = imported
                provisioningStatus = "来自导入的文件"
            }
        } catch { problem = error.localizedDescription }
    }

    // Stores the new configuration and hands it to a running engine. Landings
    // change without touching the tunnel; a changed tunnel reconnects once.
    private func adopt(_ next: TunnelConfig) throws {
        let changed = next != config
        config = next
        let known = Set((next.landings.entries + localLandings).map(\.route))
        if !disabledRoutes.isSubset(of: known) {
            disabledRoutes.formIntersection(known)
            UserDefaults.standard.set(disabledRoutes.sorted(), forKey: Self.disabledRoutesKey)
        }
        if changed { try pushConfiguration() }
    }

    private func pushConfiguration() throws {
        guard let engineInput, let config, process?.isRunning == true else { return }
        do { try engineInput.write(contentsOf: try config.engineInput(disabled: disabledRoutes, local: localLandings)) }
        catch { throw Message("新配置未能送达引擎，请重启转发") }
    }

    func setEntryEnabled(_ route: String, _ enabled: Bool) {
        if enabled { disabledRoutes.remove(route) } else { disabledRoutes.insert(route); entryStatus[route] = nil }
        UserDefaults.standard.set(disabledRoutes.sorted(), forKey: Self.disabledRoutesKey)
        do { try pushConfiguration() } catch { problem = error.localizedDescription }
    }

    // A landing of this Mac loses its port to a remote one that is switched on.
    func portConflict(_ entry: TunnelConfig.Entry) -> Bool {
        entry.address != nil && enabledEntries.contains { $0.listen_port == entry.listen_port }
    }

    var nextLocalPort: Int {
        let used = Set(((config?.landings.entries ?? []) + localLandings).map(\.listen_port))
        return (1081...65535).first { !used.contains($0) } ?? 1081
    }

    // What one line may carry, in bytes per second, when Provisioning says so.
    func lineLimit(_ id: Int) -> Double? {
        guard let relays = config?.tunnel.relays, relays.indices.contains(id - 1), let mbps = relays[id - 1].download_mbps, mbps > 0 else { return nil }
        return mbps * 1_000_000 / 8
    }

    @MainActor func saveLocalLanding(_ route: String?, name: String, port: String, host: String, targetPort: String) async throws {
        func trimmed(_ s: String) -> String { s.trimmingCharacters(in: .whitespacesAndNewlines) }
        guard let config else { throw Message("请先完成配置同步") }
        guard let listen = Int(trimmed(port)), (1024...65535).contains(listen) else { throw Message("本地端口需要在 1024-65535 之间") }
        guard let to = Int(trimmed(targetPort)), (1...65535).contains(to) else { throw Message("目标端口需要在 1-65535 之间") }
        if let other = (config.landings.entries + localLandings).first(where: { $0.route != route && $0.listen_port == listen }) {
            throw Message("本地端口 \(listen) 已被「\(other.label)」使用")
        }
        let target = trimmed(host).trimmingCharacters(in: CharacterSet(charactersIn: "[]"))
        guard !target.isEmpty else { throw Message("请填写目标地址") }
        let address = (target.contains(":") ? "[\(target)]" : target) + ":\(to)"
        let label = trimmed(name)
        let entry = TunnelConfig.Entry(route: route ?? "local-" + UUID().uuidString.prefix(8).lowercased(), name: label.isEmpty ? nil : label, listen_port: listen, address: address)
        var next = localLandings
        if let i = next.firstIndex(where: { $0.route == entry.route }) { next[i] = entry } else { next.append(entry) }
        try await check(config, local: next)
        try storeLocalLandings(next)
        append("本地落地「\(entry.label)」已保存")
    }

    func removeLocalLanding(_ route: String) {
        disabledRoutes.remove(route)
        UserDefaults.standard.set(disabledRoutes.sorted(), forKey: Self.disabledRoutesKey)
        do { try storeLocalLandings(localLandings.filter { $0.route != route }) } catch { problem = error.localizedDescription }
    }

    private func storeLocalLandings(_ next: [TunnelConfig.Entry]) throws {
        UserDefaults.standard.set(try JSONEncoder().encode(next), forKey: Self.localLandingsKey)
        localLandings = next
        try pushConfiguration()
    }

    // Runs the engine once to check a configuration, off the main thread.
    private func check(_ config: TunnelConfig, local: [TunnelConfig.Entry] = []) async throws {
        guard let engine = Self.engineURL else { throw Message("安装包缺少传输引擎") }
        let data = try config.engineInput(disabled: [], local: local)
        let failure: String? = try await Task.detached {
            let child = Process(), input = Pipe(), output = Pipe()
            child.executableURL = engine; child.arguments = ["validate"]
            child.standardInput = input; child.standardOutput = output; child.standardError = FileHandle.nullDevice
            _ = fcntl(input.fileHandleForWriting.fileDescriptor, F_SETNOSIGPIPE, 1)
            try child.run()
            try? input.fileHandleForWriting.write(contentsOf: data)
            try? input.fileHandleForWriting.close()
            let answer = output.fileHandleForReading.readDataToEndOfFile()
            child.waitUntilExit()
            if child.terminationStatus == 0 { return nil }
            let event = answer.split(separator: 10).last.flatMap { try? JSONDecoder().decode(EngineEvent.self, from: $0) }
            return event?.message ?? "配置检查失败"
        }.value
        if let failure { throw Message(failure) }
    }

    // An empty field keeps the stored address, so either can be replaced alone.
    func saveProvisioningURLs() {
        do {
            try setProvisioningURLs(ProvisioningURLs(
                tunnel_url: try endpoint("隧道", tunnelURLInput, stored: provisioningURLs?.tunnel_url),
                landing_url: try endpoint("落地", landingURLInput, stored: provisioningURLs?.landing_url)))
            tunnelURLInput = ""; landingURLInput = ""
            syncProvisioning()
        } catch { problem = error.localizedDescription }
    }

    private func endpoint(_ label: String, _ input: String, stored: String?) throws -> String {
        let cleaned = input.trimmingCharacters(in: .whitespacesAndNewlines)
        if cleaned.isEmpty {
            guard let stored else { throw Message("还需要填写\(label)同步地址") }
            return stored
        }
        do { return try RelayProvisioningClient.endpointURL(cleaned).absoluteString }
        catch { throw Message("\(label)同步地址：\(error.localizedDescription)") }
    }

    // The running engine keeps its configuration until the first sync succeeds.
    private func setProvisioningURLs(_ urls: ProvisioningURLs) throws {
        guard urls != provisioningURLs else { return }
        try ProvisioningURLStore.save(urls)
        provisioningURLs = urls
        provisioningStatus = "等待同步"
        problem = nil
        append("同步地址已保存")
    }

    func clearConfiguration() {
        guard !running && !busy && !provisioningSyncing else { return }
        do {
            try ProvisioningURLStore.delete()
            try ImportedTunnelStore.delete()
            try? TunnelCacheStore.delete()
            disabledRoutes.formIntersection(localLandings.map(\.route)) // the landings of this Mac stay
            UserDefaults.standard.set(disabledRoutes.sorted(), forKey: Self.disabledRoutesKey)
            provisioningURLs = nil; tunnelURLInput = ""; landingURLInput = ""; provisioningStatus = "未配置"
            config = nil; configFromCache = false; lastSync = nil; syncFailed = false; entryStatus = [:]; problem = nil
            append("配置已清除")
        } catch { problem = error.localizedDescription }
    }

    private func startRefreshing() {
        let timer = Timer(timeInterval: Self.refreshInterval, repeats: true) { [weak self] _ in
            guard let self, self.provisioned, self.running || self.busy else { return }
            self.syncProvisioning(quiet: true)
        }
        RunLoop.main.add(timer, forMode: .common)
        refreshTimer = timer
        if provisioned { syncProvisioning(quiet: true) }
    }

    // A quiet sync is the regular check: it reports only a change, and a
    // failure leaves the current configuration in use without raising an alert.
    func syncProvisioning(startAfterSync: Bool = false, automatic: Bool = false, quiet: Bool = false) {
        guard !provisioningSyncing else { return }
        guard let urls = provisioningURLs else { if !quiet { problem = "请先填写同步地址" }; return }
        provisioningSyncing = true
        if !quiet { provisioningStatus = "正在同步…"; problem = nil }
        Task { @MainActor [weak self] in
            guard let self else { return }
            do {
                let result = try await RelayProvisioningClient.fetch(urls)
                let changed = result.config != self.config
                if changed { try await self.check(result.config) }
                guard urls == self.provisioningURLs else {
                    self.provisioningSyncing = false
                    self.syncProvisioning(startAfterSync: startAfterSync, automatic: automatic, quiet: quiet)
                    return
                }
                let now = Date()
                try TunnelCacheStore.save(result.response, urls: urls, fetchedAt: now)
                self.lastSync = now; self.configFromCache = false; self.syncFailed = false
                self.provisioningStatus = "已同步"
                self.provisioningSyncing = false
                try self.adopt(result.config)
                if changed || !quiet { self.append("配置已同步 · 隧道 \(result.config.tunnel.revision ?? "") · 落地 \(result.config.landings.revision ?? "")") }
                if startAfterSync { self.launch("run", automatic: automatic) }
            } catch {
                self.provisioningSyncing = false
                if urls != self.provisioningURLs {
                    self.syncProvisioning(startAfterSync: startAfterSync, automatic: automatic, quiet: quiet)
                    return
                }
                self.syncFailed = true
                self.provisioningStatus = self.config == nil ? "同步失败" : "同步失败，继续使用现有配置"
                if !quiet {
                    self.problem = "同步失败：\(error.localizedDescription)"
                    self.append("同步失败：\(error.localizedDescription)")
                }
            }
        }
    }

    func applyRemoteAssignedURLs(tunnel: String, landing: String) throws {
        guard remoteManagementEnabled else { throw Message("远程管理未在本机启用") }
        try setProvisioningURLs(ProvisioningURLs(tunnel_url: try endpoint("隧道", tunnel, stored: nil), landing_url: try endpoint("落地", landing, stored: nil)))
        syncProvisioning()
    }

    func startForwarding(automatic: Bool = false) {
        guard !busy && !running else { return }
        if config != nil { launch("run", automatic: automatic) }
        else if provisioned { syncProvisioning(startAfterSync: true, automatic: automatic) }
        else { problem = "还没有配置，请先填写同步地址" }
    }

    struct Message: LocalizedError { var text: String; init(_ text: String) {self.text = text}; var errorDescription: String? {text} }
    func receiveSchedulerEvent(_ event: EngineEvent) {
        if let value = event.configured_scheduler_mode { configuredSchedulerMode = value }
        if let value = event.effective_scheduler_mode { effectiveSchedulerMode = value }
        if let value = event.mode_switches { schedulerModeSwitches = value }
        if let value = event.last_mode_reason { lastSchedulerModeReason = value }
    }
    func importTunnel() {
        let panel = NSOpenPanel()
        panel.allowedContentTypes = [.json]
        panel.canChooseDirectories = false
        panel.allowsMultipleSelection = false
        guard panel.runModal() == .OK, let url = panel.url else { return }
        Task { @MainActor in
            do { try await importTunnel(try Data(contentsOf: url)) }
            catch { problem = "无法导入配置：\(error.localizedDescription)" }
        }
    }
    @MainActor func importTunnel(_ data: Data) async throws {
        let next = try TunnelConfig.parse(data)
        try await check(next)
        try ImportedTunnelStore.save(next)
        try ProvisioningURLStore.delete()
        try? TunnelCacheStore.delete()
        provisioningURLs = nil; provisioningStatus = "来自导入的文件"
        configFromCache = false; lastSync = nil; syncFailed = false; problem = nil
        try adopt(next)
        append("配置文件已导入")
    }
    // Relay addresses that come from Provisioning are not shown.
    private func visible(_ message: String?) -> String {
        let text = message ?? "连接失败"
        guard provisioned else { return text }
        return text.replacingOccurrences(of: #"\d{1,3}(\.\d{1,3}){3}(:\d+)?"#, with: "线路", options: .regularExpression)
    }
    static var engineURL: URL? {
#if UI_TEST
        if let path = ProcessInfo.processInfo.environment["MPTCP_DESK_ENGINE"] { return URL(fileURLWithPath: path) }
#endif
        return Bundle.main.url(forResource: "mptcp-desktop-engine", withExtension: nil)
    }
    func append(_ line: String) {
        guard !line.isEmpty else { return }
        let stamp = DateFormatter.localizedString(from: Date(), dateStyle: .none, timeStyle: .medium)
        logs.append("\(stamp)  \(line)")
        if logs.count > 150 {logs.removeFirst(logs.count - 150)}
    }
    private func keepDiagnostic(_ line: Data) {
        guard ProcessInfo.processInfo.environment["MPTCP_DESK_SMOKE_TEST"] != "1", line.count <= 131072 else { return }
        // Only decoded engine telemetry enters this file; profile/stdin and
        // transport credentials are never written. Keep just one bounded snapshot.
        do {
            let folder = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Library/Logs/MPTCPDesk", isDirectory: true)
            try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
            let file = folder.appendingPathComponent("latest-transport.json")
            try line.write(to: file, options: .atomic)
            try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: file.path)
        } catch { /* Diagnostics must not terminate or delay forwarding. */ }
    }
    func launch(_ action: String, automatic: Bool = false) {
        guard !busy && !running else {return}
        let checking = action == "doctor", forwarding = action == "run"
        guard let engine = Self.engineURL else {problem = "安装包缺少传输引擎";return}
        do {
            var data = Data()
            if forwarding {
                guard let config else { throw Message("还没有配置，请先填写同步地址") }
                data = try config.engineInput(disabled: disabledRoutes, local: localLandings)
            }
            problem = nil; busy = true; status = checking ? "检查环境中" : "正在建立隧道"
            entryStatus = [:]
            paths = 0; connections = 0; sent = 0; received = 0
            tcpPaths = []
            reorderBytes = 0; reorderPeak = 0; pendingBytes = 0; retransmits = 0
            windowWaits = 0; resetRates()
            resources = nil; lifecycle = nil; lastTransportEvent = 0
            configuredSchedulerMode = ""; effectiveSchedulerMode = ""; schedulerModeSwitches = 0; lastSchedulerModeReason = ""
            let child = Process(); child.executableURL = engine; child.arguments = [action]
            let output = Pipe(), input = Pipe(), errors = Pipe()
            child.standardOutput = output; child.standardInput = input; child.standardError = errors
            pending = Data(); reader = output.fileHandleForReading
            output.fileHandleForReading.readabilityHandler = { [weak self] handle in
                let bytes = handle.availableData
                guard !bytes.isEmpty else {handle.readabilityHandler = nil;return}
                DispatchQueue.main.async { self?.consume(bytes, process: child) }
            }
            errors.fileHandleForReading.readabilityHandler = { handle in _ = handle.availableData }
            child.terminationHandler = { [weak self] stopped in
                DispatchQueue.main.asyncAfter(deadline: .now() + 0.15) {
                    guard let self = self, self.process === stopped else {return}
                    self.reader?.readabilityHandler = nil; self.reader = nil
                    self.process = nil; self.engineInput = nil; self.busy = false; self.running = false
                    self.endForwardingActivity()
                    self.connections = 0
                    self.entryStatus = [:]
                    let recover = forwarding && self.shouldRecover
                    if recover {
                        self.needsRecovery = true
                        self.recoveryAttempt += 1
                        self.problem = nil
                        self.status = self.networkAvailable ? "后台恢复中" : "等待网络恢复"
                        self.append("传输引擎已退出；后台常驻将自动恢复")
                        self.requestRecovery(reason: "引擎退出")
                    } else {
                        if stopped.terminationStatus != 0 && self.problem == nil && !self.manualStopRequested && !self.quitting {
                            self.problem = "传输引擎已退出，请检查日志"
                        }
                        self.status = self.problem == nil ? (checking ? "引擎环境检查通过" : "已停止") : "需要处理"
                    }
                    self.manualStopRequested = false
                }
            }
            process = child
            try child.run()
            if forwarding {
                if !automatic && backgroundResident { setWantsForwarding(true) }
                needsRecovery = false
                forwardingActivity = ProcessInfo.processInfo.beginActivity(options: .userInitiatedAllowingIdleSystemSleep, reason: "TCP / UDP forwarding")
            }
            let writer = input.fileHandleForWriting
            _ = fcntl(writer.fileDescriptor, F_SETNOSIGPIPE, 1)
            // Standard input stays open: a later document updates the engine.
            if forwarding { try writer.write(contentsOf: data); engineInput = writer } else { try writer.close() }
        } catch {
            if let child = process, child.isRunning { child.terminate() }
            endForwardingActivity()
            process = nil;engineInput = nil;busy = false;running = false;status = "启动失败";problem = error.localizedDescription
        }
    }
    private func consume(_ bytes: Data, process child: Process) {
        guard process === child else {return}
        pending.append(bytes)
        if pending.count > 131072 {pending = Data();return}
        while let end = pending.firstIndex(of: 10) {
            let line = pending.prefix(upTo: end); pending.removeSubrange(...end)
            guard let event = try? JSONDecoder().decode(EngineEvent.self, from: line) else {continue}

            receive(event)
            if event.kind == "stats" || event.kind == "transport_closed" { keepDiagnostic(Data(line)) }
        }
    }

    private func resetRates() { rateSample = nil; rate = TransferRate(); pathRates = [:] }

    private func measureRates(now: TimeInterval = ProcessInfo.processInfo.systemUptime) {
        let totals = Dictionary(tcpPaths.map { ($0.id, TransferRate(down: Double($0.received), up: Double($0.sent))) }, uniquingKeysWith: { $1 })
        let last = rateSample
        rateSample = (now, Double(received), Double(sent), totals)
        guard let last, now - last.at > 0.2 else { return }
        // Counters start again with a new Session or line.
        func per(_ new: Double, _ old: Double) -> Double { max(0, new - old) / (now - last.at) }
        rate = TransferRate(down: per(Double(received), last.down), up: per(Double(sent), last.up))
        pathRates = totals.reduce(into: [:]) { out, item in
            if let old = last.paths[item.key] { out[item.key] = TransferRate(down: per(item.value.down, old.down), up: per(item.value.up, old.up)) }
        }
    }

    func receive(_ event: EngineEvent) {
            receiveSchedulerEvent(event)
            switch event.kind {
            case "listening", "stats":
                running = true; busy = false
                recoveryAttempt = 0; needsRecovery = false
                if event.kind == "listening" || status == "隧道重连中" { problem = nil }
                paths = event.paths ?? 0; connections = event.connections ?? 0
                sent = event.sent ?? 0; received = event.received ?? 0
                tcpPaths = event.path_stats ?? []
                reorderBytes = event.reorder_bytes ?? 0; reorderPeak = event.reorder_peak ?? 0
                pendingBytes = event.pending_bytes ?? 0; retransmits = event.retransmits ?? 0
                windowWaits = event.window_waits ?? 0
                if event.kind == "listening" { resetRates() }
                measureRates()
                status = "运行中 · \(paths)/\(tcpPaths.count) 条线路"
            case "reconnecting":
                running = false; busy = true
                status = "隧道重连中"; problem = visible(event.message)
                paths = 0; tcpPaths = []; resetRates()
            case "connecting": running = false; busy = true; status = "正在建立隧道"
            case "config_rejected", "error": problem = visible(event.message)
            default: break
            }
            if let list = event.entries { entryStatus = Dictionary(list.map { ($0.route, $0) }, uniquingKeysWith: { $1 }) }
            if let current = event.resources { resources = current }
            if let current = event.lifecycle {
                lifecycle = current
                for item in current.events ?? [] where item.sequence > lastTransportEvent {
                    if ["carrier_disconnected", "carrier_dial_failed", "session_closed", "stream_admission_timeout", "scheduler_mode_changed", "scheduler_path_role"].contains(item.kind) {
                        append("\(item.at) · \(item.kind) · 路径 \(item.path ?? 0) · \(item.reason ?? "")")
                    }
                }
                lastTransportEvent = current.event_sequence
            }
            if event.kind != "stats", let text = event.message { append(visible(text)) }
    }

    func stop() {
        manualStopRequested = true
        needsRecovery = false
        recoveryWorkItem?.cancel(); recoveryWorkItem = nil
        setWantsForwarding(false)
        guard let child = process else {
            busy = false; running = false; status = "已停止"
            manualStopRequested = false
            return
        }
        status = "停止中"; busy = true
        child.terminate()
        DispatchQueue.main.asyncAfter(deadline: .now() + 2) { if child.isRunning {kill(child.processIdentifier, SIGKILL)} }
    }
    func quit() {
        quitting = true
        remoteControlClient?.stop()
        remoteControlClient = nil
        recoveryWorkItem?.cancel(); recoveryWorkItem = nil
        if !backgroundResident { setWantsForwarding(false) }
        defer { endForwardingActivity() }
        guard let child = process, child.isRunning else {return}
        child.terminate()
        for _ in 0..<20 {if !child.isRunning {return};usleep(50000)}
        kill(child.processIdentifier, SIGKILL)
    }

}

// Rates shown in the window, from two consecutive reports of one Session.
struct TransferRate: Equatable { var down = 0.0, up = 0.0 }

enum DeskFormat {
    static func size(_ bytes: Int64) -> String {
        let value = Double(bytes)
        if value < 999_500 { return "\(Int((value / 1000).rounded())) KB" }
        if value < 999_950_000 { return String(format: "%.1f MB", value / 1_000_000) }
        return String(format: "%.2f GB", value / 1_000_000_000)
    }
    static func speed(_ bytesPerSecond: Double) -> (value: String, unit: String) {
        if bytesPerSecond < 99_500 { return (String(Int((bytesPerSecond / 1000).rounded())), "KB/s") }
        return (String(format: "%.1f", bytesPerSecond / 1_000_000), "MB/s")
    }
    static func speedText(_ bytesPerSecond: Double) -> String { let s = speed(bytesPerSecond); return "\(s.value) \(s.unit)" }
    static func since(_ stamp: String?, now: Date = Date()) -> String? {
        guard let stamp, !stamp.isEmpty else { return nil }
        // The engine writes nanoseconds, which ISO8601DateFormatter refuses.
        let whole = stamp.replacingOccurrences(of: #"\.\d+"#, with: "", options: .regularExpression)
        guard let date = ISO8601DateFormatter().date(from: whole) else { return nil }
        let minutes = Int(now.timeIntervalSince(date) / 60)
        if minutes < 1 { return "刚刚断开" }
        return minutes < 60 ? "\(minutes) 分钟前断开" : "\(minutes / 60) 小时前断开"
    }
}

private struct DeskSidebarItem: View {
    let title: String
    let icon: String
    let selected: Bool
    let action: () -> Void
    var body: some View {
        Button(action: action) {
            HStack(spacing: 9) {
                Image(systemName: icon).frame(width: 17)
                Text(title)
                Spacer()
            }
            .font(.system(size: 13, weight: selected ? .semibold : .regular))
            .foregroundColor(selected ? .primary : .secondary)
            .padding(.horizontal, 10).frame(height: 32)
            .background(selected ? Color.primary.opacity(0.09) : Color.clear)
            .clipShape(RoundedRectangle(cornerRadius: 7))
            .contentShape(RoundedRectangle(cornerRadius: 7))
        }
        .buttonStyle(.plain)
        .accessibilityAddTraits(selected ? .isSelected : [])
    }
}

private struct DeskDot: View {
    var color: Color
    var size: CGFloat = 7
    var body: some View { Circle().fill(color).frame(width: size, height: size) }
}

// @State needs a macro plugin that the Command Line Tools do not have.
private final class LandingDraft: ObservableObject {
    @Published var name: String
    @Published var port: String
    @Published var host: String
    @Published var targetPort: String
    @Published var problem: String?
    @Published var saving = false
    init(_ entry: TunnelConfig.Entry?, port free: Int) {
        name = entry?.name ?? ""; port = String(entry?.listen_port ?? free)
        host = entry?.target?.host ?? ""; targetPort = entry?.target?.port ?? ""
    }
}

private final class PageState: ObservableObject {
    @Published var adding: Bool
    @Published var editing: String?
    @Published var details: Bool
    init(adding: Bool, details: Bool) { self.adding = adding; self.details = details }
}

// The form that adds or changes a landing of this Mac.
private struct LocalLandingForm: View {
    @ObservedObject var model: Model
    var editing: TunnelConfig.Entry?
    var close: () -> Void
    @StateObject private var draft: LandingDraft

    init(model: Model, editing: TunnelConfig.Entry?, close: @escaping () -> Void) {
        self.model = model; self.editing = editing; self.close = close
        _draft = StateObject(wrappedValue: LandingDraft(editing, port: model.nextLocalPort))
    }

    private func field(_ title: String, _ prompt: String, _ text: Binding<String>) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(title).font(.system(size: 12)).foregroundColor(.secondary)
            TextField(title, text: text, prompt: Text(prompt)).labelsHidden().textFieldStyle(.roundedBorder)
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(alignment: .bottom, spacing: 10) {
                field("名称（可选）", "", $draft.name).frame(minWidth: 80, maxWidth: 130)
                field("本地端口", "1084", $draft.port).frame(width: 70)
                field("目标地址", "IP 或域名", $draft.host)
                field("目标端口", "端口", $draft.targetPort).frame(width: 70)
                Button("取消", action: close)
                Button(editing == nil ? "添加" : "保存", action: save).buttonStyle(.borderedProminent)
                    .disabled(draft.saving || draft.port.isEmpty || draft.host.isEmpty || draft.targetPort.isEmpty)
            }
            .onSubmit(save)
            if let problem = draft.problem { Text(problem).font(.system(size: 12)).foregroundColor(.red) }
        }
        .padding(14).background(Color.primary.opacity(0.045)).clipShape(RoundedRectangle(cornerRadius: 9))
    }

    private func save() {
        guard !draft.saving else { return }
        draft.saving = true; draft.problem = nil
        Task { @MainActor in
            do {
                try await model.saveLocalLanding(editing?.route, name: draft.name, port: draft.port, host: draft.host, targetPort: draft.targetPort)
                close()
            } catch { draft.problem = error.localizedDescription }
            draft.saving = false
        }
    }
}

struct DesktopView: View {
    @ObservedObject var model = Model.shared
    @ObservedObject var updater = AppUpdater.shared
    @StateObject private var ui: PageState

    // Lets the UI test render the form and the details already open.
    init(adding: Bool = false, details: Bool = false) {
        _ui = StateObject(wrappedValue: PageState(adding: adding, details: details))
    }

    var body: some View {
        HStack(spacing: 0) {
            sidebar
            Divider()
            VStack(alignment: .leading, spacing: 0) {
                header.padding(.bottom, 18)
                if let problem = model.problem, !problem.isEmpty { problemBanner(problem).padding(.bottom, 16) }
                page
            }
            .padding(.horizontal, 28).padding(.top, 32)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .background(Color(nsColor: .controlBackgroundColor))
        }
        .font(.system(size: 13))
        .ignoresSafeArea()
        .frame(minWidth: 780, minHeight: 560)
    }

    private var sidebar: some View {
        VStack(spacing: 2) {
            DeskSidebarItem(title: "首页", icon: "house", selected: model.tab == 0) { model.tab = 0 }
            DeskSidebarItem(title: "线路", icon: "waveform.path.ecg", selected: model.tab == 2) { model.tab = 2 }
            DeskSidebarItem(title: "日志", icon: "doc.text", selected: model.tab == 1) { model.tab = 1 }
            DeskSidebarItem(title: "设置", icon: "slider.horizontal.3", selected: model.tab == 3) { model.tab = 3 }
            Spacer()
        }
        .padding(.horizontal, 10).padding(.top, 52)
        .frame(width: 160)
        .background(Color.primary.opacity(0.045)).background(Color(nsColor: .windowBackgroundColor))
    }

    @ViewBuilder private var header: some View {
        HStack(spacing: 10) {
            switch model.tab {
            case 0:
                DeskDot(color: model.running ? .green : model.busy ? .orange : model.problem != nil ? .red : .gray, size: 10)
                Text(model.running ? "运行中" : model.status).font(.system(size: 20, weight: .semibold)).lineLimit(1)
                Spacer()
                if model.running || model.busy {
                    Button("停止") { model.stop() }.disabled(model.status == "停止中")
                } else {
                    Button("启动") { model.startForwarding() }.buttonStyle(.borderedProminent)
                        .disabled(model.provisioningSyncing || (model.config == nil && !model.provisioned))
                }
            case 1:
                Text("日志").font(.system(size: 20, weight: .semibold))
                Spacer()
                Button("复制") { copy(model.logs.joined(separator: "\n")) }.disabled(model.logs.isEmpty)
                Button("清空") { model.logs.removeAll() }.disabled(model.logs.isEmpty)
            case 2:
                Text("线路").font(.system(size: 20, weight: .semibold))
                Spacer()
                onlineBadge
            default:
                Text("设置").font(.system(size: 20, weight: .semibold))
                Spacer()
            }
        }
        .controlSize(.large).frame(height: 30)
    }

    @ViewBuilder private var page: some View {
        if model.tab == 1 { logPage } else {
            ScrollView {
                Group {
                    switch model.tab {
                    case 0: homePage
                    case 2: linesPage
                    default: settingsPage
                    }
                }
                .frame(maxWidth: .infinity, alignment: .topLeading).padding(.bottom, 24)
            }
        }
    }

    private func problemBanner(_ text: String) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Image(systemName: "exclamationmark.triangle.fill")
            Text(text).textSelection(.enabled)
            Spacer()
            Button { model.problem = nil } label: { Image(systemName: "xmark") }.buttonStyle(.plain).accessibilityLabel("关闭提示")
        }
        .font(.system(size: 12)).foregroundColor(.red)
        .padding(.horizontal, 12).padding(.vertical, 9)
        .background(Color.red.opacity(0.08)).clipShape(RoundedRectangle(cornerRadius: 8))
    }

    private func title(_ text: String) -> some View { Text(text).font(.system(size: 14, weight: .semibold)) }

    @ViewBuilder private var onlineBadge: some View {
        let total = model.tcpPaths.count
        if total > 0 {
            HStack(spacing: 7) {
                DeskDot(color: model.paths == total ? .green : model.paths > 0 ? .orange : .red, size: 8)
                Text("\(model.paths)/\(total) 在线").fontWeight(.semibold).monospacedDigit()
            }
        } else {
            Text(model.busy ? "连接中" : "未连接").foregroundColor(.secondary)
        }
    }

    // MARK: Home

    private var homePage: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 0) {
                speed("下载", model.rate.down)
                speed("上传", model.rate.up)
            }
            Divider().padding(.vertical, 20)
            HStack { title("隧道"); Spacer(); onlineBadge }
            if !model.tcpPaths.isEmpty {
                LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: 24), count: 4), spacing: 6) {
                    ForEach(model.tcpPaths) { path in
                        HStack(spacing: 7) {
                            DeskDot(color: path.connected ? .green : .red, size: 6)
                            Text("线路 \(path.id)")
                            Spacer(minLength: 2)
                            Text(path.connected ? "\(Int(path.rtt_ms.rounded())) ms" : "离线")
                                .foregroundColor(path.connected ? .secondary : .red).monospacedDigit()
                        }
                        .font(.system(size: 12)).lineLimit(1).frame(height: 24)
                    }
                }
                .padding(.top, 6)
            }
            Divider().padding(.vertical, 20)
            remoteLandings
            if model.config != nil || !model.localLandings.isEmpty { VStack(alignment: .leading, spacing: 0) { localLandings }.padding(.top, 24) }
        }
    }

    private func speed(_ label: String, _ value: Double) -> some View {
        let shown = DeskFormat.speed(model.running ? value : 0)
        return VStack(alignment: .leading, spacing: 0) {
            Text(label).font(.system(size: 12)).foregroundColor(.secondary)
            HStack(alignment: .firstTextBaseline, spacing: 5) {
                Text(shown.value).font(.system(size: 30, weight: .semibold)).monospacedDigit()
                Text(shown.unit).foregroundColor(.secondary)
            }
        }
        .frame(width: 170, alignment: .leading)
        .accessibilityElement(children: .combine)
    }

    @ViewBuilder private var remoteLandings: some View {
        HStack {
            title("远端落地")
            Spacer()
            if model.syncFailed { Text(model.provisioningStatus).font(.system(size: 12)).foregroundColor(.orange) }
            else if let date = model.lastSync { Text("已同步 \(date.formatted(date: .omitted, time: .shortened))").font(.system(size: 12)).foregroundColor(.secondary) }
        }
        .frame(minHeight: 26)
        if let config = model.config {
            if config.landings.entries.isEmpty { empty("还没有远端落地") } else {
                landingHeader
                ForEach(config.landings.entries) { landingRow($0) }
            }
        } else if model.provisioned {
            empty(model.provisioningSyncing ? "正在同步…" : "还没有同步到配置")
        } else {
            HStack { empty("还没有配置"); Button("去设置") { model.tab = 3 }.buttonStyle(.link) }
        }
    }

    @ViewBuilder private var localLandings: some View {
        HStack {
            title("本地落地")
            Spacer()
            if !ui.adding { Button("+ 添加自定义落地") { ui.editing = nil; ui.adding = true }.buttonStyle(.link).disabled(model.config == nil) }
        }
        .frame(minHeight: 26)
        if ui.adding { LocalLandingForm(model: model, editing: nil) { ui.adding = false }.padding(.vertical, 6) }
        if model.localLandings.isEmpty {
            if !ui.adding { empty("还没有本地落地") }
        } else {
            landingHeader
            ForEach(model.localLandings) { entry in
                if ui.editing == entry.route {
                    LocalLandingForm(model: model, editing: entry) { ui.editing = nil }.padding(.vertical, 6)
                } else { landingRow(entry) }
            }
        }
    }

    private func empty(_ text: String) -> some View { Text(text).foregroundColor(.secondary).padding(.vertical, 8) }

    private func landingColumns<A: View, B: View, C: View, D: View, E: View, F: View>(_ toggle: A, _ name: B, _ port: C, _ count: D, _ used: E, _ actions: F) -> some View {
        HStack(spacing: 0) {
            toggle.frame(width: 48, alignment: .leading)
            name.frame(maxWidth: .infinity, alignment: .leading)
            port.frame(width: 86, alignment: .leading)
            count.frame(width: 66, alignment: .leading)
            used.frame(width: 92, alignment: .leading)
            actions.frame(width: 52, alignment: .trailing)
        }
        .monospacedDigit()
    }

    private var landingHeader: some View {
        VStack(spacing: 0) {
            landingColumns(Text(""), Text("名称"), Text("本地端口"), Text("连接"), Text("已用流量"), Text(""))
                .font(.system(size: 12)).foregroundColor(.secondary).frame(height: 28)
            Divider()
        }
    }

    private func landingRow(_ entry: TunnelConfig.Entry) -> some View {
        let enabled = !model.disabledRoutes.contains(entry.route)
        let live = model.running && enabled ? model.entryStatus[entry.route] : nil
        let address = "127.0.0.1:\(entry.listen_port)"
        let trouble = enabled && model.portConflict(entry) ? "端口冲突，请改用其它本地端口" : live?.last_error
        return VStack(spacing: 0) {
            landingColumns(
                Toggle("启用 \(entry.label)", isOn: Binding(get: { enabled }, set: { model.setEntryEnabled(entry.route, $0) }))
                    .labelsHidden().toggleStyle(.switch).controlSize(.mini),
                VStack(alignment: .leading, spacing: 1) {
                    Text(entry.label).fontWeight(.semibold).lineLimit(1)
                    if let target = entry.address, target != entry.label { Text(target).font(.system(size: 12)).foregroundColor(.secondary).lineLimit(1).truncationMode(.middle) }
                    if let trouble, !trouble.isEmpty { Text(trouble).font(.system(size: 12)).foregroundColor(.orange).lineLimit(1).help(trouble) }
                }.opacity(enabled ? 1 : 0.5),
                Text(String(entry.listen_port)),
                Text(live.map { String($0.connections + ($0.udp_flows ?? 0)) } ?? "—"),
                Text(live.map { DeskFormat.size($0.sent + $0.received) } ?? "—"),
                HStack(spacing: 10) {
                    Button { copy(address) } label: { Image(systemName: "doc.on.doc") }.help("复制 \(address)").accessibilityLabel("复制 \(address)")
                    if entry.address != nil {
                        Menu {
                            Button("编辑") { ui.adding = false; ui.editing = entry.route }
                            Button("删除", role: .destructive) { model.removeLocalLanding(entry.route) }
                        } label: { Image(systemName: "ellipsis") }
                            .menuStyle(.borderlessButton).menuIndicator(.hidden).fixedSize().accessibilityLabel("更多操作")
                    }
                }.buttonStyle(.borderless).foregroundColor(.secondary)
            )
            .padding(.vertical, 6).frame(minHeight: 44)
            Divider()
        }
    }

    // MARK: Lines

    private var linesPage: some View {
        VStack(alignment: .leading, spacing: 0) {
            if model.tcpPaths.isEmpty { empty("启动后显示每条线路") } else {
                lineColumns(Text("线路"), Text("延迟"), Text("下载"), Text("上传"), Text("已用流量"), Text("重连"))
                    .font(.system(size: 12)).foregroundColor(.secondary).frame(height: 28)
                Divider()
                ForEach(model.tcpPaths) { lineRow($0); Divider() }
                Button { ui.details.toggle() } label: {
                    HStack(spacing: 6) { Image(systemName: ui.details ? "chevron.down" : "chevron.right").font(.system(size: 10, weight: .semibold)).frame(width: 12); Text("详细数据") }
                        .foregroundColor(.secondary).contentShape(Rectangle())
                }
                .buttonStyle(.plain).padding(.top, 18)
                if ui.details { detailGrid.padding(.top, 8) }
            }
        }
    }

    private func lineColumns<A: View, B: View, C: View, D: View, E: View, F: View>(_ name: A, _ delay: B, _ down: C, _ up: D, _ used: E, _ again: F) -> some View {
        HStack(spacing: 0) {
            name.frame(width: 88, alignment: .leading)
            delay.frame(width: 68, alignment: .leading)
            down.frame(maxWidth: .infinity, alignment: .leading)
            up.frame(width: 86, alignment: .leading)
            used.frame(width: 86, alignment: .leading)
            again.frame(width: 36, alignment: .trailing)
        }
        .monospacedDigit()
    }

    private func lineRow(_ path: PathMetric) -> some View {
        let rate = model.pathRates[path.id] ?? TransferRate()
        return lineColumns(
            HStack(spacing: 8) { DeskDot(color: path.connected ? .green : .red); Text("线路 \(path.id)").fontWeight(.semibold) },
            Text(path.connected ? "\(Int(path.rtt_ms.rounded())) ms" : "离线").foregroundColor(path.connected ? .primary : .red),
            Group {
                if path.connected {
                    HStack(spacing: 12) {
                        Text(DeskFormat.speedText(rate.down)).frame(width: 72, alignment: .leading)
                        if let limit = model.lineLimit(path.id) {
                            GeometryReader { box in
                                ZStack(alignment: .leading) {
                                    Capsule().fill(Color.primary.opacity(0.09))
                                    Capsule().fill(Color.accentColor).frame(width: box.size.width * min(1, max(0, rate.down / limit)))
                                }
                            }
                            .frame(height: 5).padding(.trailing, 28).accessibilityHidden(true)
                        }
                    }
                } else {
                    Text((DeskFormat.since(path.disconnected_at).map { $0 + "，" } ?? "") + "正在重连").foregroundColor(.red).lineLimit(1)
                }
            },
            Text(path.connected ? DeskFormat.speedText(rate.up) : "—"),
            Text(DeskFormat.size(Int64(clamping: path.sent) + Int64(clamping: path.received))),
            Text(String((path.carrier_connections ?? 1) > 0 ? (path.carrier_connections ?? 1) - 1 : 0))
        )
        .frame(height: 46)
    }

    private var detailGrid: some View {
        let queued = model.tcpPaths.reduce(0) { $0 + $1.queue_bytes }
        let rows: [(String, String)] = [
            ("调度模式", Model.schedulerTitle(model.effectiveSchedulerMode)), ("当前连接", String(model.connections)),
            ("重传", String(model.retransmits)), ("等待确认", DeskFormat.size(Int64(model.pendingBytes))),
            ("发送队列", DeskFormat.size(Int64(queued))), ("重排缓存", DeskFormat.size(Int64(model.reorderBytes))),
            ("重排峰值", DeskFormat.size(Int64(model.reorderPeak))), ("窗口等待", String(model.windowWaits)),
        ]
        return LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: 48), count: 2), spacing: 0) {
            ForEach(rows, id: \.0) { row in
                VStack(spacing: 0) {
                    HStack { Text(row.0).foregroundColor(.secondary); Spacer(); Text(row.1).monospacedDigit() }.frame(height: 30)
                    Divider()
                }
            }
        }
    }

    // MARK: Log and settings

    private var logPage: some View {
        ScrollView {
            Text(model.logs.isEmpty ? "暂无日志" : model.logs.joined(separator: "\n"))
                .font(.system(size: 12, design: .monospaced)).foregroundColor(model.logs.isEmpty ? .secondary : .primary)
                .textSelection(.enabled).frame(maxWidth: .infinity, alignment: .topLeading).padding(.bottom, 24)
        }
    }

    private func urlField(_ title: String, _ text: Binding<String>) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(title).font(.system(size: 12)).foregroundColor(.secondary)
            SecureField(title, text: text, prompt: Text(model.provisioned ? "已保存，粘贴新地址可更换" : "粘贴完整地址")).labelsHidden().textFieldStyle(.roundedBorder)
        }
    }

    private func settingRow<Control: View>(_ label: String, note: String? = nil, @ViewBuilder _ control: () -> Control) -> some View {
        HStack(spacing: 10) {
            Text(label)
            Spacer()
            if let note { Text(note).font(.system(size: 12)).foregroundColor(.secondary).lineLimit(1) }
            control()
        }
        .frame(minHeight: 36)
    }

    private func settingToggle(_ label: String, note: String? = nil, _ value: Bool, _ set: @escaping (Bool) -> Void) -> some View {
        settingRow(label, note: note) { Toggle(label, isOn: Binding(get: { value }, set: set)).labelsHidden().toggleStyle(.switch).controlSize(.small) }
    }

    private var settingsPage: some View {
        let typed = !(model.tunnelURLInput + model.landingURLInput).trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        return VStack(alignment: .leading, spacing: 0) {
            title("配置同步").padding(.bottom, 10)
            VStack(spacing: 10) {
                urlField("隧道同步地址", $model.tunnelURLInput)
                urlField("落地同步地址", $model.landingURLInput)
            }
            HStack(spacing: 8) {
                Text(model.provisioningStatus + (model.lastSync.map { " " + $0.formatted(date: .omitted, time: .shortened) } ?? ""))
                    .foregroundColor(model.syncFailed ? .orange : .secondary).lineLimit(1)
                Spacer()
                if model.config != nil || model.provisioned { Button("清除") { model.clearConfiguration() }.disabled(model.running || model.busy) }
                Button("导入文件") { model.importTunnel() }
                if typed { Button("保存并同步") { model.saveProvisioningURLs() }.buttonStyle(.borderedProminent) }
                else { Button("立即同步") { model.syncProvisioning() }.disabled(!model.provisioned) }
            }
            .disabled(model.provisioningSyncing).padding(.top, 12)
            Divider().padding(.vertical, 16)
            settingToggle("后台常驻", note: model.backgroundResident ? model.backgroundResidentStatus : nil, model.backgroundResident) { model.setBackgroundResident($0) }
            settingToggle("远程管理", note: model.remoteManagementEnabled ? model.remoteControlStatus : nil, model.remoteManagementEnabled) { model.setRemoteManagementEnabled($0) }
            if model.remoteManagementEnabled { remoteSettings.padding(.vertical, 6) }
            Divider().padding(.vertical, 16)
            settingToggle("自动检查更新", note: updater.status, updater.automaticChecks) { updater.setAutomaticChecks($0) }
            settingRow("版本 \(Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "—")") { Button("检查更新") { updater.checkForUpdates() } }
            settingRow("运行环境诊断", note: model.status.contains("环境") ? model.status : nil) { Button("检查") { model.launch("doctor") }.disabled(model.running || model.busy) }
        }
    }

    private var remoteSettings: some View {
        VStack(spacing: 8) {
            HStack {
                TextField("控制服务器", text: $model.remoteControlServer, prompt: Text("控制服务器 HTTPS 地址")).labelsHidden().textFieldStyle(.roundedBorder)
                Button("保存") { model.saveRemoteControlServer() }
            }
            HStack {
                if model.remoteDeviceID.isEmpty {
                    TextField("配对码", text: $model.remotePairingCode, prompt: Text("一次性配对码")).labelsHidden().textFieldStyle(.roundedBorder)
                    Button("配对") { model.pairRemoteManagement() }
                } else {
                    Text("设备 \(String(model.remoteDeviceID.prefix(12)))").foregroundColor(.secondary)
                    Spacer()
                    Button("解除配对…") { model.unpairRemoteManagement() }
                }
            }
        }
    }

    private func copy(_ value: String) { let pasteboard = NSPasteboard.general; pasteboard.clearContents(); pasteboard.setString(value, forType: .string) }
}

final class AppDelegate: NSObject, NSApplicationDelegate {
    func applicationShouldTerminateAfterLastWindowClosed(_ sender:NSApplication)->Bool {false}
    func applicationWillTerminate(_ notification:Notification){Model.shared.quit()}
}

struct StatusMenu: View {
    @ObservedObject var model = Model.shared
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        Text(model.status)
        if let problem = model.problem { Text(problem) }
        if model.running {
            Text("当前连接：\(model.connections)")
        }
        Text("后台常驻：\(model.backgroundResident ? model.backgroundResidentStatus : "关闭")")
        Text("远程管理：\(model.remoteManagementEnabled ? model.remoteControlStatus : "关闭")")
        Divider()
        Button("打开主窗口") {
            openWindow(id: "main")
            NSApplication.shared.activate(ignoringOtherApps: true)
        }
        if model.running || model.busy {
            Button("停止转发") { model.stop() }.disabled(model.status == "停止中")
        } else {
            Button("启动转发") { model.startForwarding() }
        }
        Button("检查更新…") { AppUpdater.shared.checkForUpdates() }
        Divider()
        Button("退出 MPTCP Desk") { NSApplication.shared.terminate(nil) }.keyboardShortcut("q")
    }
}

#if !UI_TEST
@main struct MPTCPDesktop: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) var delegate
    var body: some Scene {
        Window("MPTCP Desk", id: "main") {DesktopView()}.windowStyle(.hiddenTitleBar).defaultSize(width: 860, height: 720).windowResizability(.contentMinSize)
            .commands {
                CommandGroup(replacing:.newItem) {}
                CommandGroup(replacing:.appInfo) {
                    Button("关于 MPTCP Desk"){NSApplication.shared.orderFrontStandardAboutPanel()}
                    Button("检查更新…"){AppUpdater.shared.checkForUpdates()}
                }
            }
        MenuBarExtra("MPTCP Desk", systemImage: "network") { StatusMenu() }
    }
}
#endif

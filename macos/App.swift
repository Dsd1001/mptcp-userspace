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
    @Published var entryStatus: [String: EntryStatus] = [:]
    @Published var provisioningURLs: ProvisioningURLs?
    @Published var tunnelURLInput = ""
    @Published var landingURLInput = ""
    @Published var provisioningSyncing = false
    @Published var provisioningStatus = "未配置"
    private var refreshTimer: Timer?
    private var engineInput: FileHandle?
    private static let disabledRoutesKey = "tunnel-disabled-routes-v1"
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
    @Published var localStreamResourceExpanded = false
    @Published var localWindowResourceExpanded = false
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
        let known = Set(next.landings.entries.map(\.route))
        if !disabledRoutes.isSubset(of: known) {
            disabledRoutes.formIntersection(known)
            UserDefaults.standard.set(disabledRoutes.sorted(), forKey: Self.disabledRoutesKey)
        }
        if changed { try pushConfiguration() }
    }

    private func pushConfiguration() throws {
        guard let engineInput, let config, process?.isRunning == true else { return }
        do { try engineInput.write(contentsOf: try config.engineInput(disabled: disabledRoutes)) }
        catch { throw Message("新配置未能送达引擎，请重启转发") }
    }

    func setEntryEnabled(_ route: String, _ enabled: Bool) {
        if enabled { disabledRoutes.remove(route) } else { disabledRoutes.insert(route); entryStatus[route] = nil }
        UserDefaults.standard.set(disabledRoutes.sorted(), forKey: Self.disabledRoutesKey)
        do { try pushConfiguration() } catch { problem = error.localizedDescription }
    }

    // Runs the engine once to check a configuration, off the main thread.
    private func check(_ config: TunnelConfig) async throws {
        guard let engine = Self.engineURL else { throw Message("安装包缺少传输引擎") }
        let data = try config.engineInput(disabled: [])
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
            UserDefaults.standard.removeObject(forKey: Self.disabledRoutesKey)
            provisioningURLs = nil; tunnelURLInput = ""; landingURLInput = ""; provisioningStatus = "未配置"
            config = nil; configFromCache = false; lastSync = nil; disabledRoutes = []; entryStatus = [:]; problem = nil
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
                self.lastSync = now; self.configFromCache = false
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
        configFromCache = false; lastSync = nil; problem = nil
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
                data = try config.engineInput(disabled: disabledRoutes)
            }
            problem = nil; busy = true; status = checking ? "检查环境中" : "正在建立隧道"
            entryStatus = [:]
            paths = 0; connections = 0; sent = 0; received = 0
            tcpPaths = []
            reorderBytes = 0; reorderPeak = 0; pendingBytes = 0; retransmits = 0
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
                status = "运行中 · \(paths)/\(tcpPaths.count) 条线路"
            case "reconnecting":
                running = false; busy = true
                status = "隧道重连中"; problem = visible(event.message)
                paths = 0; tcpPaths = []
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

private struct DeskCard<Content: View>: View {
    let content: Content
    init(@ViewBuilder content: () -> Content) { self.content = content() }
    var body: some View {
        VStack(alignment: .leading, spacing: 12) { content }
            .padding(16)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Color(nsColor: .controlBackgroundColor))
            .overlay(RoundedRectangle(cornerRadius: 16).stroke(Color.black.opacity(0.08), lineWidth: 1))
            .clipShape(RoundedRectangle(cornerRadius: 16))
    }
}

private struct DeskMetricTile: View {
    let label: String
    let value: String
    let detail: String
    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(label).font(.system(size: 11, weight: .medium)).foregroundColor(.secondary)
            Text(value).font(.system(size: 19, weight: .semibold, design: .rounded)).lineLimit(1)
            Text(detail).font(.system(size: 10)).foregroundColor(.secondary).lineLimit(1)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(12)
        .background(Color(nsColor: .controlBackgroundColor).opacity(0.8))
        .overlay(RoundedRectangle(cornerRadius: 12).stroke(Color.black.opacity(0.06), lineWidth: 1))
        .clipShape(RoundedRectangle(cornerRadius: 12))
    }
}

private struct DeskStatusPill: View {
    let running: Bool
    let text: String
    var body: some View {
        HStack(spacing: 7) {
            Circle().fill(running ? Color.green : Color.gray.opacity(0.65)).frame(width: 8, height: 8)
            Text(text).font(.system(size: 11, weight: .semibold))
        }
        .padding(.horizontal, 10).padding(.vertical, 7)
        .background((running ? Color.green : Color.gray).opacity(0.12))
        .foregroundColor(running ? .green : .secondary)
        .clipShape(Capsule())
    }
}

private struct DeskSidebarItem: View {
    let title: String
    let icon: String
    let selected: Bool
    let action: () -> Void
    var body: some View {
        Button(action: action) {
            HStack(spacing: 10) {
                Image(systemName: icon).frame(width: 17)
                Text(title)
                Spacer()
            }
            .font(.system(size: 12, weight: selected ? .semibold : .regular))
            .foregroundColor(selected ? .primary : .secondary)
            .padding(.horizontal, 10).padding(.vertical, 9)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(selected ? Color.accentColor.opacity(0.12) : Color.clear)
            .clipShape(RoundedRectangle(cornerRadius: 10))
            .contentShape(RoundedRectangle(cornerRadius: 10))
        }
        .buttonStyle(.plain)
    }
}

struct DesktopView: View {
    @ObservedObject var model = Model.shared
    @ObservedObject var updater = AppUpdater.shared

    var body: some View {
        ZStack {
            Color(nsColor: .windowBackgroundColor).ignoresSafeArea()
            HStack(spacing: 0) {
                sidebar
                Divider()
                VStack(spacing: 0) {
                    topbar
                    Divider()
                    ScrollView {
                        pageContent
                            .padding(.horizontal, 22)
                            .padding(.vertical, 20)
                    }
                }
            }
        }
        .frame(minWidth: 700, minHeight: 620)
    }

    private var sidebar: some View {
        VStack(alignment: .leading, spacing: 17) {
            HStack(spacing: 10) {
                ZStack {
                    RoundedRectangle(cornerRadius: 10).fill(LinearGradient(colors: [.indigo, .blue], startPoint: .topLeading, endPoint: .bottomTrailing))
                    Image(systemName: "point.3.connected.trianglepath.dotted").foregroundColor(.white).font(.system(size: 17, weight: .semibold))
                }.frame(width: 34, height: 34)
                VStack(alignment: .leading, spacing: 2) {
                    Text("MPTCP Desk").font(.system(size: 14, weight: .semibold))
                    Text("共享隧道").font(.system(size: 10)).foregroundColor(.secondary)
                }
            }
            Divider()
            Text("WORKSPACE").font(.system(size: 10, weight: .bold)).foregroundColor(.secondary)
            DeskSidebarItem(title: "连接概览", icon: "bolt.horizontal.circle", selected: model.tab == 0) { model.tab = 0 }
            DeskSidebarItem(title: "线路诊断", icon: "waveform.path.ecg", selected: model.tab == 2) { model.tab = 2 }
            DeskSidebarItem(title: "运行日志", icon: "doc.text.magnifyingglass", selected: model.tab == 1) { model.tab = 1 }
            DeskSidebarItem(title: "设置", icon: "slider.horizontal.3", selected: model.tab == 3) { model.tab = 3 }
            Spacer(minLength: 12)
            VStack(alignment: .leading, spacing: 8) {
                Text("CURRENT STATE").font(.system(size: 10, weight: .bold)).foregroundColor(.secondary)
                DeskStatusPill(running: model.running, text: model.status)
                Text(model.provisioningStatus)
                    .font(.system(size: 10)).foregroundColor(.secondary)
                if model.remoteManagementEnabled {
                    Label(model.remoteControlConnected ? "设备已连接" : model.remoteControlStatus, systemImage: "lock.shield")
                        .font(.system(size: 10)).foregroundColor(.secondary).lineLimit(1)
                }
            }
        }
        .padding(16)
        .frame(width: 168)
        .frame(maxHeight: .infinity, alignment: .topLeading)
        .background(Color(nsColor: .controlBackgroundColor).opacity(0.72))
    }

    private var topbar: some View {
        HStack(spacing: 12) {
            VStack(alignment: .leading, spacing: 3) {
                Text(pageTitle).font(.system(size: 19, weight: .semibold))
                Text(pageSubtitle).font(.system(size: 11)).foregroundColor(.secondary)
            }
            Spacer()
            DeskStatusPill(running: model.running, text: model.status)
            if model.running || model.busy {
                Button { model.stop() } label: { Label("停止", systemImage: "stop.fill") }
                    .buttonStyle(.bordered)
                    .tint(.red)
                    .disabled(model.status == "停止中")
            } else {
                Button { model.startForwarding() } label: { Label("启动转发", systemImage: "play.fill") }
                    .buttonStyle(.borderedProminent)
                    .tint(.indigo)
                    .disabled(model.provisioningSyncing || (model.config == nil && !model.provisioned))
            }
        }
        .padding(.horizontal, 22).padding(.vertical, 14)
    }

    private var pageTitle: String {
        switch model.tab { case 0: return "连接概览"; case 1: return "运行日志"; case 2: return "线路诊断"; default: return "设置" }
    }
    private var pageSubtitle: String {
        switch model.tab { case 0: return "落地、配置来源与当前状态"; case 1: return "引擎事件和恢复记录"; case 2: return "隧道经过的每台 Relay"; default: return "远程管理、后台常驻和更新" }
    }
    @ViewBuilder private var pageContent: some View {
        switch model.tab {
        case 0: overview
        case 1: logPage
        case 2: diagnosticsPage
        default: settingsPage
        }
    }

    private var overview: some View {
        VStack(alignment: .leading, spacing: 14) {
            if let problem = model.problem, !problem.isEmpty {
                Label(problem, systemImage: "exclamationmark.triangle.fill")
                    .font(.system(size: 11)).foregroundColor(.red)
                    .padding(12).frame(maxWidth: .infinity, alignment: .leading)
                    .background(Color.red.opacity(0.08)).clipShape(RoundedRectangle(cornerRadius: 12))
            }
            HStack(spacing: 9) {
                DeskMetricTile(label: "线路", value: model.tcpPaths.isEmpty ? "—" : "\(model.paths) / \(model.tcpPaths.count)", detail: "在线 Relay")
                DeskMetricTile(label: "连接", value: String(model.connections), detail: "当前连接")
                DeskMetricTile(label: "上传", value: Self.bytes(model.sent), detail: "累计发送")
                DeskMetricTile(label: "下载", value: Self.bytes(model.received), detail: "累计接收")
            }
            landingCard
            sourceCard
        }
    }

    private var landingCard: some View {
        DeskCard {
            VStack(alignment: .leading, spacing: 4) {
                Text("落地").font(.system(size: 15, weight: .semibold))
                Text("每个落地对应一个本地端口，把其它代理软件的上游指向它。所有落地共用同一条隧道。").font(.system(size: 11)).foregroundColor(.secondary)
            }
            let entries = model.config?.landings.entries ?? []
            if entries.isEmpty {
                Text(model.config == nil ? "同步后显示落地列表。" : "这条隧道还没有落地。").font(.system(size: 11)).foregroundColor(.secondary)
            }
            ForEach(entries) { landingRow($0) }
        }
    }

    private func landingRow(_ entry: TunnelConfig.Entry) -> some View {
        let enabled = !model.disabledRoutes.contains(entry.route)
        let live = model.running && enabled ? model.entryStatus[entry.route] : nil
        let address = "127.0.0.1:\(entry.listen_port)"
        let usage = live.map { "\($0.connections) 个连接 · ↓ \(Self.bytes($0.received)) · ↑ \(Self.bytes($0.sent))" } ?? (!enabled ? "已停用" : model.running ? "正在打开…" : "未运行")
        return HStack(spacing: 10) {
            Toggle("启用 \(entry.label)", isOn: Binding(get: { enabled }, set: { model.setEntryEnabled(entry.route, $0) })).labelsHidden().toggleStyle(.checkbox)
            VStack(alignment: .leading, spacing: 3) {
                Text(entry.label).font(.system(size: 12, weight: .semibold))
                Text("\(address) · TCP\(entry.udp == true ? " / UDP" : "") · \(usage)").font(.system(size: 10, design: .monospaced)).foregroundColor(.secondary)
                if let error = live?.last_error, !error.isEmpty { Text("最近错误：\(error)").font(.system(size: 10)).foregroundColor(.orange).lineLimit(2) }
            }
            Spacer()
            Button { copy(address) } label: { Image(systemName: "doc.on.doc") }.buttonStyle(.borderless).help("复制 \(address)")
        }
        .padding(10).background(enabled ? Color.indigo.opacity(0.07) : Color.black.opacity(0.025)).clipShape(RoundedRectangle(cornerRadius: 10))
    }

    private func urlField(_ title: String, _ text: Binding<String>) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(title).font(.system(size: 11)).foregroundColor(.secondary)
            SecureField(model.provisioned ? "已保存；粘贴新地址可更换" : "粘贴完整地址", text: text).textFieldStyle(.roundedBorder)
        }
    }

    private var sourceCard: some View {
        DeskCard {
            VStack(alignment: .leading, spacing: 4) {
                Text("配置来源").font(.system(size: 15, weight: .semibold))
                Text("填写 Provision「隧道」页的隧道同步地址和落地同步地址；没有 Provision 时可以导入配置文件。").font(.system(size: 11)).foregroundColor(.secondary)
            }
            HStack(alignment: .bottom, spacing: 8) {
                urlField("隧道同步地址", $model.tunnelURLInput)
                urlField("落地同步地址", $model.landingURLInput)
                Button("保存并同步") { model.saveProvisioningURLs() }
                    .disabled(model.provisioningSyncing || (model.tunnelURLInput + model.landingURLInput).trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
            }
            if let config = model.config {
                Text("\(config.name ?? "隧道") · \(config.tunnel.relays.count) 台 Relay · 调度 \(Model.schedulerTitle(config.tunnel.scheduler_mode ?? "auto"))").font(.system(size: 11))
            }
            HStack(spacing: 8) {
                VStack(alignment: .leading, spacing: 2) {
                    Text(model.provisioningStatus)
                    if let config = model.config, let date = model.lastSync {
                        Text("隧道版本 \(config.tunnel.revision ?? "—") · 落地版本 \(config.landings.revision ?? "—") · \(date.formatted(date: .abbreviated, time: .shortened))")
                    }
                }.font(.system(size: 10)).foregroundColor(.secondary)
                Spacer()
                if model.provisioned { Button { model.syncProvisioning() } label: { Label("同步", systemImage: "arrow.clockwise") }.disabled(model.provisioningSyncing) }
                Button { model.importTunnel() } label: { Label("导入文件", systemImage: "square.and.arrow.down") }.disabled(model.provisioningSyncing)
                if model.config != nil || model.provisioned { Button("清除") { model.clearConfiguration() }.disabled(model.running || model.busy || model.provisioningSyncing) }
            }
        }
    }

    private var diagnosticsPage: some View {
        VStack(alignment: .leading, spacing: 14) {
            schedulerSummary(configured: model.configuredSchedulerMode, effective: model.effectiveSchedulerMode, switches: model.schedulerModeSwitches, reason: model.lastSchedulerModeReason)
            pathOverview(model.tcpPaths)
            HStack(spacing: 9) {
                DeskMetricTile(label: "当前重排", value: Self.bytes(model.reorderBytes), detail: "正在等待有序数据")
                DeskMetricTile(label: "重排峰值", value: Self.bytes(model.reorderPeak), detail: "会话峰值")
                DeskMetricTile(label: "等待确认", value: Self.bytes(model.pendingBytes), detail: "发送队列")
                DeskMetricTile(label: "重传", value: String(model.retransmits), detail: "累计")
            }
            resourcePanels(model.resources, streamExpanded: $model.localStreamResourceExpanded, windowExpanded: $model.localWindowResourceExpanded)
            pathSection("线路", model.tcpPaths, hideEndpoint: model.provisioned)
        }
    }

    private func schedulerSummary(configured: String, effective: String, switches: UInt64, reason: String) -> some View {
        HStack(spacing: 8) {
            Text("配置 \(Model.schedulerTitle(configured))").font(.system(size: 11, weight: .semibold))
            Image(systemName: "arrow.right").font(.system(size: 9)).foregroundColor(.secondary)
            Text("当前 \(Model.schedulerTitle(effective))").font(.system(size: 11, weight: .semibold)).foregroundColor(.indigo)
            Text("· 切换 \(switches) 次").font(.system(size: 10)).foregroundColor(.secondary)
            Spacer()
            if !reason.isEmpty { Text(reason).font(.system(size: 10)).foregroundColor(.secondary).lineLimit(1) }
        }
        .padding(10).background(Color.indigo.opacity(0.06)).clipShape(RoundedRectangle(cornerRadius: 10))
        .accessibilityIdentifier("scheduler-status")
    }

    private func pathOverview(_ paths: [PathMetric]) -> some View {
        let online = paths.filter(\.connected).count
        let learning = paths.filter { ($0.role ?? "").lowercased() == "learning" }.count
        let degraded = paths.filter { ["probe", "backup"].contains(($0.role ?? "").lowercased()) }.count
        let rtts = paths.filter { $0.connected && $0.rtt_ms > 0 }.map(\.rtt_ms)
        let averageRTT = rtts.isEmpty ? "—" : String(format: "%.1f ms", rtts.reduce(0, +) / Double(rtts.count))
        return HStack(spacing: 9) {
            DeskMetricTile(label: "在线路径", value: "\(online) / \(paths.count)", detail: "Carrier 状态")
            DeskMetricTile(label: "Learning", value: String(learning), detail: "正在收集样本")
            DeskMetricTile(label: "保护 / 探测", value: String(degraded), detail: "Probe + Backup")
            DeskMetricTile(label: "平均 RTT", value: averageRTT, detail: "在线路径")
        }
    }

    @ViewBuilder private func resourcePanels(_ resource: ResourceMetric?, streamExpanded: Binding<Bool>, windowExpanded: Binding<Bool>) -> some View {
        VStack(spacing: 8) {
            DisclosureGroup(isExpanded: streamExpanded) {
                if let resource { VStack(alignment: .leading, spacing: 5) { Text("活跃 Stream \(resource.active_streams) · Closing \(resource.closing_streams ?? 0) · 本地连接 \(resource.local_connections ?? 0)"); Text("Opening \(resource.lifecycle_opening ?? 0) · 双向开放 \(resource.lifecycle_open_bidirectional ?? 0) · 半关闭 \(resource.lifecycle_half_closed ?? 0)").foregroundColor(.secondary); Text("空闲 DATA >30s / >1m / >5m：\(resource.data_idle_over_30s ?? 0) / \(resource.data_idle_over_1m ?? 0) / \(resource.data_idle_over_5m ?? 0)").foregroundColor(.secondary) }.font(.system(size: 10, design: .monospaced)).padding(.top, 8) } else { Text("暂无 Stream / 生命周期资源数据").font(.system(size: 10)).foregroundColor(.secondary).padding(.top, 7) }
            } label: { HStack { Label("Stream / 生命周期", systemImage: "arrow.triangle.branch"); Spacer(); Text(resource.map { "活跃 \($0.active_streams)" } ?? "等待数据").font(.system(size: 10)).foregroundColor(.secondary) } }.padding(11).background(Color.black.opacity(0.035)).clipShape(RoundedRectangle(cornerRadius: 10)).accessibilityIdentifier("stream-resource-disclosure")
            DisclosureGroup(isExpanded: windowExpanded) {
                if let resource { VStack(alignment: .leading, spacing: 5) { Text("待确认帧 \(resource.pending_frames)/\(resource.pending_frame_limit)"); Text("接收未消费 \(Self.bytes(resource.receive_credit_bytes))/\(Self.bytes(resource.receive_credit_limit_bytes)) · 实际分页 \(Self.bytes(resource.receive_allocated_bytes))/\(Self.bytes(resource.receive_allocated_limit_bytes))").foregroundColor(.secondary); Text("DATA 队列 \(resource.data_pending_frames ?? 0) · 控制队列 \(resource.control_pending_frames ?? 0) · 窗口等待 \(resource.window_blocked_writers ?? 0)").foregroundColor(.secondary); Text("待调度 \(Self.bytes(resource.ready_data_bytes ?? 0)) · 软目标 \(Self.bytes(resource.queue_admission_limit_bytes ?? 0)) · 排队等待 \(resource.queue_admission_waiters ?? 0)").foregroundColor(.secondary) }.font(.system(size: 10, design: .monospaced)).padding(.top, 8) } else { Text("暂无 Window / Credit 资源数据").font(.system(size: 10)).foregroundColor(.secondary).padding(.top, 7) }
            } label: { HStack { Label("Window / Credit", systemImage: "rectangle.split.3x1"); Spacer(); Text(resource.map { "待确认 \($0.pending_frames)" } ?? "等待数据").font(.system(size: 10)).foregroundColor(.secondary) } }.padding(11).background(Color.black.opacity(0.035)).clipShape(RoundedRectangle(cornerRadius: 10)).accessibilityIdentifier("window-resource-disclosure")
        }
    }

    private var logPage: some View {
        DeskCard {
            VStack(alignment: .leading, spacing: 12) {
                HStack { VStack(alignment: .leading, spacing: 3) { Text("引擎事件").font(.system(size: 15, weight: .semibold)); Text("保留最近的连接、认证、重连和资源事件").font(.system(size: 10)).foregroundColor(.secondary) }; Spacer(); Button { copy(model.logs.joined(separator: "\n")) } label: { Label("复制日志", systemImage: "doc.on.doc") }.buttonStyle(.bordered) }
                ScrollView { Text(model.logs.isEmpty ? "暂无日志。启动转发后，状态事件会显示在这里。" : model.logs.joined(separator: "\n")).font(.system(size: 11, design: .monospaced)).foregroundColor(model.logs.isEmpty ? .secondary : .primary).textSelection(.enabled).frame(maxWidth: .infinity, alignment: .topLeading).padding(10) }.frame(minHeight: 360, maxHeight: .infinity).background(Color.black.opacity(0.035)).clipShape(RoundedRectangle(cornerRadius: 10))
            }
        }
    }

    private var settingsPage: some View {
        VStack(alignment: .leading, spacing: 14) {
            DeskCard {
                VStack(alignment: .leading, spacing: 12) {
                    HStack { VStack(alignment: .leading, spacing: 3) { Text("远程管理").font(.system(size: 15, weight: .semibold)); Text("设备只通过 HTTPS long polling 主动连接，不提供远程 Shell").font(.system(size: 10)).foregroundColor(.secondary) }; Spacer(); Toggle("", isOn: Binding(get: { model.remoteManagementEnabled }, set: { model.setRemoteManagementEnabled($0) })).toggleStyle(.switch) }
                    Text("默认关闭；控制服务器地址和配对必须在这台 Mac 本地完成。").font(.system(size: 10)).foregroundColor(.secondary)
                    TextField("控制服务器 HTTPS 根地址", text: $model.remoteControlServer).textFieldStyle(.roundedBorder).disabled(!model.remoteManagementEnabled)
                    HStack { Button("保存服务器") { model.saveRemoteControlServer() }.disabled(!model.remoteManagementEnabled); Text(model.remoteControlStatus).font(.system(size: 10)).foregroundColor(model.remoteControlConnected ? .green : .secondary) }
                    if model.remoteDeviceID.isEmpty { HStack { TextField("一次性配对码", text: $model.remotePairingCode).textFieldStyle(.roundedBorder); Button("配对并启用") { model.pairRemoteManagement() }.buttonStyle(.borderedProminent).disabled(!model.remoteManagementEnabled) } } else { HStack { Label("设备 ID \(model.remoteDeviceID.prefix(12))…", systemImage: "checkmark.shield").font(.system(size: 10)).foregroundColor(.secondary); Spacer(); Button("解除配对…") { model.unpairRemoteManagement() }.buttonStyle(.bordered).tint(.red) } }
                }
            }
            DeskCard {
                HStack { VStack(alignment: .leading, spacing: 4) { Text("后台常驻").font(.system(size: 15, weight: .semibold)); Text("登录、唤醒、网络恢复或引擎异常后自动重建转发").font(.system(size: 10)).foregroundColor(.secondary) }; Spacer(); Toggle("", isOn: Binding(get: { model.backgroundResident }, set: { model.setBackgroundResident($0) })).toggleStyle(.switch) }
                Text(model.backgroundResidentStatus).font(.system(size: 10)).foregroundColor(.secondary).padding(.top, 8)
            }
            DeskCard {
                HStack { VStack(alignment: .leading, spacing: 4) { Text("应用更新").font(.system(size: 15, weight: .semibold)); Text("仅使用内置 EdDSA 签名更新通道").font(.system(size: 10)).foregroundColor(.secondary) }; Spacer(); Button("检查更新") { updater.checkForUpdates() }.buttonStyle(.bordered) }
                HStack { Toggle("自动检查", isOn: Binding(get: { updater.automaticChecks }, set: { updater.setAutomaticChecks($0) })).toggleStyle(.switch); Spacer(); Text(updater.status).font(.system(size: 10)).foregroundColor(.secondary) }
                Divider()
                HStack { VStack(alignment: .leading, spacing: 3) { Text("运行环境诊断").font(.system(size: 13, weight: .semibold)); Text("检查引擎、文件描述符和本地运行条件").font(.system(size: 10)).foregroundColor(.secondary) }; Spacer(); Button("检查环境") { model.launch("doctor") }.buttonStyle(.bordered).disabled(model.running || model.busy) }
            }
        }
    }

    private func pathSection(_ title: String, _ paths: [PathMetric], hideEndpoint: Bool = false) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text(title).font(.system(size: 13, weight: .semibold))
            if paths.isEmpty { Text("尚无路径数据；启动后自动更新").font(.system(size: 11)).foregroundColor(.secondary) }
            ForEach(paths) { path in
                VStack(alignment: .leading, spacing: 6) {
                    HStack {
                        Circle().fill(path.connected ? Color.green : Color.gray).frame(width: 7, height: 7)
                        Text(hideEndpoint ? "路径 \(path.id)" : "\(path.id) · \(path.address)").font(.system(size: 11, design: .monospaced))
                        if let role = path.role, !role.isEmpty {
                            Text(Self.pathRoleTitle(role)).font(.system(size: 9, weight: .bold)).foregroundColor(Self.pathRoleColor(role))
                                .padding(.horizontal, 6).padding(.vertical, 3).background(Self.pathRoleColor(role).opacity(0.11)).clipShape(Capsule())
                        }
                        Spacer()
                        Text(path.connected ? "在线" : "重连中").font(.system(size: 10)).foregroundColor(.secondary)
                    }
                    Text(String(format: "RTT %.1f ms · Goodput %.2f MiB/s · 队列 %@ · 在途 %@ · 错误 %llu", path.rtt_ms, path.goodput_bps / 1048576, Self.bytes(path.queue_bytes), Self.bytes(path.outstanding_bytes), path.errors)).font(.system(size: 10, design: .monospaced)).foregroundColor(.secondary)
                    HStack(spacing: 12) {
                        if let delivery = path.measured_delivery_bps, delivery > 0 { Label(String(format: "测得 %.2f Mbps", delivery * 8 / 1_000_000), systemImage: "speedometer") }
                        if let samples = path.delivery_samples { Label("样本 \(samples)", systemImage: "chart.bar") }
                        if let attempts = path.dial_attempts { Label("拨号 \(attempts)", systemImage: "arrow.triangle.2.circlepath") }
                        if let budget = path.budget_bytes, budget > 0 { Label("预算 \(Self.bytes(budget))", systemImage: "gauge.with.dots.needle.33percent") }
                    }.font(.system(size: 9)).foregroundColor(.secondary)
                    if let reason = path.role_reason, !reason.isEmpty { Text(reason).font(.system(size: 10)).foregroundColor(.secondary).lineLimit(1) }
                    if let error = path.last_error, !error.isEmpty { Text(hideEndpoint ? "路径连接异常" : error).font(.system(size: 10)).foregroundColor(.secondary).lineLimit(1) }
                }.padding(10).background(Color.black.opacity(0.035)).clipShape(RoundedRectangle(cornerRadius: 10))
            }
        }
    }

    private static func pathRoleTitle(_ role: String) -> String {
        switch role.lowercased() { case "learning": return "LEARNING"; case "active": return "ACTIVE"; case "probe": return "PROBE"; case "backup": return "BACKUP"; default: return role.uppercased() }
    }

    private static func pathRoleColor(_ role: String) -> Color {
        switch role.lowercased() { case "learning": return .indigo; case "active": return .green; case "probe": return .orange; case "backup": return .secondary; default: return .secondary }
    }

    private func copy(_ value: String) { let pasteboard = NSPasteboard.general; pasteboard.clearContents(); pasteboard.setString(value, forType: .string) }
    private static func bytes(_ count: Int64) -> String { ByteCountFormatter.string(fromByteCount: count, countStyle: .binary) }
    private static func bytes(_ count: Int) -> String { ByteCountFormatter.string(fromByteCount: Int64(count), countStyle: .binary) }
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
        Window("MPTCP Desk", id: "main") {DesktopView()}.windowResizability(.contentMinSize)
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

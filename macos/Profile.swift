import Foundation
import CryptoKit

struct ProfileError: LocalizedError {
    var text: String
    init(_ text: String) { self.text = text }
    var errorDescription: String? { text }
}

enum SchedulerPolicy: String, CaseIterable, Identifiable {
    case auto, aggregate, protect, weighted
    var id: String { rawValue }
    var title: String {
        switch self { case .auto: return "Auto"; case .aggregate: return "Aggregate"; case .protect: return "Protect"; case .weighted: return "Weighted" }
    }
}

struct PathMetric: Decodable, Identifiable {
    var id: Int
    var address: String
    var connected: Bool
    var sent: UInt64
    var received: UInt64
    var rtt_ms: Double
    var goodput_bps: Double
    var configured_rate_bps: Double? = nil
    var outstanding_bytes: Int
    var queue_bytes: Int
    var errors: UInt64
    var last_error: String?
    var role: String? = nil
    var role_reason: String? = nil
    var measured_delivery_bps: Double? = nil
    var valid_delivery_samples: Int? = nil
    var delivery_samples: Int? = nil
    var scheduler_probe_count: UInt64? = nil
    var scheduler_probe_payload_bytes: UInt64? = nil
    var scheduler_probe_debt_peak: Int? = nil
    var scheduler_data_acks: Int? = nil
    var budget_bytes: Int? = nil
    var dial_attempts: UInt64? = nil
    var carrier_connections: UInt64? = nil
    var connected_at: String? = nil
    var disconnected_at: String? = nil
    var control_outstanding_bytes: Int? = nil
    var control_queue_bytes: Int? = nil
}
struct ResourceMetric: Decodable {
    var capability_revision: Int?
    var credit_accounting: String?
    var session_tx_unconsumed_bytes: Int?
    var session_tx_growth_bytes: Int?
    var closing_streams: Int?
    var occupied_stream_slots: Int?
    var receive_page_count: Int?
    var idle_actual_data_bytes: Int?
    var stream_window_entitlement_bytes: UInt64?
    var bootstrap_credit_bytes: Int?
    var bootstrap_credit_limit_bytes: Int?
    var growth_credit_bytes: Int?
    var growth_credit_limit_bytes: Int?
    var data_pending_frames: Int?
    var data_pending_frame_limit: Int?
    var data_pending_bytes: Int?
    var ready_data_bytes: Int?
    var queue_admission_limit_bytes: Int?
    var queue_admission_waiters: Int?
    var control_pending_frames: Int?
    var control_pending_frame_limit: Int?
    var control_pending_bytes: Int?
    var window_blocked_writers: Int?
    var open_receive_credit_waits: UInt64?
    var opened_streams: UInt64?
    var closed_streams: UInt64?
    var local_connections: Int?
    var lifecycle_opening: Int?
    var lifecycle_open_bidirectional: Int?
    var lifecycle_half_closed: Int?
    var lifecycle_wait_local_final_ack: Int?
    var lifecycle_wait_peer_final: Int?
    var lifecycle_both_final_wait_close: Int?
    var lifecycle_wait_final_consumed: Int?
    var lifecycle_closing_other: Int?
    var data_idle_over_30s: Int?
    var data_idle_over_1m: Int?
    var data_idle_over_5m: Int?
    var data_idle_over_10m: Int?
    var oldest_stream_age_seconds: Int?
    var oldest_data_idle_seconds: Int?
    var idle_streams: Int?
    var small_streams: Int?
    var bulk_streams: Int?
    var idle_irrevocable_growth_bytes: Int?

    var active_streams: Int
    var stream_limit: Int
    var pending_frames: Int
    var pending_frame_limit: Int
    var pending_bytes: Int
    var pending_byte_limit: Int
    var receive_credit_bytes: Int
    var receive_credit_limit_bytes: Int
    var receive_allocated_bytes: Int
    var receive_allocated_limit_bytes: Int
    var admission_reserve_bytes: Int
    var waiting_opens: Int
    var waits: [String: UInt64]
    var rejections: [String: UInt64]
    var first_limit_at: String?
    var last_limit_at: String?
    var last_reason: String?
}
struct TransportEventMetric: Decodable {
    var sequence: UInt64
    var at: String
    var kind: String
    var reason: String?
    var path: Int?
    var stream: UInt64?
}
struct LifecycleMetric: Decodable {
    var session_tag: String
    var created_at: String
    var closed: Bool
    var closed_at: String?
    var close_reason: String?
    var event_sequence: UInt64
    var events: [TransportEventMetric]?
}
// What the engine reports for one local entry.
struct EntryStatus: Decodable {
    var route: String
    var name: String
    var listen_port: Int
    var connections: Int
    var udp_flows: Int?
    var sent: Int64
    var received: Int64
    var opened: UInt64
    var failed: UInt64?
    var last_error: String?
}
struct EngineEvent: Decodable {
    var entries: [EntryStatus]?
    var retry_after_seconds: Int?
    var retry_attempt: Int?
    var configured_scheduler_mode: String?
    var effective_scheduler_mode: String?
    var mode_switches: UInt64?
    var last_mode_reason: String?
    var kind: String
    var message: String?
    var paths: Int?
    var connections: Int?
    var sent: Int64?
    var received: Int64?
    var mode: String?
    var path_stats: [PathMetric]?
    var reorder_bytes: Int?
    var reorder_peak: Int?
    var pending_bytes: Int?
    var retransmits: UInt64?
    var dropped: UInt64?
    var window_waits: UInt64?
    var receive_credit_bytes: Int?
    var receive_allocated_bytes: Int?
    var max_stream_window_target: Int?
    var stream_allowance_bytes: Int?
    var session_refill_target_bytes: Int?
    var receive_pressure_percent: Int?
    var credit_rtt_ms: Double?
    var credit_base_rtt_ms: Double?
    var active_demand_streams: Int?
    var active_bulk_streams: Int?
    var resource_reason: String?
    var resources: ResourceMetric?
    var lifecycle: LifecycleMetric?
}

// The 2.0 configuration: the shared tunnel, and the landings behind it. The
// engine is the authority on whether it is valid.
struct TunnelConfig: Codable, Equatable {
    struct Relay: Codable, Equatable {
        var host: String
        var port: Int
        var download_mbps: Double?
        var upload_mbps: Double?
    }
    struct Tunnel: Codable, Equatable {
        var revision: String?
        var transport_key: String
        var scheduler_mode: String?
        var relays: [Relay]
    }
    struct Entry: Codable, Equatable, Identifiable {
        var route: String
        var name: String?
        var listen_port: Int
        var address: String? = nil // only a landing added on this Mac has one
        var id: String { route }
        var target: (host: String, port: String)? {
            guard let address, let colon = address.lastIndex(of: ":") else { return nil }
            return (address[..<colon].trimmingCharacters(in: CharacterSet(charactersIn: "[]")), String(address[address.index(after: colon)...]))
        }
        var label: String { (name ?? "").isEmpty ? address ?? route : name! }
    }
    struct Landings: Codable, Equatable {
        var revision: String?
        var entries: [Entry]
    }
    var schema_version: Int
    var kind: String
    var id: String?
    var name: String?
    var tunnel: Tunnel
    var landings: Landings
    var local: [Entry]? = nil // only in what the engine receives

    static func parse(_ data: Data) throws -> TunnelConfig {
        struct Header: Decodable { var schema_version: Int?; var kind: String? }
        guard data.count <= RelayProvisioningClient.maximumResponseBytes, let header = try? JSONDecoder().decode(Header.self, from: data) else {
            throw ProfileError("配置不是有效的 JSON")
        }
        guard header.schema_version == 4, header.kind == "tunnel" else {
            throw ProfileError("这不是隧道配置文件")
        }
        do {
            var config = try JSONDecoder().decode(TunnelConfig.self, from: data)
            config.local = nil
            return config
        }
        catch { throw ProfileError("隧道配置内容不完整") }
    }

    var revision: String { "\(tunnel.revision ?? "")-\(landings.revision ?? "")" }

    // Leaves out the landings this Mac has switched off. One line, because the
    // engine reads a stream of documents.
    func engineInput(disabled: Set<String>, local: [Entry]) throws -> Data {
        var copy = self
        copy.landings.entries.removeAll { disabled.contains($0.route) }
        copy.local = local.filter { !disabled.contains($0.route) }
        return try JSONEncoder().encode(copy) + Data([10])
    }
}

// An imported configuration file contains the tunnel key, so it is kept in the
// Keychain and never in UserDefaults.
enum ImportedTunnelStore {
    static func save(_ config: TunnelConfig) throws {
        try KeychainBrokerClient.save(try JSONEncoder().encode(config), slot: .userspaceTransport)
    }
    static func load() throws -> TunnelConfig? {
        guard let data = try KeychainBrokerClient.load(.userspaceTransport) else { return nil }
        return try? TunnelConfig.parse(data)
    }
    static func delete() throws { try KeychainBrokerClient.delete(.userspaceTransport) }
}

// Keeps the last responses as received, still encrypted with the secrets that
// are part of the URLs in the Keychain.
enum TunnelCacheStore {
    private struct Record: Codable {
        var endpoint_fingerprint: String
        var fetched_at: Date
        var tunnel_response: Data
        var landing_response: Data
    }
    private static func fingerprint(_ urls: ProvisioningURLs) -> String {
        SHA256.hash(data: Data((urls.tunnel_url + "\n" + urls.landing_url).utf8)).map { String(format: "%02x", $0) }.joined()
    }
    static func cacheURL() throws -> URL {
        let filename = "tunnel-cache.json"
        if let override = ProcessInfo.processInfo.environment["MPTCP_DESK_CACHE_DIR"], !override.isEmpty {
            return URL(fileURLWithPath: override, isDirectory: true).appendingPathComponent(filename)
        }
        guard let base = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first else {
            throw ProfileError("无法定位本地配置缓存目录")
        }
        return base.appendingPathComponent("MPTCPDesk", isDirectory: true).appendingPathComponent(filename)
    }
    static func save(_ response: ProvisioningResponse, urls: ProvisioningURLs, fetchedAt: Date) throws {
        let url = try cacheURL(), directory = url.deletingLastPathComponent()
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let record = Record(endpoint_fingerprint: fingerprint(urls), fetched_at: fetchedAt, tunnel_response: response.tunnel, landing_response: response.landing)
        try JSONEncoder().encode(record).write(to: url, options: .atomic)
        try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: url.path)
    }
    static func load(_ urls: ProvisioningURLs) throws -> (config: TunnelConfig, fetchedAt: Date)? {
        let url = try cacheURL()
        guard FileManager.default.fileExists(atPath: url.path) else { return nil }
        let record = try JSONDecoder().decode(Record.self, from: Data(contentsOf: url))
        guard record.endpoint_fingerprint == fingerprint(urls) else { return nil }
        return (try RelayProvisioningClient.decode(ProvisioningResponse(tunnel: record.tunnel_response, landing: record.landing_response), urls: urls), record.fetched_at)
    }
    static func delete() throws {
        let url = try cacheURL()
        if FileManager.default.fileExists(atPath: url.path) { try FileManager.default.removeItem(at: url) }
    }
}

// The two addresses a device synchronises from: Relays and key from one, the
// landings from the other.
struct ProvisioningURLs: Codable, Equatable {
    var tunnel_url: String
    var landing_url: String
}

struct ProvisioningResponse {
    var tunnel: Data
    var landing: Data
}

private final class RelayProvisioningNoRedirectDelegate: NSObject, URLSessionTaskDelegate {
    func urlSession(
        _ session: URLSession,
        task: URLSessionTask,
        willPerformHTTPRedirection response: HTTPURLResponse,
        newRequest request: URLRequest,
        completionHandler: @escaping (URLRequest?) -> Void
    ) { completionHandler(nil) }
}

private struct RelayProvisioningEncryptedEnvelope: Decodable {
    var v: Int
    var n: String
    var d: String
}

private extension Data {
    init?(hexString: String) {
        guard hexString.count % 2 == 0 else { return nil }
        var bytes = [UInt8](); bytes.reserveCapacity(hexString.count / 2)
        var i = hexString.startIndex
        while i < hexString.endIndex {
            let j = hexString.index(i, offsetBy: 2)
            guard let byte = UInt8(hexString[i..<j], radix: 16) else { return nil }
            bytes.append(byte); i = j
        }
        self.init(bytes)
    }
}

enum RelayProvisioningClient {
    static let maximumResponseBytes = 512 * 1024


    private static func base64URLData(_ value: String) -> Data? {
        var s = value.replacingOccurrences(of: "-", with: "+").replacingOccurrences(of: "_", with: "/")
        let rem = s.count % 4
        if rem != 0 { s += String(repeating: "=", count: 4 - rem) }
        return Data(base64Encoded: s)
    }

    private static func decryptEnvelope(_ data: Data, url: URL) throws -> Data {
        guard let envelope = try? JSONDecoder().decode(RelayProvisioningEncryptedEnvelope.self, from: data) else { throw ProfileError("Provisioning 响应没有加密封装") }
        guard envelope.v == 1 else { throw ProfileError("Provisioning 加密封装版本不受支持") }
        guard let token = url.pathComponents.last, token.count == 64, let tokenData = Data(hexString: token), tokenData.count == 32 else {
            throw ProfileError("Provisioning 加密响应需要有效的 API Secret")
        }
        guard let nonceData = base64URLData(envelope.n), let sealed = base64URLData(envelope.d), nonceData.count == 12, sealed.count >= 16 else {
            throw ProfileError("Provisioning 加密响应格式无效")
        }
        let macKey = SymmetricKey(data: tokenData)
        let derived = HMAC<SHA256>.authenticationCode(for: Data("mpx-provision-config-envelope-v1".utf8), using: macKey)
        let key = SymmetricKey(data: Data(derived))
        let ciphertext = sealed.dropLast(16)
        let tag = sealed.suffix(16)
        do {
            let nonce = try AES.GCM.Nonce(data: nonceData)
            let box = try AES.GCM.SealedBox(nonce: nonce, ciphertext: ciphertext, tag: tag)
            return try AES.GCM.open(box, using: key, authenticating: Data("mpx-provision-envelope-v1".utf8))
        } catch {
            throw ProfileError("Provisioning 配置解密失败")
        }
    }

    static func endpointURL(_ raw: String) throws -> URL {
        let value = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !value.isEmpty, var parts = URLComponents(string: value), let scheme = parts.scheme?.lowercased(), let host = parts.host?.lowercased() else {
            throw ProfileError("请输入有效的 Provisioning API URL")
        }
        guard parts.user == nil, parts.password == nil, parts.fragment == nil else {
            throw ProfileError("Provisioning URL 不能包含账号密码或 fragment")
        }
        let loopback = host == "localhost" || host == "127.0.0.1" || host == "::1"
        guard scheme == "https" || (scheme == "http" && loopback) else {
            throw ProfileError("Provisioning API 必须使用 HTTPS；仅 localhost 调试允许 HTTP")
        }
        parts.scheme = scheme
        guard let url = parts.url else { throw ProfileError("Provisioning API URL 无效") }
        return url
    }

    private struct Document: Decodable {
        var schema_version: Int
        var kind: String
        var id: String
        var name: String?
        var tunnel: TunnelConfig.Tunnel?
        var landings: TunnelConfig.Landings?
    }

    // Adds which of the two addresses a problem belongs to.
    private static func labelled<T>(_ label: String, _ work: () throws -> T) throws -> T {
        do { return try work() } catch { throw ProfileError("\(label)同步地址：\(error.localizedDescription)") }
    }

    private static func document(_ data: Data, endpoint: String, kind: String) throws -> Document {
        let url = try endpointURL(endpoint)
        guard !data.isEmpty, data.count <= maximumResponseBytes else { throw ProfileError("Provisioning API 响应为空或超过 512 KiB") }
        guard let document = try? JSONDecoder().decode(Document.self, from: try decryptEnvelope(data, url: url)) else { throw ProfileError("配置内容不完整") }
        guard document.schema_version == 4, document.kind == kind else { throw ProfileError("这个地址提供的不是所需的配置，请检查两个地址是否填反") }
        return document
    }

    // Joins the two documents. They must describe the same tunnel, because the
    // landings are routes of its exit.
    static func decode(_ response: ProvisioningResponse, urls: ProvisioningURLs) throws -> TunnelConfig {
        let first = try labelled("隧道") { try document(response.tunnel, endpoint: urls.tunnel_url, kind: "tunnel") }
        let second = try labelled("落地") { try document(response.landing, endpoint: urls.landing_url, kind: "landings") }
        guard first.id == second.id else { throw ProfileError("隧道和落地的同步地址不属于同一条隧道") }
        guard let tunnel = first.tunnel, let landings = second.landings else { throw ProfileError("配置内容不完整") }
        return TunnelConfig(schema_version: 4, kind: "tunnel", id: first.id, name: first.name, tunnel: tunnel, landings: landings)
    }

    static func fetch(_ urls: ProvisioningURLs) async throws -> (config: TunnelConfig, response: ProvisioningResponse) {
        async let tunnel = labelledDownload("隧道", urls.tunnel_url)
        async let landing = labelledDownload("落地", urls.landing_url)
        let response = ProvisioningResponse(tunnel: try await tunnel, landing: try await landing)
        return (try decode(response, urls: urls), response)
    }

    private static func labelledDownload(_ label: String, _ endpoint: String) async throws -> Data {
        do { return try await download(endpoint) } catch { throw ProfileError("\(label)同步地址：\(error.localizedDescription)") }
    }

    private static func download(_ endpoint: String) async throws -> Data {
        let url = try endpointURL(endpoint)
        var request = URLRequest(url: url, cachePolicy: .reloadIgnoringLocalCacheData, timeoutInterval: 10)
        request.httpMethod = "GET"
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        request.setValue("MPTCP-Desk/provisioning", forHTTPHeaderField: "User-Agent")

        let config = URLSessionConfiguration.ephemeral
        config.requestCachePolicy = .reloadIgnoringLocalCacheData
        config.urlCache = nil
        config.httpCookieStorage = nil
        config.urlCredentialStorage = nil
        config.timeoutIntervalForRequest = 10
        config.timeoutIntervalForResource = 15
        let delegate = RelayProvisioningNoRedirectDelegate()
        let session = URLSession(configuration: config, delegate: delegate, delegateQueue: nil)
        defer { session.invalidateAndCancel() }
        let (data, response) = try await session.data(for: request)
        guard let http = response as? HTTPURLResponse else { throw ProfileError("Provisioning API 返回的不是 HTTP 响应") }
        guard http.statusCode == 200 else { throw ProfileError("Provisioning API HTTP \(http.statusCode)") }
        return data
    }
}

// The provisioning URLs contain a high-entropy bearer token in their path and
// therefore live in Keychain just like the MPX transport key.
enum ProvisioningURLStore {
    static func save(_ urls: ProvisioningURLs) throws {
        try KeychainBrokerClient.save(try JSONEncoder().encode(urls), slot: .provisioning)
    }

    static func load() throws -> ProvisioningURLs? {
        guard let data = try KeychainBrokerClient.load(.provisioning) else { return nil }
        return try? JSONDecoder().decode(ProvisioningURLs.self, from: data)
    }

    static func delete() throws {
        try KeychainBrokerClient.delete(.provisioning)
    }
}

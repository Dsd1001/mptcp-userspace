import Foundation

// Replaces KeychainBrokerClient.swift in test builds: nothing reaches the real
// Keychain or the installed broker.
internal enum KeychainBrokerSlot: String { case remoteControl, userspaceTransport, provisioning }

internal enum KeychainBrokerClient {
    private static var items: [KeychainBrokerSlot: Data] = [:]
    static func load(_ slot: KeychainBrokerSlot) throws -> Data? { items[slot] }
    static func save(_ data: Data, slot: KeychainBrokerSlot) throws { items[slot] = data }
    static func delete(_ slot: KeychainBrokerSlot) throws { items[slot] = nil }
}

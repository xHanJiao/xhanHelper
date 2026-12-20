import XCTest
@testable import CloudTokenStoreCore

final class CloudTokenStoreTests: XCTestCase {
    private final class FakeKeychain {
        var readResult: CloudTokenStore.KeychainRead = .notFound
        var writeStatus: Int32 = CloudTokenStore.successStatus
        var deleteStatus: Int32 = CloudTokenStore.successStatus
        var reads = 0
        var writes: [String] = []
        var deletes = 0
    }

    private final class FakeLegacy {
        var value: String?
        var writes: [String] = []
        var deletes = 0
        func read() -> String? { value }
        func write(_ token: String) { writes.append(token); value = token }
        func delete() { deletes += 1; value = nil }
    }

    private final class Warnings {
        var messages: [String] = []
        func log(_ message: String) { messages.append(message) }
    }

    private func makeStore(
        keychain: FakeKeychain,
        legacy: FakeLegacy,
        warnings: Warnings
    ) -> CloudTokenStore {
        CloudTokenStore.keychain(
            readKeychain: { keychain.reads += 1; return keychain.readResult },
            writeKeychain: { token in
                keychain.writes.append(token)
                if keychain.writeStatus == CloudTokenStore.successStatus {
                    keychain.readResult = .found(token)
                }
                return keychain.writeStatus
            },
            deleteKeychain: {
                keychain.deletes += 1
                if keychain.deleteStatus == CloudTokenStore.successStatus {
                    keychain.readResult = .notFound
                }
                return keychain.deleteStatus
            },
            readLegacy: { legacy.read() },
            writeLegacy: { legacy.write($0) },
            deleteLegacy: { legacy.delete() },
            logWarning: { warnings.log($0) }
        )
    }

    func testFreshInstallReturnsNilWithoutWriting() {
        let keychain = FakeKeychain()
        let legacy = FakeLegacy()
        let warnings = Warnings()
        let store = makeStore(keychain: keychain, legacy: legacy, warnings: warnings)

        XCTAssertNil(store.load())
        XCTAssertEqual(keychain.reads, 1)
        XCTAssertTrue(keychain.writes.isEmpty)
        XCTAssertEqual(keychain.deletes, 0)
        XCTAssertEqual(legacy.deletes, 0)
        XCTAssertTrue(warnings.messages.isEmpty)
    }

    func testMigratesLegacyToKeychainAndDeletesOldKey() {
        let keychain = FakeKeychain()
        keychain.readResult = .notFound
        let legacy = FakeLegacy()
        legacy.value = "tok-1"
        let warnings = Warnings()
        let store = makeStore(keychain: keychain, legacy: legacy, warnings: warnings)

        XCTAssertEqual(store.load(), "tok-1")
        XCTAssertEqual(keychain.writes, ["tok-1"])
        XCTAssertEqual(keychain.readResult, .found("tok-1"))
        XCTAssertNil(legacy.value)
        XCTAssertEqual(legacy.deletes, 1)
        XCTAssertTrue(warnings.messages.isEmpty)

        // 第二次启动只读 Keychain，不重复迁移。
        XCTAssertEqual(store.load(), "tok-1")
        XCTAssertEqual(keychain.writes, ["tok-1"])
        XCTAssertEqual(legacy.deletes, 1)
    }

    func testKeychainWinsAndCleansStaleLegacy() {
        let keychain = FakeKeychain()
        keychain.readResult = .found("keychain-tok")
        let legacy = FakeLegacy()
        legacy.value = "stale-legacy"
        let warnings = Warnings()
        let store = makeStore(keychain: keychain, legacy: legacy, warnings: warnings)

        XCTAssertEqual(store.load(), "keychain-tok")
        XCTAssertTrue(keychain.writes.isEmpty)
        XCTAssertNil(legacy.value)
        XCTAssertEqual(legacy.deletes, 1)
        XCTAssertTrue(warnings.messages.isEmpty)
    }

    func testEmptyKeychainValueWithoutLegacyReturnsNilWithoutWrites() {
        let keychain = FakeKeychain()
        keychain.readResult = .found("")
        let legacy = FakeLegacy()
        let warnings = Warnings()
        let store = makeStore(keychain: keychain, legacy: legacy, warnings: warnings)

        XCTAssertNil(store.load())
        XCTAssertTrue(keychain.writes.isEmpty)
        XCTAssertEqual(keychain.deletes, 0)
        XCTAssertEqual(legacy.deletes, 0)
        XCTAssertEqual(warnings.messages.count, 1)
    }

    func testEmptyKeychainValueIgnoredAndLegacyMigrated() {
        let keychain = FakeKeychain()
        keychain.readResult = .found("  ")
        let legacy = FakeLegacy()
        legacy.value = "good-token"
        let warnings = Warnings()
        let store = makeStore(keychain: keychain, legacy: legacy, warnings: warnings)

        XCTAssertEqual(store.load(), "good-token")
        XCTAssertEqual(keychain.writes, ["good-token"])
        XCTAssertNil(legacy.value)
        XCTAssertEqual(warnings.messages.count, 1)
    }

    func testDeniedFallsBackToLegacyWithoutTouchingStores() {
        let keychain = FakeKeychain()
        keychain.readResult = .denied
        let legacy = FakeLegacy()
        legacy.value = "old-token"
        let warnings = Warnings()
        let store = makeStore(keychain: keychain, legacy: legacy, warnings: warnings)

        XCTAssertEqual(store.load(), "old-token")
        XCTAssertTrue(keychain.writes.isEmpty)
        XCTAssertEqual(keychain.deletes, 0)
        XCTAssertEqual(legacy.value, "old-token")
        XCTAssertEqual(legacy.deletes, 0)
        XCTAssertEqual(warnings.messages.count, 1)
    }

    func testFailedReadFallsBackToLegacyAndLogsStatus() {
        let keychain = FakeKeychain()
        keychain.readResult = .failed(-34018)
        let legacy = FakeLegacy()
        legacy.value = "old-token"
        let warnings = Warnings()
        let store = makeStore(keychain: keychain, legacy: legacy, warnings: warnings)

        XCTAssertEqual(store.load(), "old-token")
        XCTAssertTrue(keychain.writes.isEmpty)
        XCTAssertEqual(legacy.value, "old-token")
        XCTAssertEqual(warnings.messages.count, 1)
        XCTAssertTrue(warnings.messages[0].contains("-34018"))
        XCTAssertFalse(store.loadOutcome().retryable)
    }

    func testFailedReadWithoutTokenIsRetryableButDeniedIsNot() {
        let keychain = FakeKeychain()
        keychain.readResult = .failed(-25308)
        let failedStore = makeStore(keychain: keychain, legacy: FakeLegacy(), warnings: Warnings())
        XCTAssertEqual(failedStore.loadOutcome(), .init(token: nil, retryable: true))

        keychain.readResult = .denied
        let deniedStore = makeStore(keychain: keychain, legacy: FakeLegacy(), warnings: Warnings())
        XCTAssertEqual(deniedStore.loadOutcome(), .init(token: nil, retryable: false))

        keychain.readResult = .found("tok")
        let okStore = makeStore(keychain: keychain, legacy: FakeLegacy(), warnings: Warnings())
        XCTAssertEqual(okStore.loadOutcome(), .init(token: "tok", retryable: false))
    }

    func testNormalizedDeleteStatusTreatsNotFoundAsSuccess() {
        XCTAssertEqual(CloudTokenStore.normalizedDeleteStatus(0, itemNotFoundStatus: -25300), 0)
        XCTAssertEqual(CloudTokenStore.normalizedDeleteStatus(-25300, itemNotFoundStatus: -25300), 0)
        XCTAssertEqual(CloudTokenStore.normalizedDeleteStatus(-34018, itemNotFoundStatus: -25300), -34018)
    }

    func testDeniedWithoutLegacyReturnsNilAndLogs() {
        let keychain = FakeKeychain()
        keychain.readResult = .denied
        let legacy = FakeLegacy()
        let warnings = Warnings()
        let store = makeStore(keychain: keychain, legacy: legacy, warnings: warnings)

        XCTAssertNil(store.load())
        XCTAssertTrue(keychain.writes.isEmpty)
        XCTAssertEqual(keychain.deletes, 0)
        XCTAssertEqual(warnings.messages.count, 1)
    }

    func testFailedWithoutLegacyReturnsNilAndLogs() {
        let keychain = FakeKeychain()
        keychain.readResult = .failed(-25300)
        let legacy = FakeLegacy()
        let warnings = Warnings()
        let store = makeStore(keychain: keychain, legacy: legacy, warnings: warnings)

        XCTAssertNil(store.load())
        XCTAssertTrue(keychain.writes.isEmpty)
        XCTAssertEqual(keychain.deletes, 0)
        XCTAssertEqual(warnings.messages.count, 1)
        XCTAssertTrue(warnings.messages[0].contains("-25300"))
    }

    func testMigrationWriteFailureKeepsLegacyAndRetriesNextLaunch() {
        let keychain = FakeKeychain()
        keychain.writeStatus = -34018
        let legacy = FakeLegacy()
        legacy.value = "old-token"
        let warnings = Warnings()
        let store = makeStore(keychain: keychain, legacy: legacy, warnings: warnings)

        XCTAssertEqual(store.load(), "old-token")
        XCTAssertEqual(keychain.writes, ["old-token"])
        XCTAssertEqual(legacy.value, "old-token")
        XCTAssertEqual(legacy.deletes, 0)
        XCTAssertEqual(warnings.messages.count, 1)

        // 钥匙串恢复后下次启动迁移成功并清掉旧键。
        keychain.writeStatus = CloudTokenStore.successStatus
        XCTAssertEqual(store.load(), "old-token")
        XCTAssertEqual(keychain.writes, ["old-token", "old-token"])
        XCTAssertNil(legacy.value)
        XCTAssertEqual(legacy.deletes, 1)
        XCTAssertEqual(warnings.messages.count, 1)
    }

    func testSaveWritesKeychainClearsLegacyAndTrims() {
        let keychain = FakeKeychain()
        let legacy = FakeLegacy()
        legacy.value = "stale"
        let warnings = Warnings()
        let store = makeStore(keychain: keychain, legacy: legacy, warnings: warnings)

        store.save("  new-token \n")
        XCTAssertEqual(keychain.writes, ["new-token"])
        XCTAssertEqual(keychain.readResult, .found("new-token"))
        XCTAssertNil(legacy.value)
        XCTAssertEqual(legacy.deletes, 1)
        XCTAssertTrue(warnings.messages.isEmpty)
    }

    func testSaveRejectsEmptyToken() {
        let keychain = FakeKeychain()
        let legacy = FakeLegacy()
        let warnings = Warnings()
        let store = makeStore(keychain: keychain, legacy: legacy, warnings: warnings)

        store.save("   \n")
        XCTAssertTrue(keychain.writes.isEmpty)
        XCTAssertTrue(legacy.writes.isEmpty)
        XCTAssertEqual(warnings.messages.count, 1)
    }

    func testSaveWriteFailureFallsBackToLegacyAndMigratesLater() {
        let keychain = FakeKeychain()
        keychain.writeStatus = -25300
        let legacy = FakeLegacy()
        let warnings = Warnings()
        let store = makeStore(keychain: keychain, legacy: legacy, warnings: warnings)

        store.save("tok-2")
        XCTAssertEqual(keychain.writes, ["tok-2"])
        XCTAssertEqual(legacy.value, "tok-2")
        XCTAssertEqual(warnings.messages.count, 1)

        keychain.writeStatus = CloudTokenStore.successStatus
        XCTAssertEqual(store.load(), "tok-2")
        XCTAssertNil(legacy.value)
        XCTAssertEqual(keychain.writes, ["tok-2", "tok-2"])
        XCTAssertEqual(warnings.messages.count, 1)
    }

    func testClearDeletesKeychainAndLegacy() {
        let keychain = FakeKeychain()
        keychain.readResult = .found("tok")
        let legacy = FakeLegacy()
        legacy.value = "tok"
        let warnings = Warnings()
        let store = makeStore(keychain: keychain, legacy: legacy, warnings: warnings)

        store.clear()
        XCTAssertEqual(keychain.deletes, 1)
        XCTAssertEqual(keychain.readResult, .notFound)
        XCTAssertNil(legacy.value)
        XCTAssertEqual(legacy.deletes, 1)
        XCTAssertTrue(warnings.messages.isEmpty)
    }

    func testClearDeleteFailureStillClearsLegacyAndLogs() {
        let keychain = FakeKeychain()
        keychain.deleteStatus = -34018
        let legacy = FakeLegacy()
        legacy.value = "tok"
        let warnings = Warnings()
        let store = makeStore(keychain: keychain, legacy: legacy, warnings: warnings)

        store.clear()
        XCTAssertEqual(keychain.deletes, 1)
        XCTAssertNil(legacy.value)
        XCTAssertEqual(warnings.messages.count, 1)
    }

    func testLegacyOnlyModeUsesDefaultsOnly() {
        let legacy = FakeLegacy()
        let warnings = Warnings()
        let store = CloudTokenStore.legacyOnly(
            readLegacy: { legacy.read() },
            writeLegacy: { legacy.write($0) },
            deleteLegacy: { legacy.delete() },
            logWarning: { warnings.log($0) }
        )

        XCTAssertNil(store.load())
        store.save(" uitest-token ")
        XCTAssertEqual(legacy.value, "uitest-token")
        XCTAssertEqual(legacy.writes, ["uitest-token"])
        XCTAssertEqual(store.load(), "uitest-token")
        store.clear()
        XCTAssertNil(legacy.value)
        XCTAssertEqual(legacy.deletes, 1)
        XCTAssertTrue(warnings.messages.isEmpty)
    }
}

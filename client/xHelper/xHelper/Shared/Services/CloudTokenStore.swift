import Foundation

/// Swift 云端登录 token 的存取 + 旧 UserDefaults 值迁移（纯逻辑：Keychain / 旧值 / 日志全部注入）。
///
/// 规则：
/// - Keychain 有值以 Keychain 为准，顺手清掉旧 UserDefaults 键；
/// - Keychain 没有、旧 UserDefaults 有 → 写入 Keychain，写成功才删旧键；
/// - Keychain 读 denied / failed：不写不删，有旧值先用旧值兜底（授权异常不能把已登录用户踢下线）；
/// - Keychain 写失败：降级写回旧 UserDefaults（本次仍可用，下次启动重试迁移）并告警。
nonisolated struct CloudTokenStore {
    enum KeychainRead: Equatable {
        case found(String)
        case notFound
        case denied
        case failed(Int32)
    }

    struct LoadOutcome: Equatable {
        var token: String?
        /// 钥匙串读失败（非 denied）且本次没拿到 token：调用方可等回前台 / 稍后重试。
        var retryable: Bool
    }

    /// `errSecSuccess`（纯逻辑文件不依赖 Security 框架）。
    static let successStatus: Int32 = 0

    /// 删除成功与「本来就没有」都算成功，避免 clear 在从未写过钥匙串时误报失败。
    static func normalizedDeleteStatus(_ status: Int32, itemNotFoundStatus: Int32) -> Int32 {
        status == itemNotFoundStatus ? successStatus : status
    }

    private enum Mode {
        case keychain
        case legacyOnly
    }

    private let mode: Mode
    private let readKeychain: () -> KeychainRead
    private let writeKeychain: (String) -> Int32
    private let deleteKeychain: () -> Int32
    private let readLegacy: () -> String?
    private let writeLegacy: (String) -> Void
    private let deleteLegacy: () -> Void
    private let logWarning: (String) -> Void

    static func keychain(
        readKeychain: @escaping () -> KeychainRead,
        writeKeychain: @escaping (String) -> Int32,
        deleteKeychain: @escaping () -> Int32,
        readLegacy: @escaping () -> String?,
        writeLegacy: @escaping (String) -> Void,
        deleteLegacy: @escaping () -> Void,
        logWarning: @escaping (String) -> Void
    ) -> CloudTokenStore {
        CloudTokenStore(
            mode: .keychain,
            readKeychain: readKeychain,
            writeKeychain: writeKeychain,
            deleteKeychain: deleteKeychain,
            readLegacy: readLegacy,
            writeLegacy: writeLegacy,
            deleteLegacy: deleteLegacy,
            logWarning: logWarning
        )
    }

    /// UI 测试实例用：不碰钥匙串（换 bundle id 会触发 ACL 弹窗，且 `dev_auth.py` 注入的是 UserDefaults）。
    static func legacyOnly(
        readLegacy: @escaping () -> String?,
        writeLegacy: @escaping (String) -> Void,
        deleteLegacy: @escaping () -> Void,
        logWarning: @escaping (String) -> Void
    ) -> CloudTokenStore {
        CloudTokenStore(
            mode: .legacyOnly,
            readKeychain: { .notFound },
            writeKeychain: { _ in Self.successStatus },
            deleteKeychain: { Self.successStatus },
            readLegacy: readLegacy,
            writeLegacy: writeLegacy,
            deleteLegacy: deleteLegacy,
            logWarning: logWarning
        )
    }

    func load() -> String? {
        loadOutcome().token
    }

    func loadOutcome() -> LoadOutcome {
        switch mode {
        case .legacyOnly:
            return LoadOutcome(token: cleaned(readLegacy()), retryable: false)
        case .keychain:
            switch readKeychain() {
            case .found(let raw):
                if let token = cleaned(raw) {
                    if readLegacy() != nil {
                        deleteLegacy()
                    }
                    return LoadOutcome(token: token, retryable: false)
                }
                logWarning("钥匙串中的云端登录凭据为空，忽略")
                return LoadOutcome(token: migrateLegacy(), retryable: false)
            case .notFound:
                return LoadOutcome(token: migrateLegacy(), retryable: false)
            case .denied:
                logWarning("读取云端登录凭据被拒绝（钥匙串授权）")
                return LoadOutcome(token: cleaned(readLegacy()), retryable: false)
            case .failed(let status):
                logWarning("读取云端登录凭据失败（OSStatus \(status)）")
                let fallback = cleaned(readLegacy())
                return LoadOutcome(token: fallback, retryable: fallback == nil)
            }
        }
    }

    func save(_ raw: String) {
        guard let token = cleaned(raw) else {
            logWarning("拒绝保存空的云端登录凭据")
            return
        }
        switch mode {
        case .legacyOnly:
            writeLegacy(token)
        case .keychain:
            let status = writeKeychain(token)
            if status == Self.successStatus {
                deleteLegacy()
            } else {
                logWarning("云端登录凭据写入钥匙串失败（OSStatus \(status)），暂存旧位置")
                writeLegacy(token)
            }
        }
    }

    func clear() {
        switch mode {
        case .legacyOnly:
            deleteLegacy()
        case .keychain:
            let status = deleteKeychain()
            if status != Self.successStatus {
                logWarning("云端登录凭据从钥匙串删除失败（OSStatus \(status)）")
            }
            deleteLegacy()
        }
    }

    /// 迁移旧 UserDefaults 值：写成功才删旧键；写失败保留旧值（下次启动再试）。
    private func migrateLegacy() -> String? {
        guard let token = cleaned(readLegacy()) else { return nil }
        let status = writeKeychain(token)
        if status == Self.successStatus {
            deleteLegacy()
            return token
        }
        logWarning("云端登录凭据迁移到钥匙串失败（OSStatus \(status)），继续保留旧存储")
        return token
    }

    private func cleaned(_ raw: String?) -> String? {
        guard let raw else { return nil }
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? nil : trimmed
    }
}

import Foundation
import Security

/// Keychain 存取：本地后端密钥（LLM / Embedding）+ 本地 token + Swift 云端登录 token（macOS / iOS 共用）。
///
/// macOS 上走**传统登录钥匙串**（file-based）。**刻意不用** `kSecUseDataProtectionKeychain`：
/// 数据保护钥匙串 + `kSecAttrAccessControl`（生物 ACL）都要求 app 带 `application-identifier` /
/// `keychain-access-groups` entitlement，而该 entitlement 只随描述文件下发 → 需要付费开发者账号。
/// 实测（无 entitlement）：两套钥匙串的 `kSecAttrAccessControl` 写入都是 `errSecMissingEntitlement (-34018)`，
/// 传统钥匙串的普通项则完全可用。指纹门改由 app 层把守（`LocalAuthService.authenticate`）。
///
/// 传统钥匙串的保护：item 的 ACL 绑定创建它的 app 签名，别的 app 读取会弹一次授权，不是静默可读。
/// dev/prod 两个 build 同机各存各的项（密钥 / token 都按环境分家），跨 bundle id 顶多弹一次授权——不需要 access group。
/// iOS 上系统默认走数据保护钥匙串（按 app 沙箱隔离，`kSecAttrAccessibleWhenUnlocked` 生效）。
///
/// 写操作**返回 OSStatus**（不再静默吞）：写失败必须让 UI 看得见，否则症状是「点了继续毫无反应」。
nonisolated enum LocalKeychain {

    /// 统一服务名（不随 bundle id 走）。勿改：macOS 本地后端密钥 / 本地 token 已存在此 service 下。
    static let service = "xhanx.cn.xHelperMac.local"

    enum Account: String {
        // 旧版**两环境共享**的密钥项：只当一次性迁移源（`LocalSecretsStore.loadKey`），迁移后不再写。
        case legacyLLMKey = "llm_api_key"
        case legacyEmbeddingKey = "embedding_api_key"
        // 密钥按环境分家：在 dev 里换供应商 / 换 key 不该动到 prod（`LocalSecretsStore` 负责迁移 + 读写）。
        case llmKeyDev = "llm_api_key_dev"
        case llmKeyProd = "llm_api_key_prod"
        case embeddingKeyDev = "embedding_api_key_dev"
        case embeddingKeyProd = "embedding_api_key_prod"
        // token 也按环境分家：两种构建的 token 前缀不同（后端据此 403），
        // 共用一项的话先跑的那个会把前缀写死，另一个必然自 403。
        case tokenDev = "local_token_dev"
        case tokenProd = "local_token_prod"
        // 云端登录 token 也按环境分家：Debug 连 dev 后端 / Release 连 prod 后端，互不覆盖。
        case cloudTokenDev = "cloud_token_dev"
        case cloudTokenProd = "cloud_token_prod"
    }

    /// 当前构建（Debug=dev / Release=prod）对应的项。
    static var tokenAccount: Account { LocalPaths.isDev ? .tokenDev : .tokenProd }
    static var llmKeyAccount: Account { LocalPaths.isDev ? .llmKeyDev : .llmKeyProd }
    static var embeddingKeyAccount: Account { LocalPaths.isDev ? .embeddingKeyDev : .embeddingKeyProd }
    static var cloudTokenAccount: Account { LocalPaths.isDev ? .cloudTokenDev : .cloudTokenProd }

    enum ReadResult: Sendable {
        case found(String)
        case notFound
        /// 用户拒绝了跨 app 的钥匙串授权（`errSecUserCanceled` / `errSecAuthFailed`）。
        case denied
        case failed(OSStatus)
    }

    /// 读取并区分「没有」与「被拒绝」——token 流程必须分得清，否则会把拒绝当没有、重生成 token。
    static func read(_ account: Account) -> ReadResult {
        var query = baseQuery(account)
        query[kSecReturnData as String] = true
        query[kSecMatchLimit as String] = kSecMatchLimitOne
        var result: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &result)
        switch status {
        case errSecSuccess:
            guard let data = result as? Data, let s = String(data: data, encoding: .utf8) else {
                return .failed(status)
            }
            return .found(s)
        case errSecItemNotFound:
            return .notFound
        case errSecUserCanceled, errSecAuthFailed:
            return .denied
        default:
            return .failed(status)
        }
    }

    /// 便利读取：任何非 found 一律 nil（仅用于密钥等无需区分拒绝的场景）。
    static func string(_ account: Account) -> String? {
        if case .found(let s) = read(account) { return s }
        return nil
    }

    /// 写入。**返回 OSStatus**——调用方必须处理失败（写不进钥匙串 = 配置没生效）。
    /// `logFailure: false` 供上层统一记日志的场景（避免同一错误打两遍）。
    @discardableResult
    static func set(_ value: String, for account: Account, logFailure: Bool = true) -> OSStatus {
        let deleted = delete(account, logFailure: logFailure)
        guard deleted == errSecSuccess || deleted == errSecItemNotFound else { return deleted }
        var query = baseQuery(account)
        query[kSecValueData as String] = Data(value.utf8)
        query[kSecAttrAccessible as String] = kSecAttrAccessibleWhenUnlocked
        let status = SecItemAdd(query as CFDictionary, nil)
        if status != errSecSuccess && logFailure {
            warn("Keychain 写入失败 \(account.rawValue)：\(describe(status))")
        }
        return status
    }

    @discardableResult
    static func delete(_ account: Account, logFailure: Bool = true) -> OSStatus {
        let status = SecItemDelete(baseQuery(account) as CFDictionary)
        if status != errSecSuccess && status != errSecItemNotFound && logFailure {
            warn("Keychain 删除失败 \(account.rawValue)：\(describe(status))")
        }
        return status
    }

    /// 人话描述 OSStatus（给 UI 用）。
    static func describe(_ status: OSStatus) -> String {
        let text = SecCopyErrorMessageString(status, nil) as String? ?? "未知错误"
        return "\(text)（OSStatus \(status)）"
    }

    // MARK: - 私密

    private static func baseQuery(_ account: Account) -> [String: Any] {
        [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account.rawValue,
        ]
    }

    private static func warn(_ msg: String) {
        Task { @MainActor in LogBuffer.shared.warning(msg) }
    }
}

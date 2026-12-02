import Foundation
import Combine

/// 「完全信任」全局开关（持久化，默认关）：跳过所有客户端工具确认（含 fs 写、shell 写/执行、
/// forcedL3 防注入升级），并把 fs / shell 的目录授权放开到任意目录；用户标签自动授权。
///
/// 不跳过硬拦截：命令白名单 / 不支持语法 / 敏感文件 / 高危路径 / 灾难目录 / 敏感 workdir
/// （见 `ToolConfirmPolicy`、`SensitiveFileBlocker`、`ShellCommandParser`）。
///
/// 单例：主聊天、PiP 两个 `ChatView` 与执行侧（`ChatViewModel+ClientTools`）共用同一份状态。
@MainActor
final class ToolTrustStore: ObservableObject {
    static let shared = ToolTrustStore()

    private static let key = ToolTrustFlags.defaultsKey

    @Published var fullTrust: Bool {
        didSet { UserDefaults.standard.set(fullTrust, forKey: Self.key) }
    }

    private init() {
        fullTrust = UserDefaults.standard.bool(forKey: Self.key)
    }
}

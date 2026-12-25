import Foundation

/// Shell 确认条 Flash 摘要/风险提示的共享值类型（跨平台；不引用 macOS-only 类型）。

nonisolated enum ShellRiskLevel: String, Codable, Sendable, Comparable, CaseIterable {
    case low, medium, high

    private var rank: Int {
        switch self {
        case .low: return 0
        case .medium: return 1
        case .high: return 2
        }
    }

    static func < (lhs: ShellRiskLevel, rhs: ShellRiskLevel) -> Bool {
        lhs.rank < rhs.rank
    }

    var displayName: String {
        switch self {
        case .low: return "低"
        case .medium: return "中"
        case .high: return "高"
        }
    }

    /// 容错解码：大小写/空白不影响；未知值按解码失败处理（不返回默认 low）。
    init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        let raw = try container.decode(String.self).trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard let value = ShellRiskLevel(rawValue: raw) else {
            throw DecodingError.dataCorruptedError(in: container, debugDescription: "invalid shell risk level: \(raw)")
        }
        self = value
    }
}

nonisolated struct ShellExplainScript: Codable, Equatable, Sendable {
    let path: String
    let content: String
}

nonisolated struct ShellExplainRequest: Codable, Equatable, Sendable {
    let command: String
    let workdir: String
    let scripts: [ShellExplainScript]?
    let uninspectedScripts: Int

    enum CodingKeys: String, CodingKey {
        case command, workdir, scripts
        case uninspectedScripts = "uninspected_scripts"
    }

    init(command: String, workdir: String, scripts: [ShellExplainScript]?, uninspectedScripts: Int) {
        self.command = command
        self.workdir = workdir
        self.scripts = scripts
        self.uninspectedScripts = uninspectedScripts
    }

    /// 请求体（与后端 `/api/shell/explain` 校验常量对齐）。
    var jsonObject: [String: Any] {
        var obj: [String: Any] = [
            "command": command,
            "workdir": workdir,
            "uninspected_scripts": uninspectedScripts,
        ]
        if let scripts, !scripts.isEmpty {
            obj["scripts"] = scripts.map { ["path": $0.path, "content": $0.content] }
        }
        return obj
    }
}

nonisolated struct ShellExplainResult: Decodable, Equatable, Sendable {
    let summary: String
    let risk: ShellRiskLevel
    let reasons: [String]

    enum CodingKeys: String, CodingKey {
        case summary, risk, reasons
    }

    init(summary: String, risk: ShellRiskLevel, reasons: [String]) {
        self.summary = summary
        self.risk = risk
        self.reasons = reasons
    }

    init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        summary = try container.decode(String.self, forKey: .summary)
        risk = try container.decode(ShellRiskLevel.self, forKey: .risk)
        reasons = try container.decodeIfPresent([String].self, forKey: .reasons) ?? []
    }
}

/// 确认条携带的风险上下文（确定性下限 + 是否请求了 Flash 摘要）。
nonisolated struct ShellRiskContext: Equatable, Sendable {
    /// nil = 命令超过 4000 字或无需请求摘要（不显示 AI 区块）。
    let request: ShellExplainRequest?
    /// 内置 l4 = medium；高危命令 = high；uninspected_scripts > 0 = high。
    let riskFloor: ShellRiskLevel
    let uninspectedScripts: Int

    init(request: ShellExplainRequest?, riskFloor: ShellRiskLevel, uninspectedScripts: Int) {
        self.request = request
        self.riskFloor = riskFloor
        self.uninspectedScripts = uninspectedScripts
    }
}

nonisolated enum ShellRiskHintState: Equatable, Sendable {
    case loading
    case ready(ShellExplainResult)
    case failed

    /// 展示用有效风险：Flash 只能升高，不能降到确定性下限以下。
    func effectiveRisk(floor: ShellRiskLevel) -> ShellRiskLevel {
        guard case .ready(let result) = self else { return floor }
        return max(result.risk, floor)
    }
}

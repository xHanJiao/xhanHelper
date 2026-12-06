import Foundation

/// 一张生成的图片。服务端只下发引用字段；`localStatus` / `localError` 是客户端展示态，
/// 不参与编解码（重载后以服务端 `available` 为准）。
struct ImageCard: Codable, Identifiable, Equatable {
    var id: String
    var url: String
    var mime: String
    var bytes: Int64
    var width: Int?
    var height: Int?
    var ratio: String?
    var resolution: String?
    /// 生成时的提示词（服务端截到描述列宽）；老图可能没有。
    var prompt: String?
    var available: Bool

    var localStatus: Status?
    var localError: String?

    enum Status: String {
        case generating
        case ready
        case error
        case unavailable
    }

    /// 展示态：本地状态优先；否则按服务端 available 判断。
    var status: Status {
        if let localStatus { return localStatus }
        return available ? .ready : .unavailable
    }

    var subtitle: String {
        switch status {
        case .generating:
            return "模型正在出图…"
        case .error:
            return localError ?? "生成失败"
        case .unavailable:
            let meta = [resolution ?? "1K", ratio].compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · ")
            return meta.isEmpty ? "超过保留期" : meta
        case .ready:
            var parts = [resolution ?? "1K", ratio].compactMap { $0 }.filter { !$0.isEmpty }
            if let width, let height { parts.append("\(width)×\(height)") }
            return parts.joined(separator: " · ")
        }
    }

    /// 卡面标题：ready 用提示词区分同批多张图（老图没有 prompt 时退回状态文案）。
    var cardTitle: String {
        switch status {
        case .ready:
            let prompt = (self.prompt ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            return prompt.isEmpty ? "图片已生成" : prompt
        case .generating:
            return "正在生成图片…"
        case .error:
            return "这次没有生成成功"
        case .unavailable:
            return "图片已清理"
        }
    }

    init(id: String, url: String = "", mime: String = "", bytes: Int64 = 0,
         width: Int? = nil, height: Int? = nil, ratio: String? = nil, resolution: String? = nil,
         prompt: String? = nil, available: Bool = false, localStatus: Status? = nil, localError: String? = nil) {
        self.id = id
        self.url = url
        self.mime = mime
        self.bytes = bytes
        self.width = width
        self.height = height
        self.ratio = ratio
        self.resolution = resolution
        self.prompt = prompt
        self.available = available
        self.localStatus = localStatus
        self.localError = localError
    }

    enum CodingKeys: String, CodingKey {
        case id, url, mime, bytes, width, height, ratio, resolution, prompt, available
    }

    /// 按 id 合并：后到的覆盖，保持首次出现顺序。
    static func merge(_ base: [ImageCard], with incoming: [ImageCard]) -> [ImageCard] {
        var out = base
        for card in incoming {
            if let i = out.firstIndex(where: { $0.id == card.id }) {
                out[i] = card
            } else {
                out.append(card)
            }
        }
        return out
    }

    /// image_card 逐张进度：占位卡（pending:<tool_call_id>）原地换成真卡，没有占位就追加。
    static func replacingPending(_ list: [ImageCard], toolCallID: String?, card: ImageCard) -> [ImageCard] {
        let pendingID = toolCallID.map { "pending:\($0)" }
        if let i = list.firstIndex(where: { $0.id == card.id || ($0.id == pendingID) }) {
            var out = list
            out[i] = card
            return out
        }
        return list + [card]
    }

    /// tool_result 确认：成功用权威卡片替换占位；失败把占位标成 error。
    static func applyingToolResult(_ list: [ImageCard], toolCallID: String?, success: Bool,
                                   cards: [ImageCard]?, error: String?) -> [ImageCard] {
        guard let toolCallID, let at = list.firstIndex(where: { $0.id == "pending:\(toolCallID)" }) else {
            if success, let cards, !cards.isEmpty {
                return merge(list, with: cards)
            }
            return list
        }
        var out = list
        if success, let cards, !cards.isEmpty {
            out.remove(at: at)
            out.insert(contentsOf: cards, at: at)
            return out
        }
        // 成功但没有卡片属于契约漂移：不能把 spinner 留到 done。
        out[at].localStatus = .error
        out[at].localError = success ? "未收到图片" : (error ?? "生成失败")
        return out
    }

    /// done 收尾：服务端列表为准，但保留本地失败卡（否则失败一闪就没）；同 id 时服务端赢。
    static func forDone(_ streaming: [ImageCard], server: [ImageCard]) -> [ImageCard] {
        let errors = streaming.filter { $0.status == .error }
        var base = server.isEmpty ? streaming.filter { $0.status != .error } : server
        for card in errors where !base.contains(where: { $0.id == card.id }) {
            base.append(card)
        }
        return base
    }

    /// 停止 / 出错：把还在转的卡标成失败，别留 spinner。
    static func markGeneratingAsError(_ list: [ImageCard], message: String) -> [ImageCard] {
        list.map { card in
            guard card.status == .generating else { return card }
            var out = card
            out.localStatus = .error
            out.localError = message
            return out
        }
    }
}

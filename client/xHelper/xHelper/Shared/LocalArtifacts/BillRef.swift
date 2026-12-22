import Foundation

/// 一笔账单在聊天卡片里的轻量引用（只存展示需要的字段，可本地落盘）。
/// 由 `BillArtifactProducer` 从 `bookkeeping.create_bill` / `update_bill` / `push_card` 的 tool_result 构造。
struct BillRef: Identifiable, Equatable, Codable, Hashable {
    let id: String
    /// 一级/二级拼好的分类；两级都空时为空串。
    var category: String
    var item: String
    var amount: Double

    var categoryTitle: String { category.isEmpty ? "未分类" : category }

    var subtitle: String { item.isEmpty ? amountText : "\(item) · \(amountText)" }

    /// 金额按账单原值显示：千分位、最多两位小数、去掉尾随 0。
    /// 不复用 `SidebarHomeFormat.money`（那个是整数口径，会把 ¥28.50 显示成 ¥29）。
    var amountText: String {
        guard amount.isFinite else { return "—" }
        let f = NumberFormatter()
        f.locale = Locale(identifier: "en_US_POSIX")
        f.numberStyle = .decimal
        f.usesGroupingSeparator = true
        f.groupingSeparator = ","
        f.decimalSeparator = "."
        f.maximumFractionDigits = 2
        f.minimumFractionDigits = 0
        f.roundingMode = .halfUp
        return "¥" + (f.string(from: NSNumber(value: amount)) ?? "\(amount)")
    }
}

/// `bookkeeping.create_bill` / `update_bill` / `push_card` 结果 → BillRef。
/// 只认写操作与主动推送；data（服务端卡片字段）优先，args 兜底。
enum BillArtifactProducer {
    static func ref(function: String, args: [String: Any], data: [String: Any]?) -> BillRef? {
        guard function == "create_bill" || function == "update_bill" || function == "push_card" else { return nil }
        guard let id = data?["id"] as? String, !id.isEmpty else { return nil }

        let category1 = string(data?["category1"]) ?? string(args["category1"]) ?? ""
        let category2 = string(data?["category2"]) ?? string(args["category2"]) ?? ""
        let category = [category1, category2]
            .filter { !$0.isEmpty }
            .joined(separator: "/")
        let item = string(data?["item"]) ?? string(args["item"]) ?? ""
        let amount = number(data?["amount"]) ?? number(args["amount"]) ?? 0
        return BillRef(id: id, category: category, item: item, amount: amount)
    }

    private static func string(_ value: Any?) -> String? {
        value as? String
    }

    private static func number(_ value: Any?) -> Double? {
        (value as? NSNumber)?.doubleValue
    }
}

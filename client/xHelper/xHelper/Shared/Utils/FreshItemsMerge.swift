import Foundation

/// 右栏「轮末增量」用的纯合并逻辑：按 id 去重、保持顺序。
/// 抽成独立文件（无 SwiftUI / 网络依赖）是为了用 `swift test` 钉住翻页与合并的边界。
enum FreshItemsMerge {
    /// `incoming` 里 `existing` 没有的项：保持 incoming 顺序，自身重复只留第一次。
    static func unseen<Item: Identifiable>(_ incoming: [Item], existing: [Item]) -> [Item]
    where Item.ID == String {
        var known = Set(existing.map(\.id))
        var result: [Item] = []
        result.reserveCapacity(incoming.count)
        for item in incoming where known.insert(item.id).inserted {
            result.append(item)
        }
        return result
    }

    /// 新项放最前 + 旧列表，整体按 id 去重（先出现者胜）。
    static func merged<Item: Identifiable>(new: [Item], into existing: [Item]) -> [Item]
    where Item.ID == String {
        unseen(new, existing: existing) + existing
    }

    /// 删掉已加载的 `deletedCount` 张后，服务端后续行整体前移，分页游标要跟着回退。
    /// 不会退到负数；`deletedCount <= 0` 时不动。
    static func rewind(offset: Int, deletedCount: Int) -> Int {
        max(0, offset - max(0, deletedCount))
    }
}

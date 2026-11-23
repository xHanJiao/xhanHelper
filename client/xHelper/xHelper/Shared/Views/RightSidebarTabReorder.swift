import CoreGraphics

/// 右栏 tab 拖拽重排的纯逻辑（SwiftPM `RightSidebarTabReorderCore` 覆盖）。
enum RightSidebarTabReorder {
    /// 指针 x 落在哪条插入缝：返回 0…orderedIDs.count。
    /// 以每颗 chip 的中线为界——左半 → 插到它前面，右半 → 后面。
    static func slot(atX x: CGFloat, orderedIDs: [String], frames: [String: CGRect]) -> Int {
        var slot = 0
        for id in orderedIDs {
            guard let frame = frames[id] else { continue }
            if x >= frame.midX { slot += 1 }
        }
        return slot
    }

    /// 原始插槽（相对拖拽前的顺序）→ 移除拖拽项后的插入下标。
    static func insertionIndex(rawSlot: Int, removingIndex: Int, remainingCount: Int) -> Int {
        let shifted = rawSlot > removingIndex ? rawSlot - 1 : rawSlot
        return min(max(shifted, 0), remainingCount)
    }
}

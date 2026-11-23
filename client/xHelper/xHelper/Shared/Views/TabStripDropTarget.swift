import SwiftUI
import UniformTypeIdentifiers

/// 把整条 tab 条变成一个 drop 区：按落点 x 算插入槽，拖拽中画插入线。
/// 芯片侧挂 `.tabReorderFrame(id:space:)`，坐标空间与这里的 `space` 同名。
struct TabStripDropModifier: ViewModifier {
    let space: String
    let orderedIDs: [String]
    let onMove: (_ id: String, _ slot: Int) -> Void

    @State private var frames: [String: CGRect] = [:]
    @State private var dropSlot: Int?

    func body(content: Content) -> some View {
        content
            .coordinateSpace(name: space)
            .onPreferenceChange(TabChipFramesKey.self) { frames = $0 }
            .onDrop(of: [.text], delegate: TabStripDropDelegate(
                orderedIDs: orderedIDs,
                frames: frames,
                dropSlot: $dropSlot,
                onMove: onMove
            ))
            .overlay(alignment: .leading) {
                if let x = indicatorX {
                    Capsule()
                        .fill(Color("appAccent"))
                        .frame(width: 2, height: 20)
                        .offset(x: x - 1)
                        .allowsHitTesting(false)
                        .animation(.easeOut(duration: 0.1), value: x)
                }
            }
    }

    private var indicatorX: CGFloat? {
        guard let dropSlot, let first = orderedIDs.first, let last = orderedIDs.last,
              let firstFrame = frames[first], let lastFrame = frames[last]
        else { return nil }
        if dropSlot <= 0 { return firstFrame.minX - 3 }
        if dropSlot >= orderedIDs.count { return lastFrame.maxX + 3 }
        guard let frame = frames[orderedIDs[dropSlot]] else { return nil }
        return frame.minX - 3
    }
}

private struct TabChipFramesKey: PreferenceKey {
    static var defaultValue: [String: CGRect] { [:] }
    static func reduce(value: inout [String: CGRect], nextValue: () -> [String: CGRect]) {
        value.merge(nextValue()) { _, new in new }
    }
}

private struct TabStripDropDelegate: DropDelegate {
    let orderedIDs: [String]
    let frames: [String: CGRect]
    @Binding var dropSlot: Int?
    let onMove: (_ id: String, _ slot: Int) -> Void

    func dropUpdated(info: DropInfo) -> DropProposal? {
        dropSlot = RightSidebarTabReorder.slot(atX: info.location.x, orderedIDs: orderedIDs, frames: frames)
        return DropProposal(operation: .move)
    }

    func dropExited(info: DropInfo) {
        dropSlot = nil
    }

    func performDrop(info: DropInfo) -> Bool {
        let slot = RightSidebarTabReorder.slot(atX: info.location.x, orderedIDs: orderedIDs, frames: frames)
        dropSlot = nil
        guard let provider = info.itemProviders(for: [.text]).first else { return false }
        loadDraggedID(from: provider) { id in
            Task { @MainActor in
                guard let id else {
                    LogBuffer.shared.error("tab drop: 解析拖拽 payload 失败")
                    return
                }
                onMove(id, slot)
            }
        }
        return true
    }

    /// `.draggable(String)` 的 provider 在不同系统上可能以 NSString 对象或纯文本 data 暴露，两条都试。
    private func loadDraggedID(from provider: NSItemProvider, completion: @escaping (String?) -> Void) {
        func tryData(_ types: [String]) {
            guard let type = types.first else {
                completion(nil)
                return
            }
            provider.loadDataRepresentation(forTypeIdentifier: type) { data, _ in
                if let data, let id = String(data: data, encoding: .utf8) {
                    completion(id)
                } else {
                    tryData(Array(types.dropFirst()))
                }
            }
        }
        provider.loadObject(ofClass: NSString.self) { object, _ in
            if let id = object as? String {
                completion(id)
            } else {
                tryData([UTType.plainText.identifier, UTType.utf8PlainText.identifier])
            }
        }
    }
}

extension View {
    func tabStripDropTarget(
        space: String,
        orderedIDs: [String],
        onMove: @escaping (_ id: String, _ slot: Int) -> Void
    ) -> some View {
        modifier(TabStripDropModifier(space: space, orderedIDs: orderedIDs, onMove: onMove))
    }

    func tabReorderFrame(id: String, space: String) -> some View {
        background {
            GeometryReader { proxy in
                Color.clear.preference(
                    key: TabChipFramesKey.self,
                    value: [id: proxy.frame(in: .named(space))]
                )
            }
        }
    }
}

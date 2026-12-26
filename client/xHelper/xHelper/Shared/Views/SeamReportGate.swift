import CoreGraphics

/// 中缝坐标上报闸门：只允许每个 id 的最新上报落地（docs/bugs/103）。
/// SwiftUI 的 geometry 回调里不能同步发布（094），写入要延后一拍；
/// 延后期间可能又来了新上报，落地时必须复查，否则过渡坐标会反超最终坐标。
struct SeamReportGate {
    private var latest: [String: CGFloat] = [:]

    /// 记下最新上报坐标（调用方保证主线程）。
    mutating func record(id: String, x: CGFloat) {
        latest[id] = x
    }

    /// 异步落地前检查：这次上报仍是该 id 的最新值，且与已发布位置确实不同才值得写。
    func shouldPublish(id: String, x: CGFloat, published: CGFloat?) -> Bool {
        guard let latest = latest[id], abs(latest - x) <= 0.5 else { return false }
        guard let published else { return true }
        return abs(published - x) > 0.5
    }
}

import SwiftUI

/// 首页问候区：「中午好」+ 下面一行「备忘 / 图片 / 本月支出」。
/// 右上日期已删（2026-11-13 用户拍板）——卡里的每行都自带相对时间，右上再压一个绝对日期只是噪音。
///
/// 独立成视图是为了能离屏出图对比字号与间距（`scripts/snapshot-homecards.sh`），
/// 尺寸参数默认值就是线上取值，出图脚本显式传别的值来对比档位。
struct HomeGreetingView: View {
    let now: Date
    var pendingReminders: Int?
    var images: Int?
    var monthSpend: Double?
    /// 主动任务待查看条数 > 0 时，首页统计行首位由「备忘」替换为可点击的「待查看 N」。
    var proactivePendingCount: Int = 0
    var titleSize: CGFloat = HomeGreetingView.titleSize
    var statsSize: CGFloat = HomeGreetingView.statsSize
    var spacing: CGFloat = HomeGreetingView.spacing
    var onStatsTap: () -> Void = {}

    /// 线上取值（2026-11-13 用户拍板）：问候语 23、今日行 13、两块间距 8。
    /// 19/12.5/6 时头部被六张 164 高的卡压住，读起来像页眉而不是首页标题。
    static let titleSize: CGFloat = 23
    static let statsSize: CGFloat = 13
    static let spacing: CGFloat = 8

    var body: some View {
        VStack(alignment: .leading, spacing: spacing) {
            Text(SidebarHomeFormat.greeting(hour: Calendar.current.component(.hour, from: now)))
                .font(.system(size: titleSize, weight: .semibold))
                .accessibilityIdentifier("home.greeting")

            Button(action: onStatsTap) {
                todayLine
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help(proactivePendingCount > 0 ? "查看待查看的主动任务结果" : "查看备忘")
            .accessibilityIdentifier("home.stats")
        }
    }

    /// 今日行：待查看（有主动任务 pending 时替代备忘）/ 备忘 / 图片 / 本月支出。任一路取不到就显示 `—`。
    /// 整行可点进对应面板（有 pending → 打开待查看会话；否则进备忘面板）——避免「有数字无入口」。
    /// 用 HStack 而不是 `Text + Text`（macOS 26 已废弃 `+`）。
    private var todayLine: some View {
        HStack(spacing: 7) {
            if proactivePendingCount > 0 {
                todayItem("待查看", "\(proactivePendingCount)")
            } else {
                todayItem("备忘", pendingReminders.map(String.init))
            }
            separatorDot
            todayItem("图片", images.map(String.init))
            separatorDot
            todayItem("本月支出", monthSpend.map(SidebarHomeFormat.money))
        }
        .font(.system(size: statsSize))
        .foregroundColor(.secondary)
        .lineLimit(1)
        .minimumScaleFactor(0.9)
    }

    private func todayItem(_ label: String, _ value: String?) -> some View {
        HStack(spacing: 4) {
            Text(label)
            Text(value ?? "—")
                .fontWeight(.semibold)
                .foregroundColor(XHColor.assistantText)
                .monospacedDigit()
        }
    }

    private var separatorDot: some View {
        Text("·")
            .foregroundColor(Color.primary.opacity(0.35))
    }
}

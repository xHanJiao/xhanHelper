import Foundation
import UserNotifications
import Combine
#if os(macOS)
import AppKit
#endif

@MainActor
class NotificationManager: ObservableObject {

    static let shared = NotificationManager()

    @Published var isAuthorized = false
    /// 主动任务/主动发现用的系统通知授权状态（设置页与通知卡底部提示读取）。
    @Published private(set) var proactiveAuthState: ProactiveNotifyAuthState = .notDetermined
    /// 本 App 运行内已提示过的投递 id（重启后清空 → 仍 pending 的再提示一次）。
    private var notifiedProactiveDeliveryIDs = Set<String>()
    private var logProactivePermissionDenied = true

    private static func mapAuthState(_ status: UNAuthorizationStatus) -> ProactiveNotifyAuthState {
        switch status {
        case .authorized, .provisional:
            return .authorized
        case .denied:
            return .denied
        case .notDetermined:
            return .notDetermined
        @unknown default:
            return .denied
        }
    }

    func refreshProactiveAuthState() async {
        let settings = await UNUserNotificationCenter.current().notificationSettings()
        let state = Self.mapAuthState(settings.authorizationStatus)
        proactiveAuthState = state
        isAuthorized = state == .authorized
    }

    /// 仅在尚未决定时弹系统权限框；已拒绝直接返回 false（不能再弹，只能引导去系统设置）。
    func requestProactiveAuthorizationIfNeeded() async -> Bool {
        // UI 测试实例不弹系统权限框，避免卡住既有用例。
        if LocalPaths.instanceSlug != nil { return false }
        await refreshProactiveAuthState()
        guard proactiveAuthState == .notDetermined else {
            return proactiveAuthState == .authorized
        }
        return await requestAuthorization()
    }

    func requestAuthorization() async -> Bool {
        let center = UNUserNotificationCenter.current()
        let settings = await center.notificationSettings()
        proactiveAuthState = Self.mapAuthState(settings.authorizationStatus)
        guard settings.authorizationStatus == .notDetermined else {
            isAuthorized = proactiveAuthState == .authorized
            return isAuthorized
        }
        do {
            let granted = try await center.requestAuthorization(options: [.alert, .sound, .badge])
            isAuthorized = granted
            proactiveAuthState = granted ? .authorized : .denied
            LogBuffer.shared.info("[Reminder] notification permission: \(granted ? "granted" : "denied")")
            return granted
        } catch {
            LogBuffer.shared.error("[Reminder] requestAuthorization error: \(error)")
            await refreshProactiveAuthState()
            return false
        }
    }

    /// - Parameters:
    ///   - pending: 服务端返回的 pending 提醒（一次一页）
    ///   - total: 服务端总数；`total > pending.count` 说明这一页被截断了，此时**不许**按「不在本页」删东西
    func syncWithServer(pending: [Reminder], total: Int) async {
        // 先试日历：能写进日历的不再排本地通知（闹钟响在日历上，事件通过 iCloud 同步到手机）
        //
        // shortcut: 镜像只在 macOS 做。将来真上 iOS 客户端时，iOS 会为同一条提醒再排一次本地通知，
        // 与已同步过去的日历闹钟双响；届时要靠事件备注里的 [xhanhelper:<reminder_id>] 反查去重。
        let truncated = total > pending.count
        var toNotify = pending
        var mirroredIDs = Set<String>()
        #if os(macOS)
        let outcome = await ReminderCalendarMirror.shared.mirror(pending: pending, total: total)
        toNotify = outcome.toNotify
        mirroredIDs = outcome.mirroredIDs
        #endif

        if !toNotify.isEmpty {
            _ = await requestAuthorization()
        }

        let center = UNUserNotificationCenter.current()
        let localIds = Set((await center.pendingNotificationRequests()).map(\.identifier))
        let now = Date()
        let isoFormatter = ISO8601DateFormatter()

        let eligible = toNotify.filter { reminder in
            guard reminder.isPending, !reminder.isGenerating else { return false }
            guard !reminder.notificationBody.isEmpty else {
                LogBuffer.shared.diag("[Reminder] 正文还没生成，本轮不排通知 id=\(reminder.id)")
                return false
            }
            guard let deadline = isoFormatter.date(from: reminder.deadline), deadline > now else { return false }
            return true
        }
        // 排布规则（含「已镜像不排」「截断不撤」）在 `CalendarCore.notificationPlan`，有单测
        let plan = CalendarCore.notificationPlan(
            localIDs: localIds,
            pendingIDs: toNotify.map(\.id),
            eligible: eligible.map(\.id),
            mirrored: mirroredIDs,
            truncated: truncated)

        if !plan.toRemove.isEmpty {
            center.removePendingNotificationRequests(withIdentifiers: plan.toRemove)
        }
        // offset 分页 + created_at DESC 时，两页之间新建提醒会让边界项重复 → 必须去重，否则会 trap
        let byID = Dictionary(toNotify.map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })
        for id in plan.toSchedule {
            guard let reminder = byID[id] else { continue }
            schedule(reminder: reminder)
        }
    }

    private func schedule(reminder: Reminder) {
        let isoFormatter = ISO8601DateFormatter()
        guard let deadline = isoFormatter.date(from: reminder.deadline) else {
            LogBuffer.shared.error("[Reminder] schedule: bad deadline for \(reminder.id)")
            return
        }

        let content = UNMutableNotificationContent()
        content.title = reminder.notificationTitle.isEmpty ? "辽辽提醒" : reminder.notificationTitle
        content.body = reminder.notificationBody
        content.sound = .default
        content.userInfo = ["reminder_id": reminder.id]

        let components = Calendar.current.dateComponents([.year, .month, .day, .hour, .minute], from: deadline)
        let trigger = UNCalendarNotificationTrigger(dateMatching: components, repeats: false)

        let request = UNNotificationRequest(identifier: reminder.id, content: content, trigger: trigger)
        UNUserNotificationCenter.current().add(request) { error in
            if let error = error {
                DispatchQueue.main.async {
                    LogBuffer.shared.error("[Reminder] schedule failed: id=\(reminder.id) \(error)")
                }
            }
        }
    }

    /// 主动任务投递通知：仅新出现 pending 提示；单条单发、多条合并一条；正文摘要级脱敏截断。
    /// 通知权限被拒/未开启时只记日志，pending 仍会由 `ProactivePendingCenter` 走应用内通知卡与待查看入口。
    func syncProactiveDeliveries(items: [ProactiveDeliveryItem]) async {
        await refreshProactiveAuthState()
        guard let plan = ProactiveNotificationPlanner.plan(newItems: items, alreadyNotified: notifiedProactiveDeliveryIDs) else { return }
        let granted = await requestProactiveAuthorizationIfNeeded()
        guard granted else {
            if logProactivePermissionDenied {
                logProactivePermissionDenied = false
                LogBuffer.shared.info("[Proactive] notification permission denied; pending kept for in-app cards")
            }
            return
        }
        logProactivePermissionDenied = true
        let content = UNMutableNotificationContent()
        content.title = plan.title
        content.body = plan.body
        content.sound = .default
        content.userInfo = ["proactive_delivery_ids": plan.deliveryIDs]
        let request = UNNotificationRequest(identifier: plan.identifier, content: content, trigger: nil)
        do {
            try await UNUserNotificationCenter.current().add(request)
            notifiedProactiveDeliveryIDs.formUnion(plan.deliveryIDs)
        } catch {
            LogBuffer.shared.error("[Proactive] schedule notification failed: \(error)")
        }
    }

    /// 立即发一条系统通知（子任务需要用户介入：ask_user / 浏览器手递手）。
    /// 与定时提醒无关，故用静态方法、不依赖实例；identifier 随机避免互相覆盖。
    static func notifyUserIntervention(message: String) {
        #if os(macOS)
        let content = UNMutableNotificationContent()
        content.title = "子任务需要你"
        content.body = message
        content.sound = .default
        let request = UNNotificationRequest(identifier: "ask_user_\(UUID().uuidString)", content: content, trigger: nil)
        UNUserNotificationCenter.current().add(request) { _ in }
        #endif
    }
}

#if os(macOS)
/// 通知权限已拒绝时无法再次弹系统框，只能深链到系统通知设置。
enum ProactiveSystemSettings {
    private static let urls = [
        "x-apple.systempreferences:com.apple.Notifications-Settings.extension",
        "x-apple.systempreferences:com.apple.preference.notifications",
    ]

    @MainActor
    static func openNotificationSettings() {
        LogBuffer.shared.info("[Proactive] open notification settings tapped")
        for raw in urls {
            guard let url = URL(string: raw) else {
                LogBuffer.shared.warning("[Proactive] notification settings URL invalid: \(raw)")
                continue
            }
            if NSWorkspace.shared.open(url) {
                LogBuffer.shared.info("[Proactive] opened notification settings via \(raw)")
                return
            }
            LogBuffer.shared.warning("[Proactive] open notification settings failed: \(raw)")
        }
        if let appURL = NSWorkspace.shared.urlForApplication(withBundleIdentifier: "com.apple.systempreferences"),
           NSWorkspace.shared.open(appURL) {
            LogBuffer.shared.info("[Proactive] opened System Settings fallback")
            return
        }
        LogBuffer.shared.error("[Proactive] unable to open notification settings")
    }
}
#endif

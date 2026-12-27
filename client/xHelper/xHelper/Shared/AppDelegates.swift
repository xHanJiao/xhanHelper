import Foundation
import UserNotifications
#if os(macOS)
import AppKit
#endif

extension Notification.Name {
    static let reminderTapped = Notification.Name("ReminderTapped")
    static let remindersSyncTriggered = Notification.Name("RemindersSyncTriggered")
    /// 主动任务投递通知点击：userInfo["proactive_delivery_ids"] = [String]。
    static let proactiveDeliveryTapped = Notification.Name("ProactiveDeliveryTapped")
    /// 图片库上传/删除成功：首页图片卡据此失效 60s 缓存，别让已删的行还留在首页。
    static let imagesChanged = Notification.Name("ImagesChanged")
}

/// 在 App.init() 中调用 register() 注册 UNUserNotificationCenter delegate。
/// 必须在任何 view 或 scene 创建之前执行，确保冷启动点通知时 delegate 已就位。
final class NotificationDelegateRegistrar: NSObject, UNUserNotificationCenterDelegate {

    private static var instance: NotificationDelegateRegistrar?

    static func register() {
        let d = NotificationDelegateRegistrar()
        instance = d
        UNUserNotificationCenter.current().delegate = d
        LogBuffer.shared.info("[Reminder] UNUserNotificationCenter delegate registered")
    }

    func userNotificationCenter(_ center: UNUserNotificationCenter,
                                 didReceive response: UNNotificationResponse,
                                 withCompletionHandler completionHandler: @escaping () -> Void) {
        let userInfo = response.notification.request.content.userInfo
        if let ids = userInfo["proactive_delivery_ids"] as? [String], !ids.isEmpty {
            LogBuffer.shared.info("[Proactive] tap: received \(ids.count) delivery id(s)")
            // 冷启动/未登录也先入内存队列（ContentView 尚未挂载时不会丢点击）
            Task { @MainActor in
                ProactiveTapCoordinator.shared.enqueue(ids)
                NotificationCenter.default.post(
                    name: .proactiveDeliveryTapped,
                    object: nil,
                    userInfo: ["proactive_delivery_ids": ids]
                )
            }
            completionHandler()
            return
        }
        let reminderId = userInfo["reminder_id"] as? String
        LogBuffer.shared.info("[Reminder] tap: received reminder_id=\(reminderId ?? "nil")")
        NotificationCenter.default.post(
            name: .reminderTapped,
            object: nil,
            userInfo: ["reminder_id": reminderId as Any]
        )
        completionHandler()
    }

    func userNotificationCenter(_ center: UNUserNotificationCenter,
                                 willPresent notification: UNNotification,
                                 withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void) {
        #if os(macOS)
        // 主动任务投递：App 在前台且有可见窗口时由应用内通知卡展示，避免与系统 banner 双重提醒；
        // 其余通知（提醒等）保持原行为。
        if notification.request.content.userInfo["proactive_delivery_ids"] != nil,
           NSApp.isActive,
           let window = AppDelegate.primaryWindow,
           window.isVisible,
           !window.isMiniaturized {
            completionHandler([])
            return
        }
        #endif
        completionHandler([.banner, .sound])
    }
}

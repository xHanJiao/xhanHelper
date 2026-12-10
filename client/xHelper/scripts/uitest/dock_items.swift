import AppKit
import ApplicationServices

// 打印 Dock 每一项的 AX 索引 / 标题 / URL / 是否在运行（JSON）。
// 同一条 app 路径可能同时跑 dev 与测试实例，只有 AXURL + 运行状态能区分。

func attr(_ element: AXUIElement, _ name: String) -> CFTypeRef? {
    var value: CFTypeRef?
    guard AXUIElementCopyAttributeValue(element, name as CFString, &value) == .success else {
        return nil
    }
    return value
}

guard let dock = NSRunningApplication.runningApplications(withBundleIdentifier: "com.apple.dock").first else {
    FileHandle.standardError.write(Data("找不到 Dock 进程\n".utf8))
    exit(1)
}

let app = AXUIElementCreateApplication(dock.processIdentifier)
guard let children = attr(app, kAXChildrenAttribute) as? [AXUIElement] else {
    FileHandle.standardError.write(Data("读不到 Dock 的 AX 子元素\n".utf8))
    exit(1)
}

var items: [[String: Any]] = []
for child in children {
    guard let role = attr(child, kAXRoleAttribute) as? String,
          role == (kAXListRole as String),
          let listItems = attr(child, kAXChildrenAttribute) as? [AXUIElement] else {
        continue
    }
    for (index, item) in listItems.enumerated() {
        let title = attr(item, kAXTitleAttribute) as? String ?? ""
        let url = (attr(item, kAXURLAttribute) as? NSURL)?.path ?? ""
        let running = attr(item, kAXIsApplicationRunningAttribute) as? Bool ?? false
        items.append(["index": index, "title": title, "url": url, "running": running])
    }
}

do {
    let data = try JSONSerialization.data(withJSONObject: items, options: [.sortedKeys])
    print(String(decoding: data, as: UTF8.self))
} catch {
    FileHandle.standardError.write(Data("Dock 项序列化失败：\(error)\n".utf8))
    exit(1)
}

// MCP 管理面板离屏渲染自检 —— 把真视图（MCPSettingsView / MCPServerFormView / MCPImportView）
// 渲成 PNG，用来定排布 / 信息密度 / 截断，不做 HTML 预览。
//
// 跟 `snapshot-homecards.sh` 同款路子：actool 编一份 Assets.car 塞进最小 .app 再跑
// （Color("appAccent") 这类 token 靠 asset catalog 解析，裸可执行文件会渲成透明）。
// sheet 外壳（标题栏 + 圆角 + 关闭按钮）只为本图示意，真实外壳由 SwiftUI .sheet 提供。
//
// 用法：client/xHelper/scripts/snapshot-mcp-settings.sh [输出目录]
//       默认 $TMPDIR/mcp-settings-snapshot
//
// 只信**布局 / token**：离屏渲染的 `.regularMaterial` 材质不可信；最终观感以 Xcode 真机为准。

import SwiftUI
import AppKit

// MARK: - sheet 外壳（仅预览示意）

private struct SheetPreview<Content: View>: View {
    let title: String
    let width: CGFloat
    let height: CGFloat
    private let content: () -> Content

    init(title: String, width: CGFloat, height: CGFloat, @ViewBuilder content: @escaping () -> Content) {
        self.title = title
        self.width = width
        self.height = height
        self.content = content
    }

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 8) {
                Text(title)
                    .font(.system(size: 13, weight: .semibold))
                Spacer(minLength: 0)
                Button("关闭") {}
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                    .disabled(true)
            }
            .padding(.horizontal, 16)
            .padding(.vertical, 9)
            .background(Color(nsColor: .windowBackgroundColor))
            Divider()
            content()
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
        .frame(width: width, height: height)
        .background(Color(nsColor: .windowBackgroundColor))
        .clipShape(RoundedRectangle(cornerRadius: 12, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(.primary.opacity(0.14), lineWidth: 0.5)
        )
    }
}

// MARK: - 出图

private struct Shot {
    let name: String
    let title: String
    let size: CGSize
    let make: () -> AnyView
}

private let samples = MCPSettingsPreviewSamples.self

private func shot(
    _ name: String,
    title: String,
    width: CGFloat,
    height: CGFloat,
    @ViewBuilder content: @escaping () -> some View
) -> Shot {
    Shot(name: name, title: title, size: CGSize(width: width, height: height)) {
        AnyView(
            SheetPreview(title: title, width: width, height: height) {
                content()
            }
        )
    }
}

private let shots: [Shot] = [
    shot("01-列表-多状态", title: "MCP 服务", width: 620, height: 640) {
        MCPSettingsView(services: samples.mixedServices)
    },
    shot("02-列表-空态", title: "MCP 服务", width: 620, height: 640) {
        MCPSettingsView(services: [])
    },
    shot("03-展开-就绪与错误", title: "MCP 服务", width: 620, height: 640) {
        MCPSettingsView(
            services: [samples.filesystem, samples.browser],
            initiallyExpanded: ["filesystem", "browser"],
            initiallyRevealedEnv: ["filesystem::NODE_OPTIONS"]
        )
    },
    shot("04-横幅-配置损坏", title: "MCP 服务", width: 620, height: 640) {
        MCPSettingsView(
            services: [samples.filesystem, samples.notes],
            banner: samples.loadErrorBanner
        )
    },
    shot("05-只读-版本过高", title: "MCP 服务", width: 620, height: 640) {
        MCPSettingsView(
            services: [samples.filesystem, samples.weather],
            banner: samples.versionTooHighBanner,
            readOnly: true
        )
    },
    shot("06-筛选-多服务", title: "MCP 服务", width: 620, height: 640) {
        MCPSettingsView(
            services: samples.manyServices,
            initialFilterText: "file"
        )
    },
    shot("07-表单-添加-成功", title: "添加 MCP", width: 520, height: 480) {
        MCPServerFormView(
            mode: .add,
            seed: samples.formAddSeed,
            result: .success(toolCount: 4),
            onImportJSON: {}
        )
    },
    shot("08-表单-编辑-全字段", title: "编辑 MCP", width: 520, height: 960) {
        MCPServerFormView(
            mode: .edit,
            seed: samples.formEditSeed,
            result: .failure("spawn npx ENOENT"),
            advancedExpanded: true
        )
    },
    shot("09-表单-名称校验", title: "添加 MCP", width: 520, height: 480) {
        MCPServerFormView(
            mode: .add,
            seed: MCPServerFormView.Seed(
                name: "filesystem",
                command: "npx",
                argsText: "-y\n@modelcontextprotocol/server-filesystem",
                summary: "本地知识库",
                tools: samples.filesystemTools
            ),
            nameError: "已有同名服务，请换一个名称",
            onImportJSON: {}
        )
    },
    shot("10-JSON导入", title: "粘贴 JSON 配置", width: 520, height: 640) {
        MCPImportView(
            initialText: samples.importText,
            initialCandidates: samples.importCandidates
        )
    },
]

private func render(_ shot: Shot, dark: Bool, to dir: URL) -> Bool {
    let padding: CGFloat = 24
    let canvas = CGSize(width: shot.size.width + padding * 2, height: shot.size.height + padding * 2)

    let root = AnyView(
        ZStack {
            Color(nsColor: .underPageBackgroundColor)
            shot.make()
                .shadow(color: .black.opacity(dark ? 0.5 : 0.18), radius: 16, y: 8)
                .padding(padding)
        }
        .frame(width: canvas.width, height: canvas.height)
        .environment(\.colorScheme, dark ? .dark : .light)
    )

    let host = NSHostingView(rootView: root)
    host.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
    host.frame = NSRect(origin: .zero, size: canvas)
    host.layoutSubtreeIfNeeded()

    let scale: CGFloat = 2
    guard let rep = NSBitmapImageRep(
        bitmapDataPlanes: nil,
        pixelsWide: Int(canvas.width * scale),
        pixelsHigh: Int(canvas.height * scale),
        bitsPerSample: 8,
        samplesPerPixel: 4,
        hasAlpha: true,
        isPlanar: false,
        colorSpaceName: .deviceRGB,
        bytesPerRow: 0,
        bitsPerPixel: 0
    ) else {
        FileHandle.standardError.write(Data("建位图失败：\(shot.name)\n".utf8))
        return false
    }
    rep.size = canvas
    host.cacheDisplay(in: host.bounds, to: rep)

    guard let png = rep.representation(using: .png, properties: [:]) else {
        FileHandle.standardError.write(Data("编码失败：\(shot.name)\n".utf8))
        return false
    }
    let suffix = dark ? "dark" : "light"
    let url = dir.appendingPathComponent("\(shot.name)-\(suffix).png")
    do {
        try png.write(to: url)
        print("✓ \(url.path)")
        return true
    } catch {
        FileHandle.standardError.write(Data("写盘失败 \(shot.name): \(error)\n".utf8))
        return false
    }
}

// MARK: - main

let outDir = URL(fileURLWithPath: CommandLine.arguments.count > 1
                 ? CommandLine.arguments[1]
                 : (NSTemporaryDirectory() + "mcp-settings-snapshot"))

do {
    try FileManager.default.createDirectory(at: outDir, withIntermediateDirectories: true)
} catch {
    FileHandle.standardError.write(Data("建目录失败: \(error)\n".utf8))
    exit(1)
}

let ok = MainActor.assumeIsolated { () -> Bool in
    var ok = true
    for shot in shots {
        for dark in [false, true] where !render(shot, dark: dark, to: outDir) {
            ok = false
        }
    }
    return ok
}
print("截图目录: \(outDir.path)")
exit(ok ? 0 : 1)

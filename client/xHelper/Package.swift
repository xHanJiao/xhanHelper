// swift-tools-version: 5.9
import PackageDescription

// FsCore — fs 工具的纯逻辑包（grep 解析/收集/格式化 + 敏感文件判定）。
// 与 app 共享同一份源文件（path 指向 xHelper/Shared/Tools），app 目标不受影响；
// 仅用于 agent 侧 swift test 自验纯逻辑，集成行为仍由用户在 Xcode 中验证。
let package = Package(
    name: "FsCore",
    platforms: [.macOS(.v13)],
    targets: [
        .target(
            name: "FsCore",
            path: "xHelper/Shared",
            sources: ["Tools/GrepParser.swift", "Tools/SensitiveFileBlocker.swift", "Tools/PDFTextCore.swift", "Tools/SubagentResultParser.swift", "Tools/ToolOutputStore.swift", "Tools/FsPath.swift", "Tools/AgentWorkspace.swift", "Tools/DirectoryAuthorizationManager.swift", "Tools/ShellCommandParser.swift", "Tools/ShellCommandDescriber.swift", "Tools/DiffRenderer.swift", "Tools/ToolConfirmPolicy.swift", "Tools/ToolsDataRoot.swift", "Tools/CalendarEventCore.swift", "Models/ShellRiskModels.swift", "Tools/CommandAuthorizationCore.swift", "Tools/CommandAuthorizationStore.swift", "Tools/ShellCommandPolicy.swift", "Tools/ShellDangerScanner.swift", "Tools/ShellScriptCollector.swift", "Tools/ShellToolSchemaCore.swift"]
        ),
        .testTarget(
            name: "FsCoreTests",
            dependencies: ["FsCore"],
            path: "Tests/FsCoreTests"
        ),
        .target(
            name: "ThumbRowLayout",
            path: "xHelper/Shared/Views",
            sources: ["ThumbRowLayout.swift"]
        ),
        .testTarget(
            name: "ThumbRowLayoutTests",
            dependencies: ["ThumbRowLayout"],
            path: "Tests/ThumbRowLayoutTests"
        ),
        // SeamReportGate — 中缝坐标上报闸门（最新上报才允许落地，防过渡坐标反超，docs/bugs/103）。
        .target(
            name: "SeamReportGate",
            path: "xHelper/Shared/Views",
            sources: ["SeamReportGate.swift"]
        ),
        .testTarget(
            name: "SeamReportGateTests",
            dependencies: ["SeamReportGate"],
            path: "Tests/SeamReportGateTests"
        ),
        // DocumentStaleGate — 「正文疑似过旧 → 自动拉一次新正文」的闸门（纯状态，无视图）。
        // 它是防死循环的那道闸，抽出来让 swift test 能覆盖（见 Tests/DocumentStaleGateTests）。
        .target(
            name: "DocumentStaleGate",
            path: "xHelper/Shared/Views",
            sources: ["DocumentStaleGate.swift"]
        ),
        .testTarget(
            name: "DocumentStaleGateTests",
            dependencies: ["DocumentStaleGate"],
            path: "Tests/DocumentStaleGateTests"
        ),
        // TopBarLayoutCore — 顶栏自适应降级的纯逻辑（按可用宽选档 + 各档内在宽）。
        // 与 app 共享同一份源文件（含 Layout 宽度常量）；视图只负责照档位渲染。
        .target(
            name: "TopBarLayoutCore",
            path: "xHelper/Shared",
            sources: ["Views/TopBarLayout.swift", "Views/LayoutConstants.swift"]
        ),
        .testTarget(
            name: "TopBarLayoutCoreTests",
            dependencies: ["TopBarLayoutCore"],
            path: "Tests/TopBarLayoutCoreTests"
        ),
        // OnboardingCore — 新手引导的纯逻辑：7 步数据、页序、首启判定；启动小贴士的数据与轮换。
        // 视图在 Shared/Views/OnboardingCoachView.swift、LaunchTipCard.swift，本 target 只编纯逻辑。
        .target(
            name: "OnboardingCore",
            path: "xHelper/Shared",
            sources: [
                "Views/OnboardingCoach.swift",
                "Views/LaunchTips.swift",
                "Services/LaunchTipsStore.swift",
            ]
        ),
        .testTarget(
            name: "OnboardingCoreTests",
            dependencies: ["OnboardingCore"],
            path: "Tests/OnboardingCoreTests"
        ),
        // LocalArtifactsCore — 本地产物管线（chart / 文档卡片…）的纯逻辑：
        // artifact 编解码 + producer + 重定位 + 按会话持久化。app 与测试共享同一份源文件。
        .target(
            name: "LocalArtifactsCore",
            path: "xHelper/Shared",
            sources: [
                "LocalArtifacts",
                "Models/LocalToolResultData.swift",
                "Models/ChartData.swift",
                "Services/LocalToolResultStore.swift",
            ]
        ),
        .testTarget(
            name: "LocalArtifactsCoreTests",
            dependencies: ["LocalArtifactsCore"],
            path: "Tests/LocalArtifactsCoreTests"
        ),
        // LocalBackendCore — 本地后端启动器的纯逻辑（密钥校验/env 拼装 + 退出原因归类 + 连通性探测请求构造）。
        .target(
            name: "LocalBackendCore",
            path: "xHelper/Shared",
            sources: ["Services/LocalBackendDiagnostics.swift", "Services/LocalSecrets.swift", "Services/LocalConnectionProbe.swift", "Services/LocalPaths.swift", "Services/LocalBackup.swift", "Services/TestInstance.swift"]
        ),
        .testTarget(
            name: "LocalBackendCoreTests",
            dependencies: ["LocalBackendCore"],
            path: "Tests/LocalBackendCoreTests"
        ),
        // ImageCompressorCore — 图片压缩的纯逻辑（降采样 + JPEG 编码），上传前压缩用。
        .target(
            name: "ImageCompressorCore",
            path: "xHelper/Shared",
            sources: ["Services/ImageCompressor.swift"]
        ),
        .testTarget(
            name: "ImageCompressorCoreTests",
            dependencies: ["ImageCompressorCore"],
            path: "Tests/ImageCompressorCoreTests"
        ),
        // SSELineDecoder 已并入 ChatWireCore（SSEClient 与切行/拼事件是同一层协议）。
        .testTarget(
            name: "SSELineDecoderCoreTests",
            dependencies: ["ChatWireCore"],
            path: "Tests/SSELineDecoderCoreTests"
        ),
        // ArtifactPolicyCore — 灵阅安全 HTML Profile v1 客户端纯逻辑（基线占位填充 / CSP 常量 /
        // 响应头元数据解析 / 导航白名单 / image 白名单 / 导入分流队列 / 缓存展示模式）。
        .target(
            name: "ArtifactPolicyCore",
            path: "xHelper/Shared",
            sources: [
                "Services/ArtifactHTMLPolicy.swift",
                "Models/ArtifactRef.swift",
                "Models/ImportModels.swift",
                "Services/ImportQueue.swift",
            ]
        ),
        .testTarget(
            name: "ArtifactPolicyCoreTests",
            dependencies: ["ArtifactPolicyCore"],
            path: "Tests/ArtifactPolicyCoreTests"
        ),
        // ArtifactHTMLCacheCore — 灵阅正文磁盘缓存（纯文件 IO，不依赖 SwiftUI/LogBuffer）。
        // 目录/上限/日志由调用方注入，测试用临时目录 + 小上限覆盖淘汰与清理。
        .target(
            name: "ArtifactHTMLCacheCore",
            path: "xHelper/Shared",
            sources: ["Services/ArtifactHTMLCache.swift"]
        ),
        .testTarget(
            name: "ArtifactHTMLCacheCoreTests",
            dependencies: ["ArtifactHTMLCacheCore"],
            path: "Tests/ArtifactHTMLCacheCoreTests"
        ),
        // ChatWireCore — 聊天线协议里可纯逻辑化的部分（tool_call/tool_result 配对规则、SSE 事件名映射）。
        // 服务端事件顺序不保证与调用顺序一致，配对必须按 id；事件名是两端契约。规则抽出来让 swift test 钉住。
        .target(
            name: "ChatWireCore",
            path: "xHelper/Shared",
            sources: [
                "ViewModels/ToolCallPairing.swift",
                "Models/StreamEvent.swift",
                "Services/SSELineDecoder.swift",
                // SSE 连接层：正常关闭但没终帧时要回调 onComplete（断线兜底的判定在这里）。
                "Services/SSEClient.swift",
                "Services/APIRequest.swift",
                "Services/ProactiveChatBody.swift",
            ]
        ),
        .testTarget(
            name: "ChatWireCoreTests",
            dependencies: ["ChatWireCore"],
            path: "Tests/ChatWireCoreTests"
        ),
        // NearFieldGateCore — 近场电平闸的纯判定（未门控帧 2s 窗中位数 vs 阈值）。
        // 「门控帧不算用户说话」「数据不足放行」这两条容易被改坏，抽出来让 swift test 钉住。
        .target(
            name: "NearFieldGateCore",
            path: "xHelper/Shared",
            sources: ["Services/NearFieldGate.swift"]
        ),
        .testTarget(
            name: "NearFieldGateCoreTests",
            dependencies: ["NearFieldGateCore"],
            path: "Tests/NearFieldGateCoreTests"
        ),
        // VoiceAudioLeaseCore — 音频设备所有权租约：采集独占 / 播放抢占 / 语音条 pin 多 owner。
        // 「谁在用麦克风」只有这一处真源，跨 owner 释放 VPIO 的坑由它挡（见 docs/bugs/063）。
        .target(
            name: "VoiceAudioLeaseCore",
            path: "xHelper/Shared",
            sources: ["Services/VoiceAudioLease.swift"]
        ),
        .testTarget(
            name: "VoiceAudioLeaseCoreTests",
            dependencies: ["VoiceAudioLeaseCore"],
            path: "Tests/VoiceAudioLeaseCoreTests"
        ),
        // SidebarHomeCore — 右栏首页的纯格式化逻辑（金额 / 相对时间 / 问候 / 当月起始）。
        // 「昨天」按日历天判定、10 万以上改万位，这些边界容易被改坏，抽出来让 swift test 钉住。
        .target(
            name: "SidebarHomeCore",
            path: "xHelper/Shared",
            sources: ["Views/SidebarHomeFormat.swift"]
        ),
        .testTarget(
            name: "SidebarHomeCoreTests",
            dependencies: ["SidebarHomeCore"],
            path: "Tests/SidebarHomeCoreTests"
        ),
        // BrowserEngineCore — 引擎判定（tab 粘性 / 视频白名单 / 显式指定 / opener 继承）。
        // 判定错一次就是"视频放不了 / 登录弹窗挂了"，边界用 swift test 钉住。
        .target(
            name: "BrowserEngineCore",
            path: "xHelper/Shared",
            sources: ["Services/BrowserEngineRouter.swift"]
        ),
        .testTarget(
            name: "BrowserEngineCoreTests",
            dependencies: ["BrowserEngineCore"],
            path: "Tests/BrowserEngineCoreTests"
        ),
        // BrowserControlCore — CEF 进程内 CDP 控制层的纯逻辑：键位表、CDP 参数/回包解析、
        // 点击坐标、isolated world 生命周期、Input.* 编排（可注入 transport / sleep / RNG）。
        .target(
            name: "BrowserControlCore",
            path: "xHelper/Shared",
            sources: ["Services/BrowserControl"]
        ),
        .testTarget(
            name: "BrowserControlCoreTests",
            dependencies: ["BrowserControlCore"],
            path: "Tests/BrowserControlCoreTests"
        ),
        // BrowserUserTabGrantCore — 用户标签写入授权 key 纯逻辑（按父对话 conversationId + tabId）。
        .target(
            name: "BrowserUserTabGrantCore",
            path: "xHelper/Shared",
            sources: ["Tools/BrowserUserTabGrant.swift"]
        ),
        .testTarget(
            name: "BrowserUserTabGrantCoreTests",
            dependencies: ["BrowserUserTabGrantCore"],
            path: "Tests/BrowserUserTabGrantCoreTests"
        ),
        // BrowserIncognitoPolicyCore — 无痕纯判定（不写历史 / 不提示历史建议 / 清缓存清哪个 store）。
        .target(
            name: "BrowserIncognitoPolicyCore",
            path: "xHelper/Shared",
            sources: ["Tools/BrowserIncognitoPolicy.swift"]
        ),
        .testTarget(
            name: "BrowserIncognitoPolicyCoreTests",
            dependencies: ["BrowserIncognitoPolicyCore"],
            path: "Tests/BrowserIncognitoPolicyCoreTests"
        ),
        // EpubCore — EPUB 导入内核：路径归一 + 系统 unzip 封装 + container/OPF/NCX/nav 解析
        // + `Books/` 的原子读写。纯本地、无网络，用 swift test 覆盖解析边界（DRM/固定版式/越界路径/无章节）。
        .target(
            name: "EpubCore",
            path: "xHelper/Shared",
            sources: ["Services/Epub"]
        ),
        .testTarget(
            name: "EpubCoreTests",
            dependencies: ["EpubCore"],
            path: "Tests/EpubParserTests"
        ),
        // RightSidebarRefreshCore — 右栏详情 tab 激活回源的纯逻辑（可见性 / 刷新 token / coalescer / 标题）。
        // 视图与 coordinator 只做 IO 与装配；判定边界用 swift test 钉住。
        .target(
            name: "RightSidebarRefreshCore",
            path: "xHelper/Shared",
            sources: ["Views/RightSidebarRefreshCore.swift"]
        ),
        .testTarget(
            name: "RightSidebarRefreshCoreTests",
            dependencies: ["RightSidebarRefreshCore"],
            path: "Tests/RightSidebarRefreshCoreTests"
        ),
        // RightSidebarTabReorderCore — 右栏 tab 拖拽的落点→插槽换算（指针中线判定 + 移除后偏移）。
        // 全条可投靠它，拖前/拖后差一位这类边界用 swift test 钉住。
        .target(
            name: "RightSidebarTabReorderCore",
            path: "xHelper/Shared",
            sources: ["Views/RightSidebarTabReorder.swift"]
        ),
        .testTarget(
            name: "RightSidebarTabReorderCoreTests",
            dependencies: ["RightSidebarTabReorderCore"],
            path: "Tests/RightSidebarTabReorderCoreTests"
        ),
        // DraftAutosaveCore — 聊天空白/按会话草稿的本地落盘（过期清理 / 超长拒存）。
        // 丢字是这个功能的唯一致命点，边界用 swift test 钉住。
        .target(
            name: "DraftAutosaveCore",
            path: "xHelper/Shared",
            sources: ["Services/DraftAutosaveStore.swift"]
        ),
        .testTarget(
            name: "DraftAutosaveStoreTests",
            dependencies: ["DraftAutosaveCore"],
            path: "Tests/DraftAutosaveStoreTests"
        ),
        // PromptHistoryCore — 输入框发送历史（UserDefaults 环形 + ↑/↓ 召回状态机）。
        // 去重/上限/回草稿这些边界容易被改坏，抽出来让 swift test 钉住。
        .target(
            name: "PromptHistoryCore",
            path: "xHelper/Shared",
            sources: ["Services/PromptHistory.swift"]
        ),
        .testTarget(
            name: "PromptHistoryCoreTests",
            dependencies: ["PromptHistoryCore"],
            path: "Tests/PromptHistoryCoreTests"
        ),
        // ImageUploadCore — 选图即传的并发闸（上限内直接放行，超出按先来后到唤醒）。
        .target(
            name: "ImageUploadCore",
            path: "xHelper/Shared",
            sources: ["Services/ImageUploadLimiter.swift"]
        ),
        .testTarget(
            name: "ImageUploadCoreTests",
            dependencies: ["ImageUploadCore"],
            path: "Tests/ImageUploadCoreTests"
        ),
        // ImageCardsCore — 生图卡片的解码与合并（逐张事件 / tool_result / done / 停止标失败）。
        // 卡片状态机是纯逻辑，用 swift test 钉住；视图与网络仍由真机验。
        .target(
            name: "ImageCardsCore",
            path: "xHelper/Shared",
            sources: ["Models/ImageCard.swift"]
        ),
        .testTarget(
            name: "ImageCardsCoreTests",
            dependencies: ["ImageCardsCore"],
            path: "Tests/ImageCardsCoreTests"
        ),
        // FreshItemsMergeCore — 右栏轮末「按 id 增量合并」的纯逻辑。
        // 合并顺序 / 去重 / 空列表是图片面板不跳页、不重复的关键，用 swift test 钉住。
        .target(
            name: "FreshItemsMergeCore",
            path: "xHelper/Shared",
            sources: ["Utils/FreshItemsMerge.swift"]
        ),
        .testTarget(
            name: "FreshItemsMergeCoreTests",
            dependencies: ["FreshItemsMergeCore"],
            path: "Tests/FreshItemsMergeCoreTests"
        ),
        // CompactTokensCore — 手动压缩后用 tokens_before/tokens_after 差值修正圆环的纯逻辑。
        .target(
            name: "CompactTokensCore",
            path: "xHelper/Shared",
            sources: ["ViewModels/CompactContextUpdate.swift"]
        ),
        .testTarget(
            name: "CompactTokensCoreTests",
            dependencies: ["CompactTokensCore"],
            path: "Tests/CompactTokensCoreTests"
        ),
        // WebViewAuthCore — 内嵌 WebView 的 HttpOnly Cookie 构造（与 XHWebViewAuth 同一源文件）。
        .target(
            name: "WebViewAuthCore",
            path: "xHelper/Shared",
            sources: ["Services/XHWebViewAuth.swift"]
        ),
        .testTarget(
            name: "WebViewAuthCoreTests",
            dependencies: ["WebViewAuthCore"],
            path: "Tests/WebViewAuthCoreTests"
        ),
        // CloudTokenStoreCore — Swift 云端登录 token 的 Keychain 存取 + 旧 UserDefaults 迁移策略（纯逻辑，注入假后端）。
        .target(
            name: "CloudTokenStoreCore",
            path: "xHelper/Shared",
            sources: ["Services/CloudTokenStore.swift"]
        ),
        .testTarget(
            name: "CloudTokenStoreCoreTests",
            dependencies: ["CloudTokenStoreCore"],
            path: "Tests/CloudTokenStoreCoreTests"
        ),
        // ForkRewindCore — Fork/Rewind 纯逻辑（标题/菜单可用性、请求路径/body、响应与 Conversation 扩展字段解码）。
        .target(
            name: "ForkRewindCore",
            path: "xHelper/Shared",
            sources: ["Models/ForkRewindCore.swift", "Models/Conversation.swift"]
        ),
        .testTarget(
            name: "ForkRewindCoreTests",
            dependencies: ["ForkRewindCore"],
            path: "Tests/ForkRewindCoreTests"
        ),
        // SQLiteFTS — vendored SQLite amalgamation（固定版本，开 FTS5；不链系统 libsqlite3）。
        .target(
            name: "SQLiteFTS",
            path: "third_party/sqlite/3.54.0",
            exclude: ["SQLITE_VERSION"],
            sources: ["sqlite3.c"],
            publicHeadersPath: ".",
            cSettings: [
                .define("SQLITE_ENABLE_FTS5"),
                .define("SQLITE_THREADSAFE", to: "1"),
                .define("SQLITE_OMIT_LOAD_EXTENSION"),
            ]
        ),
        // MCPCore — 客户端 MCP 纯逻辑（配置/索引/生命周期/元工具），Foundation-only。
        .target(
            name: "MCPCore",
            dependencies: ["SQLiteFTS"],
            path: "xHelper/Shared",
            sources: [
                "MCP/JSONRPC.swift",
                "MCP/MCPConfig.swift",
                "MCP/MCPServer.swift",
                "MCP/MCPManager.swift",
                "MCP/MCPConfigStore.swift",
                "MCP/MCPToolIndex.swift",
                "MCP/MCPMetaTools.swift",
                "MCP/MCPMetaToolProvider.swift",
                "Tools/LocalToolProvider.swift",
                "Tools/MCPRiskPolicy.swift",
            ]
        ),
        .executableTarget(
            name: "FakeMCP",
            path: "Tests/FakeMCP"
        ),
        .testTarget(
            name: "MCPCoreTests",
            dependencies: ["MCPCore", "FakeMCP", "SQLiteFTS"],
            path: "Tests/MCPCoreTests",
            resources: [.copy("Fixtures")]
        ),

        // ProactiveCore — 主动任务客户端纯逻辑：grant-only 判定 / 通知分组脱敏 / pending-tap 队列 / 轮询状态机。
        .target(
            name: "ProactiveCore",
            path: "xHelper/Shared",
            sources: ["Services/ProactiveCore.swift"]
        ),
        .testTarget(
            name: "ProactiveCoreTests",
            dependencies: ["ProactiveCore"],
            path: "Tests/ProactiveCoreTests"
        ),
        // InAppNoticeCore — 通用应用内通知中心：叠卡/展开/自动收起状态机（可注入秒数做单测）。
        .target(
            name: "InAppNoticeCore",
            path: "xHelper/Shared",
            sources: ["Services/InAppNoticeCenter.swift"]
        ),
        .testTarget(
            name: "InAppNoticeCoreTests",
            dependencies: ["InAppNoticeCore"],
            path: "Tests/InAppNoticeCoreTests"
        ),
    ]
)

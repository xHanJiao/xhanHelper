#import <Cocoa/Cocoa.h>

NS_ASSUME_NONNULL_BEGIN

/// CEF 运行时（进程级）。只在 macOS target 里编（xHelperMac/ 不被 iOS 同步组收）。
///
/// 两个调用时机是硬约束：
/// 1. `executeSubprocessIfNeeded` —— 必须在 `main()` 第一行、NSApplication 起来之前；
/// 2. `initializeIn:` —— 必须在主线程、NSApplication 已起来之后（它会起消息泵定时器）。
@interface XHCefRuntime : NSObject

/// 命中 CEF 子进程分支时直接 `exit()`，不会返回；普通进程返回 NO。
+ (BOOL)executeSubprocessIfNeeded;

/// 成功返回 YES；失败返回 NO（缺 framework / 缺 Helper / CefInitialize 失败），原因打在 Console 的 `[cef]` 日志里。
+ (BOOL)initializeIn:(NSString *)dataRoot;

+ (BOOL)isReady;

/// 清 CEF 自己的 Cookie 与 HTTP 缓存（「清除浏览数据」用）。
/// localStorage / IndexedDB 没有公开清除 API，不在本方法覆盖范围内；未初始化时直接回调。
+ (void)clearBrowsingDataWithCompletion:(void (^)(void))completion;

/// 无痕会话（进程内仅一份 off-the-record RequestContext，全内存）。
/// 需在主线程调用；NO = CEF 未就绪/创建失败（调用方应降级到 WK 非持久 store，绝不退回普通 CEF）。
+ (BOOL)beginIncognitoSession;
/// 关掉最后一个无痕 tab 时调用：释放 context，内存数据随之销毁；下次 begin 是全新会话。
+ (void)endIncognitoSession;
/// 只清无痕 context 的 Cookie 与 HTTP 缓存（不影响普通 profile）；无会话时直接回调。
+ (void)clearIncognitoDataWithCompletion:(void (^)(void))completion;

@end

/// 生成 `Emulation.setUserAgentOverride` 的参数 JSON（复用 xhdisguise 的 UA / 品牌 / 版本 / 语言事实源，
/// 避免 Swift 再写一套品牌版本算法）。每个 CEF browser 创建后、首次导航提交前由浏览器进程自动下发；
/// 失败必须 NSLog 报错并由探针/回归判红。
FOUNDATION_EXPORT NSString *XHCefUserAgentOverrideParamsJSON(void);

/// 一个 CEF 页面视图。父视图只是容器，真正的 Chromium 子视图由 CEF 自己挂进来。
@interface XHCefBrowserView : NSView

- (instancetype)initWithFrame:(NSRect)frame URLString:(NSString *)urlString;
/// 无痕 tab：浏览器用进程内共享的 off-the-record RequestContext（需先 beginIncognitoSession）；
/// 弹窗由 CEF 从 opener 继承 context，不需要重新指定。
- (instancetype)initWithFrame:(NSRect)frame URLString:(NSString *)urlString incognito:(BOOL)incognito;

/// 弹窗宿主（`window.open` / `target=_blank`）：浏览器由 CEF 在 `OnBeforePopup` 返回 false 后
/// **自己创建**——只有这样弹窗页才有真的 `window.opener`（`window.open()` 不再返回 null）。
/// 本视图只准备落脚视图和 client，等浏览器创建完再把 CEF 的渲染视图搬进来。
- (instancetype)initAsPopupHostWithURLString:(NSString *)urlString;

/// 是否属于无痕会话（弹窗按 CEF 实际继承的 RequestContext 判定，由 OnBeforePopup 设置）
@property (nonatomic, readonly) BOOL isIncognito;

@property (nonatomic, copy, nullable) void (^titleDidChange)(NSString *title);
@property (nonatomic, copy, nullable) void (^urlDidChange)(NSString *url);
@property (nonatomic, copy, nullable) void (^loadDidFinish)(BOOL ok);
/// 主框架加载失败（`OnLoadError`）或渲染进程崩溃：errorCode 在加载失败时是 CEF 的
/// net error（负数），renderer 崩溃时是 CEF 的 termination code；errorText 是
/// `net::ERR_*` 或崩溃描述，failedUrl 是失败的主框架 URL（崩溃时为空）。
/// 回调先于 `loadDidFinish(NO)` 到达，宿主可据此把具体原因拼进错误页。
@property (nonatomic, copy, nullable) void (^loadDidFail)(NSInteger errorCode, NSString *errorText, NSString *failedUrl);
/// 加载状态 / 前进后退可用性变化（任一变化时调一次，宿主据此刷新地址栏）
@property (nonatomic, copy, nullable) void (^stateDidChange)(void);
/// `target=_blank` / `window.open` 的真弹窗：CEF 自己创建 popup browser（**保留 `window.opener`**），
/// 回调交来还没绑定 browser 的宿主视图。宿主必须**立刻**（同步）把它装进一个新 tab ——
/// 挪到下一拍的话，视图在创建期间没人持有，浏览器就成了孤儿。
@property (nonatomic, copy, nullable) void (^popupPageRequested)(XHCefBrowserView *popupView, NSString *url);
/// 页面自己关了窗口（`window.close()`）：宿主把这个 tab 关掉，否则留下的是一张不会再响应的死页面。
@property (nonatomic, copy, nullable) void (^pageClosedExternally)(void);
/// 当前 profile 在某个 URL 下的 cookie（名字/值/域/路径/secure）。CEF 的 cookie 存在自己的库里，
/// WK 的 `HTTPCookieStore` 取不到 —— agent 的 `download` 需要它来带登录态。
/// 3s 内收集不完按空数组回（下载会退化成匿名请求，不会挂住）。
- (void)cookiesForURLString:(NSString *)urlString
                 completion:(void (^)(NSArray<NSDictionary<NSString *, id> *> *cookies))completion;
/// 页内 `console.log("XHPROBE:<json>")` 的内容（回归探针的回传通道：CEF 执行 JS 没有返回值）
@property (nonatomic, copy, nullable) void (^probeReported)(NSString *payload);
/// 页内查找命中数（CEF 的 Find 是异步的，结果从这里回；finalUpdate 时才回调）
@property (nonatomic, copy, nullable) void (^findResultCount)(int count);
/// JS 对话框：kind 0=alert / 1=confirm / 2=prompt。`reply` **必须调一次**，否则页面一直挂着。
@property (nonatomic, copy, nullable) void (^jsDialogRequested)(NSInteger kind, NSString *message,
                                                               NSString *defaultText,
                                                               void (^reply)(BOOL accepted, NSString * _Nullable text));
/// 用户点击下载：宿主决定落盘路径。**必须同步返回**（nil = 取消这次下载）。
/// 不接这条 CEF 会走 Alloy 默认行为——直接取消，文件不会落盘。
@property (nonatomic, copy, nullable) NSString * _Nullable (^downloadPathRequested)(NSString *suggestedName,
                                                                               NSString *url);
/// 下载状态：state 0=下载中 / 1=完成 / 2=已取消。`fullPath` 是 CEF 实际写入的路径。
@property (nonatomic, copy, nullable) void (^downloadUpdated)(int64_t downloadId,
                                                          NSInteger state,
                                                          int64_t receivedBytes,
                                                          int64_t totalBytes,
                                                          NSString *fullPath,
                                                          NSString *url);
/// 右键菜单里的「用百度搜索选中文字」：宿主开新 tab
@property (nonatomic, copy, nullable) void (^contextSearchRequested)(NSString *selectedText);
/// 媒体检测第 2/3 层回报（页内 JS 的 `console.error("XHMEDIA:<原因>")`）：
/// `no-h264` = 内核不支持 H.264 / `media-src-unsupported` = 源格式不支持。宿主据此提示换兼容引擎。
@property (nonatomic, copy, nullable) void (^mediaIssueReported)(NSString *reason);

@property (nonatomic, readonly) BOOL isLoading;
@property (nonatomic, readonly) BOOL canGoBack;
@property (nonatomic, readonly) BOOL canGoForward;
/// HTML5 全屏（页面 requestFullscreen 进/出，Alloy 需要宿主自己搬视图）。
/// Swift 侧用它判断容器要不要把视图抢回来；回调在主线程。
@property (nonatomic, readonly) BOOL isPageFullscreen;
@property (nonatomic, copy, nullable) void (^fullscreenDidChange)(BOOL fullscreen);

- (void)loadURLString:(NSString *)urlString;
/// CEF 没有 loadHTMLString，用 data: URL 顶（新标签页那种本地 HTML）
- (void)loadHTMLString:(NSString *)html;
/// 探针：停进 parking window 创建浏览器（模拟 agent 后台标签，不等挂进侧栏）
- (void)parkForProbe;
/// 经 CefBrowserHost::ExecuteDevToolsMethod 调一个 CDP 方法（不打开 DevTools / 不开端口）。
/// 生产求值 / 交互（BrowserPage.cdpCall）与探针共用这一条通道；成功时 resultJSON 是 CDP result
/// 字典的 JSON 文本；方法失败时 error 是 CDP error 的 JSON 文本。
- (void)devToolsCallMethod:(NSString *)method
                paramsJSON:(NSString *)paramsJSON
                completion:(void (^)(NSString * _Nullable resultJSON, NSString * _Nullable error))completion;
- (void)reload;
- (void)stopLoading;
- (void)goBack;
- (void)goForward;

/// 页面缩放（1.0 = 100%）。CEF 内部是对数级 zoom level，换算在 .mm 里做。
@property (nonatomic, readonly) double zoomScale;
- (void)setZoomScale:(double)scale;

/// 页内查找（结果经 findResultCount 回报；空串 = 停止查找）
- (void)findString:(NSString *)text forward:(BOOL)forward matchCase:(BOOL)matchCase;
- (void)stopFinding:(BOOL)clearSelection;

/// 取消进行中的下载（CEF 侧真正停掉）
- (void)cancelDownload:(int64_t)downloadId;

/// 强回收：等 OnBeforeClose 才放掉 browser 引用（泄漏先例见 docs/bugs/2026-08-browser-webview-leak）
- (void)closeBrowser;

@end

NS_ASSUME_NONNULL_END

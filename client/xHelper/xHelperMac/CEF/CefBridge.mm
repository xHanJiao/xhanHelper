#import "CefBridge.h"

#include "CefDisguise.h"

#include <objc/runtime.h>

#include <atomic>
#include <cmath>
#include <cstdlib>
#include <map>
#include <memory>
#include <string>
#include <vector>

#include "include/cef_app.h"
#include "include/cef_browser.h"
#include "include/cef_client.h"
#include "include/cef_cookie.h"
#include "include/cef_browser_process_handler.h"
#include "include/cef_context_menu_handler.h"
#include "include/cef_devtools_message_observer.h"
#include "include/cef_download_handler.h"
#include "include/cef_menu_model.h"
#include "include/cef_display_handler.h"
#include "include/cef_find_handler.h"
#include "include/cef_jsdialog_handler.h"
#include "include/cef_keyboard_handler.h"
#include "include/cef_life_span_handler.h"
#include "include/cef_permission_handler.h"
#include "include/cef_request.h"
#include "include/cef_parser.h"
#include "include/cef_registration.h"
#include "include/cef_request_context.h"
#include "include/cef_resource_request_handler.h"
#include "include/cef_values.h"
#include "include/cef_load_handler.h"
#include "include/wrapper/cef_library_loader.h"

// MARK: - 进程级状态

static bool g_cef_ready = false;
static bool g_pumping = false;
/// 无痕会话的共享 off-the-record context（nullptr = 当前没有无痕会话）。
/// 只在主线程（CEF UI 线程）读写：beginIncognitoSession / endIncognitoSession 都从主线程调。
static CefRefPtr<CefRequestContext> g_incognito_context;
// 立即补拍的合并标志：同一个待执行 block 只排一次，避免高负载下主队列堆满重复泵。
static std::atomic<bool> g_pump_pending{false};
static NSTimer *g_heartbeat = nil;

// libcef_dll_wrapper 是「运行时加载」形态（C API 符号由 wrapper 里的一张函数指针表转发），
// 所以 framework 必须先 dlopen 再碰任何 cef_* —— 也就是绝不能直接链 framework（会两份）。
static std::unique_ptr<CefScopedLibraryLoader> g_loader;

// argv 指针要活到 CefExecuteProcess / CefInitialize 用完，放静态区最省心。
static std::vector<std::string> g_arg_store;
static std::vector<char *> g_arg_ptrs;

static CefMainArgs MakeMainArgs() {
  NSMutableArray<NSString *> *args = [NSProcessInfo.processInfo.arguments mutableCopy];
#if DEBUG
  // 测试实例（多 worktree）：CEF 的 OSCrypt 会读用户 Keychain 的 Chromium Safe Storage；
  // 换 bundle id 后签名变了，每次都弹系统授权框（安全代理抢前台）。测试实例用 mock keychain。
  if (getenv("XHAN_UITEST_SLUG") != nullptr) {
    [args addObject:@"--use-mock-keychain"];
  }
#endif
  g_arg_store.clear();
  g_arg_ptrs.clear();
  g_arg_store.reserve(args.count);
  for (NSString *arg in args) {
    g_arg_store.emplace_back(arg.UTF8String ?: "");
  }
  g_arg_ptrs.reserve(g_arg_store.size());
  for (std::string &s : g_arg_store) {
    g_arg_ptrs.push_back(const_cast<char *>(s.c_str()));
  }
  return CefMainArgs(static_cast<int>(g_arg_ptrs.size()), g_arg_ptrs.data());
}

// CEF 要求 NSApplication 实现 CefAppProtocol（见 include/cef_application_mac.h）：
// 它用 isHandlingSendEvent 判断"此刻是不是在 sendEvent: 栈里"，不实现就抛
// `-[NSApplication isHandlingSendEvent]: unrecognized selector`（实测在这条上崩过）。
// SwiftUI 不能给 NSApplication 建子类，所以用 category 补方法 + 换掉 sendEvent: 的实现。
static BOOL g_handlingSendEvent = NO;
static IMP g_originalSendEvent = NULL;

@interface NSApplication (XHCefSendingEvent)
- (BOOL)isHandlingSendEvent;
- (void)setHandlingSendEvent:(BOOL)value;
@end

@implementation NSApplication (XHCefSendingEvent)
- (BOOL)isHandlingSendEvent {
  return g_handlingSendEvent;
}
- (void)setHandlingSendEvent:(BOOL)value {
  g_handlingSendEvent = value;
}
@end

static void XHCefSendEvent(NSApplication *self, SEL _cmd, NSEvent *event) {
  BOOL previous = g_handlingSendEvent;
  g_handlingSendEvent = YES;
  ((void (*)(id, SEL, NSEvent *))g_originalSendEvent)(self, _cmd, event);
  g_handlingSendEvent = previous;
}

static void InstallSendEventSwizzleIfNeeded() {
  if (g_originalSendEvent) return;
  Method method = class_getInstanceMethod(NSApplication.class, @selector(sendEvent:));
  g_originalSendEvent = method_getImplementation(method);
  method_setImplementation(method, (IMP)XHCefSendEvent);
}

// CEF 的回调在主线程；万一不是，就挪过去再碰 AppKit。
static void RunOnMain(dispatch_block_t block) {
  if (NSThread.isMainThread) {
    block();
  } else {
    dispatch_async(dispatch_get_main_queue(), block);
  }
}

static NSString *CefStringToNSString(const CefString &value) {
  return [NSString stringWithUTF8String:value.ToString().c_str()] ?: @"";
}

static NSString *XHCefStdStringToNSString(const std::string &value) {
  return [NSString stringWithUTF8String:value.c_str()] ?: @"";
}

static NSArray<NSDictionary<NSString *, NSString *> *> *XHCefUserAgentBrands(bool fullVersion) {
  NSMutableArray<NSDictionary<NSString *, NSString *> *> *out = [NSMutableArray array];
  for (const xhdisguise::UABrand &brand : xhdisguise::BrandList(fullVersion)) {
    [out addObject:@{
      @"brand": XHCefStdStringToNSString(brand.brand),
      @"version": XHCefStdStringToNSString(brand.version),
    }];
  }
  return out;
}

NSString *XHCefUserAgentOverrideParamsJSON(void) {
  NSDictionary *metadata = @{
    @"brands": XHCefUserAgentBrands(false),
    @"fullVersionList": XHCefUserAgentBrands(true),
    @"fullVersion": XHCefStdStringToNSString(xhdisguise::ChromeVersion()),
    @"platform": @"macOS",
    @"platformVersion": XHCefStdStringToNSString(xhdisguise::PlatformVersion()),
    @"architecture": @"arm",
    @"bitness": @"64",
    @"model": @"",
    @"mobile": @NO,
    @"wow64": @NO,
    @"formFactors": @[@"Desktop"],
  };
  NSDictionary *params = @{
    @"userAgent": XHCefStdStringToNSString(xhdisguise::UserAgent()),
    @"acceptLanguage": XHCefStdStringToNSString(xhdisguise::AcceptLanguageList()),
    @"platform": @"macOS",
    @"userAgentMetadata": metadata,
  };
  NSError *error = nil;
  NSData *data = [NSJSONSerialization dataWithJSONObject:params options:0 error:&error];
  if (!data) {
    NSLog(@"[cef] UA-CH override 参数序列化失败: %@", error.localizedDescription);
    return @"{}";
  }
  return [[NSString alloc] initWithData:data encoding:NSUTF8StringEncoding] ?: @"{}";
}

/// CEF 的渲染视图挂在 XHCefBrowserView 的子树里；搬 superview 后 SetFocus 不保证
/// AppKit 的 firstResponder 跟着回来，Esc（CefKeyboardHandler）就收不到。逐层找可接受
/// first responder 的子视图，找不到就只保留 SetFocus。
static NSView *XHCefFirstResponderTarget(NSView *root) {
  for (NSView *subview in root.subviews) {
    if (subview.hidden) continue;
    if (subview.acceptsFirstResponder) return subview;
    NSView *nested = XHCefFirstResponderTarget(subview);
    if (nested) return nested;
  }
  return nil;
}

// 初始化失败的原因只打一次日志（Swift 侧只看 BOOL，细节在 Console 里）
static void LogInitFailure(NSInteger code, NSString *message) {
  NSLog(@"[cef] 初始化失败(%ld)：%@", (long)code, message);
}

@interface XHCefRuntime ()
+ (void)pumpOnce;
+ (void)startHeartbeat;
@end

namespace {

// external_message_pump 有两条触发源，缺一不可：
// 1. 常驻的 33ms 心跳 —— CEF 的 MessagePumpExternal 在 10ms 时间片用完时直接 break、
//    不再 ScheduleWork；只靠回调驱动会永久停摆（docs/bugs/078）。CEF 也明确要求
//    即使没有回调，宿主仍要定期调 CefDoMessageLoopWork。
// 2. OnScheduleMessagePumpWork(delay<=0) —— 只用来"提前一拍"降低输入延迟，不是唯一触发源。
class XHCefBrowserProcessHandler : public CefBrowserProcessHandler {
 public:
  void OnScheduleMessagePumpWork(int64_t delay_ms) override {
    // 不变量：33ms 心跳必须一直活着，正延迟才敢直接丢掉；任何「空闲降频 / 停表」改动
    // 都要先恢复这里的一次性排程，否则又会回到纯回调驱动的死锁（docs/bugs/078）。
    if (delay_ms > 0) return;
    // 这个回调可能在任意 CEF 线程，泵必须在主线程跑。合并成一个待执行 block：
    // 高负载时 CEF 会连续要拍，逐个 dispatch 会把主队列堆满（心跳仍是常驻触发源）。
    if (g_pump_pending.exchange(true)) return;
    dispatch_async(dispatch_get_main_queue(), ^{
      g_pump_pending = false;
      [XHCefRuntime pumpOnce];
    });
  }

 private:
  IMPLEMENT_REFCOUNTING(XHCefBrowserProcessHandler);
};

class XHCefApp : public CefApp {
 public:
  CefRefPtr<CefBrowserProcessHandler> GetBrowserProcessHandler() override {
    if (!browser_process_handler_) {
      browser_process_handler_ = new XHCefBrowserProcessHandler();
    }
    return browser_process_handler_;
  }

  /// 后台标签（agent 工作区停进隐藏窗口）的 renderer 会被 Chromium 当"不可见"降频：
  /// 定时器冻结、加载停在半路 —— 实测表现是标题正确但 `document.readyState` 永远不是 complete。
  /// 这三个开关就是关掉这层降频；只改浏览器进程，子进程参数由 CEF 自己往下传。
  void OnBeforeCommandLineProcessing(const CefString &process_type,
                                    CefRefPtr<CefCommandLine> command_line) override {
    if (!process_type.empty() || !command_line) return;
    command_line->AppendSwitch("disable-background-timer-throttling");
    command_line->AppendSwitch("disable-renderer-backgrounding");
    command_line->AppendSwitch("disable-backgrounding-occluded-windows");
  }

 private:
  CefRefPtr<XHCefBrowserProcessHandler> browser_process_handler_;
  IMPLEMENT_REFCOUNTING(XHCefApp);
};

}  // namespace

@class XHCefBrowserView;

@interface XHCefBrowserView () <NSMenuDelegate>
- (void)cefBrowserCreated:(CefRefPtr<CefBrowser>)browser;
- (void)cefSetIncognito:(BOOL)incognito;
/// 弹窗：CEF 建 popup browser 时用的父视图（先停在隐藏窗口，created 后把渲染视图搬进本视图）
- (NSView *)cefPopupParentView;
/// 弹窗：本视图的 client（要在 `OnBeforePopup` 里交给 CEF，早于浏览器创建）
- (CefRefPtr<CefClient>)cefPopupClient;
/// 下载进行中：留下 CefDownloadItemCallback 的取消句柄（CEF 不允许把 item 留存到回调之外）
- (void)cefDownloadRegister:(int64_t)downloadId callback:(CefRefPtr<CefDownloadItemCallback>)callback;
- (void)cefDownloadDrop:(int64_t)downloadId;
/// 把 CefMenuModel 摊成 NSMenu 显示（Alloy 模式没有默认右键菜单，必须自己弹）
- (void)cefShowMenu:(CefRefPtr<CefMenuModel>)model
           callback:(CefRefPtr<CefRunContextMenuCallback>)callback;
/// DevTools 方法回包（`CefDevToolsMessageObserver::OnDevToolsMethodResult`）
- (void)cefDevToolsResult:(int)messageId success:(BOOL)success payload:(NSString *)payload;
- (void)cefBrowserShouldClose;
- (void)cefBrowserDidClose;
- (void)cefLoadingStateChanged:(BOOL)isLoading
                     canGoBack:(BOOL)canGoBack
                  canGoForward:(BOOL)canGoForward;
/// 渲染进程崩溃：收尾 loading 并把错误交给宿主（错误页 + 重试）
- (void)cefRendererTerminated:(int)status code:(int)code text:(NSString *)text;
/// 页面 requestFullscreen 进/出（Alloy 不走默认窗口过渡，宿主自己搬视图）。
- (void)cefFullscreenChanged:(BOOL)fullscreen;
- (void)enterPageFullscreen;
- (void)exitPageFullscreenRestoringView:(BOOL)restoreView;
/// 加载失败 / renderer 崩溃：页面已经不在全屏语义里了，先把全屏覆盖层收掉。
- (void)cefExitPageFullscreenIfNeeded;
/// 关 tab / 页面自关：收全屏但不把视图挂回（宿主马上要拆视图）。
- (void)cefExitPageFullscreenForClose;
/// NSWindowDidExitFullScreen：用户用 ⌘⌃F/菜单退出 Space 时同步退出 HTML 全屏。
- (void)cefHandleWindowExitFullScreen;
/// 窗口进全屏完成后补一次 CEF 焦点（视图搬过 superview，首响应者会掉）。
- (void)cefHandleWindowEnterFullScreen;
/// 窗口开始退 Space：页面若在过渡中重新请求全屏，DidExit 后要重新进。
- (void)cefHandleWindowWillExitFullScreen;
/// toggle 被系统拒绝 / 通知丢失：超时清掉过渡标记。
- (void)armEnterWatchdogForWindow:(NSWindow *)window;
- (void)armExitWatchdogForWindow:(NSWindow *)window;
/// 把 CEF 的渲染子视图设成窗口 first responder；SetFocus 不保证 AppKit 首响应者。
- (void)focusBrowserIfPossible;
- (BOOL)cefIsBootstrapping;
- (BOOL)cefHandleBootstrapLoadEnd;
- (void)applyUserAgentOverrideWithCompletion:(void (^ _Nullable)(NSString * _Nullable error))completion;
- (void)removeFullscreenObservers;
@end

/// 同一时间只允许一个页面全屏；后到的 requestFullscreen 直接拒绝。
static __weak XHCefBrowserView *gPageFullscreenView = nil;

namespace {

// 第 2 层伪装：CEF 默认的 sec-ch-ua 只报 Chromium（UA 被覆盖后甚至可能不发），服务端一眼看出不是 Chrome。
// 真 Chrome 只在安全传输上加这三个低熵提示（http 上不发，乱发反而是异常信号）。
class XHCefResourceRequestHandler : public CefResourceRequestHandler {
 public:
  ReturnValue OnBeforeResourceLoad(CefRefPtr<CefBrowser> browser,
                                   CefRefPtr<CefFrame> frame,
                                   CefRefPtr<CefRequest> request,
                                   CefRefPtr<CefCallback> callback) override {
    if (IsSecureForClientHints(request->GetURL())) {
      request->SetHeaderByName("Sec-Ch-Ua", xhdisguise::SecChUa(), true);
      request->SetHeaderByName("Sec-Ch-Ua-Mobile", "?0", true);
      request->SetHeaderByName("Sec-Ch-Ua-Platform", "\"macOS\"", true);
    }
    return RV_CONTINUE;
  }

 private:
  // 低熵提示只走安全来源（https，以及浏览器当"可信"的 localhost）。逐个比 host 前缀不够：
  // `http://localhost.evil.com` 也会命中，那才是不该注入的地方。
  static bool IsSecureForClientHints(const CefString &url) {
    CefURLParts parts;
    if (!CefParseURL(url, parts)) return false;
    const std::string scheme = CefString(&parts.scheme).ToString();
    if (scheme == "https") return true;
    if (scheme != "http") return false;
    const std::string host = CefString(&parts.host).ToString();
    return host == "localhost" || host == "127.0.0.1" || host == "[::1]";
  }

  IMPLEMENT_REFCOUNTING(XHCefResourceRequestHandler);
};

class XHCefClient : public CefClient,
                    public CefLifeSpanHandler,
                    public CefLoadHandler,
                    public CefDisplayHandler,
                    public CefFindHandler,
                    public CefJSDialogHandler,
                    public CefDownloadHandler,
                    public CefContextMenuHandler,
                    public CefRequestHandler,
                    public CefPermissionHandler,
                    public CefKeyboardHandler {
 public:
  explicit XHCefClient(XHCefBrowserView *view) : view_(view) {}

  CefRefPtr<CefLifeSpanHandler> GetLifeSpanHandler() override { return this; }
  CefRefPtr<CefLoadHandler> GetLoadHandler() override { return this; }
  CefRefPtr<CefDisplayHandler> GetDisplayHandler() override { return this; }
  CefRefPtr<CefFindHandler> GetFindHandler() override { return this; }
  CefRefPtr<CefJSDialogHandler> GetJSDialogHandler() override { return this; }
  CefRefPtr<CefDownloadHandler> GetDownloadHandler() override { return this; }
  CefRefPtr<CefContextMenuHandler> GetContextMenuHandler() override { return this; }
  CefRefPtr<CefRequestHandler> GetRequestHandler() override { return this; }
  CefRefPtr<CefPermissionHandler> GetPermissionHandler() override { return this; }
  CefRefPtr<CefKeyboardHandler> GetKeyboardHandler() override { return this; }

  /// Alloy 风格下 HTML5 requestFullscreen 只通知宿主；窗口过渡必须自己做。
  void OnFullscreenModeChange(CefRefPtr<CefBrowser> browser,
                              bool fullscreen) override {
    XHCefBrowserView *view = view_;
    RunOnMain(^{
      [view cefFullscreenChanged:fullscreen];
    });
  }

  /// 只拦全屏里的 Esc（CEF 文档给 Alloy 的退出入口）；其它键原样放行，
  /// 不能把网页编辑键/⌘ 快捷键一起吞掉。
  bool OnPreKeyEvent(CefRefPtr<CefBrowser> browser,
                     const CefKeyEvent &event,
                     CefEventHandle os_event,
                     bool *is_keyboard_shortcut) override {
    if (event.type == KEYEVENT_RAWKEYDOWN && event.windows_key_code == 27 &&
        browser && browser->GetHost()->IsFullscreen()) {
      // 只吃无修饰 Esc；⌘Esc / ⌥Esc / ⌃Esc 留给页面或系统。
      NSEvent *nsEvent = (__bridge NSEvent *)os_event;
      if (nsEvent && (nsEvent.modifierFlags &
                      (NSEventModifierFlagCommand | NSEventModifierFlagOption | NSEventModifierFlagControl))) {
        return false;
      }
      browser->GetHost()->ExitFullscreen(true);
      return true;
    }
    return false;
  }

  // 权限：Alloy 默认媒体 deny、其他提示 IGNORE（promise 一直挂着）。第一刀统一显式拒绝，
  // 让页面立即拿到失败；按站点允许 / 设备选择器留到后续。
  bool OnRequestMediaAccessPermission(
      CefRefPtr<CefBrowser> browser, CefRefPtr<CefFrame> frame,
      const CefString &requesting_origin, uint32_t requested_permissions,
      CefRefPtr<CefMediaAccessCallback> callback) override {
    callback->Cancel();
    return true;
  }

  bool OnShowPermissionPrompt(
      CefRefPtr<CefBrowser> browser, uint64_t prompt_id,
      const CefString &requesting_origin, uint32_t requested_permissions,
      CefRefPtr<CefPermissionPromptCallback> callback) override {
    callback->Continue(CEF_PERMISSION_RESULT_DENY);
    return true;
  }

  // 下载：Alloy 模式下不接这条就是"点了没反应"（CEF 默认取消，见 cef_download_handler.h）
  bool OnBeforeDownload(CefRefPtr<CefBrowser> browser,
                        CefRefPtr<CefDownloadItem> download_item,
                        const CefString &suggested_name,
                        CefRefPtr<CefBeforeDownloadCallback> callback) override {
    XHCefBrowserView *view = view_;
    NSString *name = CefStringToNSString(suggested_name);
    NSString *url = CefStringToNSString(download_item->GetURL());
    // 回调在主线程，这里同步取路径（RunOnMain 在当前线程是直接调用）
    __block NSString *path = nil;
    RunOnMain(^{
      if (view.downloadPathRequested) path = view.downloadPathRequested(name, url);
    });
    if (path.length == 0) {
      // 不执行 callback → CEF 按取消处理（头文件明确写了这条语义）
      return true;
    }
    callback->Continue(path.UTF8String, false);  // false = 不弹 CEF 自带的另存为框
    return true;
  }

  void OnDownloadUpdated(CefRefPtr<CefBrowser> browser,
                         CefRefPtr<CefDownloadItem> download_item,
                         CefRefPtr<CefDownloadItemCallback> callback) override {
    NSInteger state;
    if (download_item->IsComplete()) {
      state = 1;
    } else if (download_item->IsCanceled()) {
      state = 2;
    } else if (download_item->IsInProgress()) {
      state = 0;
    } else {
      return;   // 中间态（待开始时）不算进度
    }
    XHCefBrowserView *view = view_;
    const int64_t downloadId = download_item->GetId();
    const int64_t received = download_item->GetReceivedBytes();
    const int64_t total = download_item->GetTotalBytes();
    NSString *fullPath = CefStringToNSString(download_item->GetFullPath());
    NSString *url = CefStringToNSString(download_item->GetURL());
    RunOnMain(^{
      if (state == 0) {
        [view cefDownloadRegister:downloadId callback:callback];
      } else {
        [view cefDownloadDrop:downloadId];
      }
      if (view.downloadUpdated) {
        view.downloadUpdated(downloadId, state, received, total, fullPath, url);
      }
    });
  }

  // 右键菜单：Alloy（子视图窗口）没有默认菜单实现，OnBeforeContextMenu 只改模型，显示归 RunContextMenu
  void OnBeforeContextMenu(CefRefPtr<CefBrowser> browser,
                           CefRefPtr<CefFrame> frame,
                           CefRefPtr<CefContextMenuParams> params,
                           CefRefPtr<CefMenuModel> model) override {
    NSString *selection =
        [CefStringToNSString(params->GetSelectionText())
            stringByTrimmingCharactersInSet:[NSCharacterSet whitespaceAndNewlineCharacterSet]];
    if (selection.length > 0) {
      NSString *label = selection.length > 24 ? [selection substringToIndex:24] : selection;
      NSString *title = [NSString stringWithFormat:@"用百度搜索「%@」", label];
      model->AddSeparator();
      model->AddItem(MENU_ID_USER_FIRST + 1, title.UTF8String);
    }
    // DevTools：CEF 的默认模型在 Alloy 下不带这一项，自己加（cefclient 也是这么干的）
    model->AddSeparator();
    model->AddItem(MENU_ID_USER_FIRST + 2, "检查元素");
  }

  bool RunContextMenu(CefRefPtr<CefBrowser> browser,
                      CefRefPtr<CefFrame> frame,
                      CefRefPtr<CefContextMenuParams> params,
                      CefRefPtr<CefMenuModel> model,
                      CefRefPtr<CefRunContextMenuCallback> callback) override {
    XHCefBrowserView *view = view_;
    RunOnMain(^{
      [view cefShowMenu:model callback:callback];
    });
    return true;
  }

  bool OnContextMenuCommand(CefRefPtr<CefBrowser> browser,
                            CefRefPtr<CefFrame> frame,
                            CefRefPtr<CefContextMenuParams> params,
                            int command_id,
                            EventFlags event_flags) override {
    if (command_id == MENU_ID_USER_FIRST + 1) {
      XHCefBrowserView *view = view_;
      NSString *text = CefStringToNSString(params->GetSelectionText());
      RunOnMain(^{
        if (view.contextSearchRequested) view.contextSearchRequested(text);
      });
      return true;
    }
    if (command_id == MENU_ID_USER_FIRST + 2) {
      // 空 windowInfo = CEF 自己开一个独立原生窗（macOS 上 CefWindowInfo 只有 SetAsChild，
      // 没有 SetAsPopup，cefclient 也是传默认值）
      CefWindowInfo windowInfo;
      CefBrowserSettings settings;
      browser->GetHost()->ShowDevTools(windowInfo, nullptr, settings,
                                       CefPoint(params->GetXCoord(), params->GetYCoord()));
      NSLog(@"[cef] ShowDevTools at (%d,%d)", params->GetXCoord(), params->GetYCoord());
      return true;
    }
    return false;   // 其余交给 CEF 默认实现
  }

  // 页内查找：CEF 只在 finalUpdate 时给确定结果（中途的 count 是"当前累计"）
  void OnFindResult(CefRefPtr<CefBrowser> browser,
                    int identifier,
                    int count,
                    const CefRect &selectionRect,
                    int activeMatchOrdinal,
                    bool finalUpdate) override {
    if (!finalUpdate) return;
    XHCefBrowserView *view = view_;
    RunOnMain(^{
      if (view.findResultCount) view.findResultCount(count);
    });
  }

  // JS 对话框：不接的话 CEF 会自己弹平台原生框（阻塞式），观感和我们的 sheet 也不一致
  bool OnJSDialog(CefRefPtr<CefBrowser> browser,
                  const CefString &origin_url,
                  JSDialogType dialog_type,
                  const CefString &message_text,
                  const CefString &default_prompt_text,
                  CefRefPtr<CefJSDialogCallback> callback,
                  bool &suppress_message) override {
    XHCefBrowserView *view = view_;
    const NSInteger kind = static_cast<NSInteger>(dialog_type);
    NSString *message = CefStringToNSString(message_text);
    NSString *defaultText = CefStringToNSString(default_prompt_text);
    __block BOOL replied = NO;
    void (^reply)(BOOL, NSString *) = ^(BOOL accepted, NSString *text) {
      if (replied) return;   // callback 只能调一次，页面还在等它
      replied = YES;
      callback->Continue(accepted, CefString((text ?: @"").UTF8String));
    };
    RunOnMain(^{
      if (view.jsDialogRequested) {
        view.jsDialogRequested(kind, message, defaultText, reply);
      } else {
        reply(NO, nil);   // 没接线也别让页面卡住
      }
    });
    suppress_message = false;
    return true;
  }

  CefRefPtr<CefResourceRequestHandler> GetResourceRequestHandler(
      CefRefPtr<CefBrowser> browser,
      CefRefPtr<CefFrame> frame,
      CefRefPtr<CefRequest> request,
      bool is_navigation,
      bool is_download,
      const CefString &request_initiator,
      bool &disable_default_handling) override {
    return new XHCefResourceRequestHandler();
  }

  // 关窗/CloseBrowser 走完进程回收才通知外部放引用
  void OnAfterCreated(CefRefPtr<CefBrowser> browser) override {
    XHCefBrowserView *view = view_;
    if (!view) {
      // 视图已经没了（tab 开出来就被关 / 配额回收）：没人接管这个 browser，
      // 不在这里兜底就是一个永远回收不掉的 renderer 进程。
      dispatch_async(dispatch_get_main_queue(), ^{
        browser->GetHost()->CloseBrowser(true);
      });
      return;
    }
    RunOnMain(^{
      [view cefBrowserCreated:browser];
    });
  }

  // target=_blank / window.open（见 CefBridge.h 的 popupPageRequested）
  bool OnBeforePopup(CefRefPtr<CefBrowser> browser,
                     CefRefPtr<CefFrame> frame,
                     int popup_id,
                     const CefString &target_url,
                     const CefString &target_frame_name,
                     WindowOpenDisposition target_disposition,
                     bool user_gesture,
                     const CefPopupFeatures &popupFeatures,
                     CefWindowInfo &windowInfo,
                     CefRefPtr<CefClient> &client,
                     CefBrowserSettings &settings,
                     CefRefPtr<CefDictionaryValue> &extra_info,
                     bool *no_javascript_access) override {
    // target=_blank / window.open：**让 CEF 自己创建 popup browser**，只把创建的容器换掉。
    // 只有 Chromium 自己建的浏览器才带 `window.opener` / `window.name` / 同源 opener 关系；
    // 我们另开一个 tab 去 LoadURL 只能得到"兄弟页"，扫码登录 / `opener.postMessage` 必挂（D20）。
    XHCefBrowserView *view = view_;
    if (!view) return true;
    NSString *url = CefStringToNSString(target_url);
    __block XHCefBrowserView *popupView = nil;
    RunOnMain(^{
      // 没接弹窗回调（裸窗口 / --cef-smoke）：还是拦掉，别开一个没人管的原生窗
      if (!view.popupPageRequested) return;
      popupView = [[XHCefBrowserView alloc] initAsPopupHostWithURLString:url];
      // 弹窗由 CEF 从 opener 继承 RequestContext：按 opener 的 context 判定无痕，别只信 Swift 侧反查
      CefRefPtr<CefRequestContext> openerContext = browser->GetHost()->GetRequestContext();
      [popupView cefSetIncognito:(openerContext && g_incognito_context && openerContext->IsSame(g_incognito_context)) ? YES : NO];
      // 宿主同步开 tab：视图从这一刻起有人持有
      view.popupPageRequested(popupView, url);
    });
    if (!popupView) {
      NSLog(@"[cef] popup dropped (url=%@, no host)", url);
      return true;
    }

    // 浏览器由 CEF 创建，渲染视图先落在隐藏窗口（弹窗 tab 刚建出来，视图还没进窗口），
    // OnAfterCreated 里再搬进 popupView —— 也就是 cefclient 的 ShowPopup 那套做法。
    client = [popupView cefPopupClient];
    windowInfo.SetAsChild((CefWindowHandle)(__bridge void *)[popupView cefPopupParentView],
                          CefRect(0, 0, 1, 1));
    windowInfo.runtime_style = CEF_RUNTIME_STYLE_ALLOY;
    settings.background_color = 0xFFFFFFFF;   // 与普通 tab 一致：首帧前白底，别黑闪
    return false;
  }

  // 关标签 / 页面 `window.close()` 都会走到这里（在 OnBeforeClose 之前）。
  // **必须返回 true**：返回 false（CEF 默认）会对 browser 视图所在的「顶层窗口」发 performClose:，
  // 而我们是用 SetAsChild 把 browser 挂在 app 自己的主窗口里 —— 关一个 tab 就把整个主窗口关掉
  // （进程还活着、dock 里还在，看起来就是"程序前台没了"）。后台 tab 停在隐藏 parking window 里时
  // 同理，那条 performClose 会把 parking window 关掉，之后的后台 tab 建不出渲染宿主（白屏）。
  // 返回 true = "窗口的事我自己处理"：自己拆视图 / 页面自关时通知宿主收 tab（cefBrowserShouldClose）。
  bool DoClose(CefRefPtr<CefBrowser> browser) override {
    XHCefBrowserView *view = view_;
    RunOnMain(^{
      [view cefBrowserShouldClose];
    });
    return true;
  }

  void OnBeforeClose(CefRefPtr<CefBrowser> browser) override {
    XHCefBrowserView *view = view_;
    RunOnMain(^{
      [view cefBrowserDidClose];
    });
  }

  void OnLoadEnd(CefRefPtr<CefBrowser> browser,
                 CefRefPtr<CefFrame> frame,
                 int httpStatusCode) override {
    if (!frame->IsMain()) return;
    XHCefBrowserView *view = view_;
    // 4xx/5xx 也算加载完（页面已经渲染出来了），失败由 OnLoadError 报
    RunOnMain(^{
      if ([view cefHandleBootstrapLoadEnd]) return;
      if (view.loadDidFinish) view.loadDidFinish(YES);
    });
  }

  void OnLoadingStateChange(CefRefPtr<CefBrowser> browser,
                            bool isLoading,
                            bool canGoBack,
                            bool canGoForward) override {
    XHCefBrowserView *view = view_;
    RunOnMain(^{
      [view cefLoadingStateChanged:isLoading canGoBack:canGoBack canGoForward:canGoForward];
    });
  }

  void OnLoadError(CefRefPtr<CefBrowser> browser,
                   CefRefPtr<CefFrame> frame,
                   ErrorCode errorCode,
                   const CefString &errorText,
                   const CefString &failedUrl) override {
    if (!frame->IsMain()) return;
    // ERR_ABORTED 是正常中断（重定向、用户点走），不当失败报
    if (errorCode == ERR_ABORTED) return;
    NSString *text = CefStringToNSString(errorText);
    NSString *url = CefStringToNSString(failedUrl);
    NSLog(@"[cef] 主框架加载失败：%d %@ (%@)", errorCode, text, url);
    XHCefBrowserView *view = view_;
    RunOnMain(^{
      if ([view cefIsBootstrapping]) return;
      // 全屏 overlay 盖着错误页，先收掉；否则错误页在侧栏里、用户只看到一张死视频
      [view cefExitPageFullscreenIfNeeded];
      // 先交详情再报失败：宿主在 loadDidFinish(NO) 里读 lastLoadErrorText 拼错误文案
      if (view.loadDidFail) view.loadDidFail((NSInteger)errorCode, text, url);
      if (view.loadDidFinish) view.loadDidFinish(NO);
    });
  }

  void OnRenderProcessTerminated(CefRefPtr<CefBrowser> browser,
                                 TerminationStatus status,
                                 int error_code,
                                 const CefString &error_string) override {
    NSString *text = CefStringToNSString(error_string);
    NSLog(@"[cef] 渲染进程终止：status=%d code=%d %@", (int)status, error_code, text);
    XHCefBrowserView *view = view_;
    RunOnMain(^{
      [view cefRendererTerminated:(int)status code:error_code text:text];
    });
  }

  void OnTitleChange(CefRefPtr<CefBrowser> browser,
                     const CefString &title) override {
    NSString *text = CefStringToNSString(title);
    XHCefBrowserView *view = view_;
    RunOnMain(^{
      if (view.titleDidChange) view.titleDidChange(text);
    });
  }

  void OnAddressChange(CefRefPtr<CefBrowser> browser,
                       CefRefPtr<CefFrame> frame,
                       const CefString &url) override {
    if (!frame->IsMain()) return;
    NSString *text = CefStringToNSString(url);
    XHCefBrowserView *view = view_;
    RunOnMain(^{
      if (view.urlDidChange) view.urlDidChange(text);
    });
  }

  // 页面 → 原生的回传通道（回归探针用）：CEF 的 ExecuteJavaScript 没有返回值，页面里只能靠
  // console.log 把结果交出来。前缀 "XHPROBE:" 的才截走，其余照常进控制台。
  bool OnConsoleMessage(CefRefPtr<CefBrowser> browser,
                        cef_log_severity_t level,
                        const CefString &message,
                        const CefString &source,
                        int line) override {
    const std::string text = message.ToString();
    // 页内 JS 的回报通道（console 是现成的、跨进程可用的一条，不必再建第二条）
    static const std::string probePrefix = "XHPROBE:";
    static const std::string mediaPrefix = "XHMEDIA:";
    if (text.rfind(probePrefix, 0) == 0) {
      NSString *payload = [NSString stringWithUTF8String:text.substr(probePrefix.size()).c_str()] ?: @"";
      XHCefBrowserView *view = view_;
      RunOnMain(^{
        if (view.probeReported) view.probeReported(payload);
      });
      return true;   // 已消费，别再往控制台刷一坨 JSON
    }
    if (text.rfind(mediaPrefix, 0) == 0) {
      // 媒体检测第 2/3 层：页面里的视频播不了（缺 H.264 / 源不支持）→ 让 UI 提示换兼容引擎
      NSString *reason = [NSString stringWithUTF8String:text.substr(mediaPrefix.size()).c_str()] ?: @"";
      XHCefBrowserView *view = view_;
      RunOnMain(^{
        if (view.mediaIssueReported) view.mediaIssueReported(reason);
      });
      return true;
    }
    return false;
  }

 private:
  __weak XHCefBrowserView *view_;

  IMPLEMENT_REFCOUNTING(XHCefClient);
};

/// DevTools 协议回包：`ExecuteDevToolsMethod` 提交，结果从 observer 回来（UI 线程）。
class XHCefDevToolsObserver : public CefDevToolsMessageObserver {
 public:
  explicit XHCefDevToolsObserver(void (^handler)(int, bool, NSString *)) : handler_(handler) {}
  void OnDevToolsMethodResult(CefRefPtr<CefBrowser> browser,
                              int message_id,
                              bool success,
                              const void *result,
                              size_t result_size) override {
    NSString *payload = @"";
    if (result && result_size > 0) {
      payload = [[NSString alloc] initWithBytes:result
                                         length:result_size
                                       encoding:NSUTF8StringEncoding] ?: @"";
    }
    void (^handler)(int, bool, NSString *) = handler_;
    RunOnMain(^{
      if (handler) handler(message_id, success, payload);
    });
  }

 private:
  void (^handler_)(int, bool, NSString *);
  IMPLEMENT_REFCOUNTING(XHCefDevToolsObserver);
};

}  // namespace

/// 「清除浏览数据」的两个异步回调桥（CEF 的回调在 IO 线程，统一挪回主线程再碰宿主）。
class XHCefDeleteCookiesBridge : public CefDeleteCookiesCallback {
 public:
  explicit XHCefDeleteCookiesBridge(void (^done)(void)) : done_(done) {}
  void OnComplete(int num_deleted) override {
    NSLog(@"[cef] 已清除 %d 个 cookie", num_deleted);
    void (^done)(void) = done_;
    RunOnMain(^{
      if (done) done();
    });
  }

 private:
  void (^done_)(void);
  IMPLEMENT_REFCOUNTING(XHCefDeleteCookiesBridge);
};

class XHCefCacheClearBridge : public CefCompletionCallback {
 public:
  explicit XHCefCacheClearBridge(void (^done)(void)) : done_(done) {}
  void OnComplete() override {
    void (^done)(void) = done_;
    RunOnMain(^{
      if (done) done();
    });
  }

 private:
  void (^done_)(void);
  IMPLEMENT_REFCOUNTING(XHCefCacheClearBridge);
};

// MARK: - XHCefRuntime

/// 清指定 CookieManager 的 cookie + RequestContext 的 HTTP 缓存；任一回调丢失都 5s 兜底放行。
/// 全局 profile 与无痕 context 共用这一份逻辑。
static void XHCefClearData(CefRefPtr<CefCookieManager> manager,
                           CefRefPtr<CefRequestContext> context,
                           void (^completion)(void)) {
  dispatch_group_t group = dispatch_group_create();

  // 只回调一次：CEF 的 DeleteCookies / ClearHttpCache 任一回调丢失都不能让宿主永远等
  __block bool finished = false;
  void (^finish)(void) = ^{
    if (finished) return;
    finished = true;
    if (completion) completion();
  };

  dispatch_group_enter(group);
  if (manager) {
    // url 传空 = 删全部 cookie（含 HttpOnly）；删完站点需要重新登录
    bool started = manager->DeleteCookies("", "", new XHCefDeleteCookiesBridge(^{
      dispatch_group_leave(group);
    }));
    if (!started) {
      NSLog(@"[cef] 清 cookie 启动失败（DeleteCookies 返回 false），继续清缓存");
      dispatch_group_leave(group);
    }
  } else {
    NSLog(@"[cef] 清 cookie 跳过：cookie manager 不可用");
    dispatch_group_leave(group);
  }

  dispatch_group_enter(group);
  if (context) {
    context->ClearHttpCache(new XHCefCacheClearBridge(^{
      dispatch_group_leave(group);
    }));
  } else {
    NSLog(@"[cef] 清缓存跳过：request context 不可用");
    dispatch_group_leave(group);
  }

  dispatch_group_notify(group, dispatch_get_main_queue(), finish);
  // shortcut: 回调缺失时 5s 兜底放行；只是提示早到，清理仍在后台继续。
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(5 * NSEC_PER_SEC)),
                 dispatch_get_main_queue(), ^{
                   if (finished) return;
                   NSLog(@"[cef] 清数据等待超时（5s），先回调宿主");
                   finish();
                 });
}

@implementation XHCefRuntime

static bool EnsureLibraryLoaded() {
  if (g_loader) return true;
  auto loader = std::make_unique<CefScopedLibraryLoader>();
  if (!loader->LoadInMain()) return false;
  g_loader = std::move(loader);
  return true;
}

+ (BOOL)executeSubprocessIfNeeded {
  // Helper 进程走 CEF/helper_main.mm 里的 LoadInHelper，不经过这里
  if (!EnsureLibraryLoaded()) return NO;
  CefMainArgs mainArgs = MakeMainArgs();
  // 子进程会在这里跑完整个生命周期；主进程立刻返回 -1
  int code = CefExecuteProcess(mainArgs, nullptr, nullptr);
  if (code >= 0) {
    exit(code);
  }
  return NO;
}

+ (BOOL)initializeIn:(NSString *)dataRoot {
  if (g_cef_ready) return YES;
  if (!EnsureLibraryLoaded()) {
    LogInitFailure(5, @"Chromium Embedded Framework 加载失败");
    return NO;
  }

  NSBundle *bundle = NSBundle.mainBundle;
  NSString *frameworks = bundle.privateFrameworksPath;
  NSString *framework = [frameworks stringByAppendingPathComponent:
                                          @"Chromium Embedded Framework.framework"];
  NSString *productName = bundle.infoDictionary[@"CFBundleName"] ?: @"xhanHelper";
  NSString *helper = [frameworks stringByAppendingPathComponent:
                                    [NSString stringWithFormat:@"%@ Helper.app/Contents/MacOS/%@ Helper",
                                                               productName, productName]];

  NSFileManager *fm = NSFileManager.defaultManager;
  if (![fm fileExistsAtPath:framework]) {
    LogInitFailure(1, [NSString stringWithFormat:@"缺 framework：%@（先跑 scripts/fetch-cef.sh）", framework]);
    return NO;
  }
  if (![fm fileExistsAtPath:helper]) {
    LogInitFailure(2, [NSString stringWithFormat:@"缺 Helper：%@", helper]);
    return NO;
  }

  InstallSendEventSwizzleIfNeeded();

  NSString *cachePath = [dataRoot stringByAppendingPathComponent:@"CEF"];
  NSError *dirError = nil;
  if (![fm createDirectoryAtPath:cachePath
     withIntermediateDirectories:YES
                      attributes:nil
                           error:&dirError]) {
    LogInitFailure(3, [NSString stringWithFormat:@"建缓存目录失败：%@（%@）",
                                                    cachePath, dirError.localizedDescription]);
    return NO;
  }

  CefMainArgs mainArgs = MakeMainArgs();
  CefSettings settings;
  settings.no_sandbox = true;              // 本机未开沙盒，用 CEF sandbox 还要 entitlement
  settings.external_message_pump = true;   // 33ms 心跳 + OnScheduleMessagePumpWork 立即触发，见 startHeartbeat / docs/bugs/078
  settings.windowless_rendering_enabled = false;
  settings.persist_session_cookies = true;
  settings.background_color = 0xFFFFFFFF;  // 首帧前白底，避免黑闪
  settings.log_severity = LOGSEVERITY_WARNING;
#if DEBUG
  // P0b：测试实例显式 --test-cdp 时开 CDP（只绑回环，端口由 TestInstance 派生）。
  // Release 不认这些开关；P0a 探针仍不需要 CDP。
  if (getenv("XHAN_UITEST_SLUG") != nullptr &&
      [NSProcessInfo.processInfo.arguments containsObject:@"--test-cdp"]) {
    const char *cdpPort = getenv("XHAN_UITEST_CDP_PORT");
    int port = cdpPort ? atoi(cdpPort) : 0;
    if (port > 0 && port <= 65535) settings.remote_debugging_port = port;
  }
#endif

  CefString(&settings.framework_dir_path) = framework.UTF8String;
  CefString(&settings.browser_subprocess_path) = helper.UTF8String;
  CefString(&settings.main_bundle_path) = bundle.bundlePath.UTF8String;
  CefString(&settings.resources_dir_path) =
      [framework stringByAppendingPathComponent:@"Resources"].UTF8String;
  CefString(&settings.locales_dir_path) =
      [framework stringByAppendingPathComponent:@"Resources"].UTF8String;
  CefString(&settings.root_cache_path) = cachePath.UTF8String;
  // 不设 cache_path = incognito（cookie/localStorage 只在内存），登录态全靠它
  CefString(&settings.cache_path) = cachePath.UTF8String;

  // 第 1 层伪装：同一条串同时管 User-Agent 请求头和 navigator.userAgent
  CefString(&settings.user_agent) = xhdisguise::UserAgent();
  // 语言：CEF 默认 en-US，不跟系统；这条同时管 Accept-Language 和 navigator.language(s)
  CefString(&settings.accept_language_list) = xhdisguise::AcceptLanguageList();
  // CEF 的 WebKit/Intl 默认 locale 也是 en-US，和 accept_language_list 是两套东西；
  // 不设它，中文系统的 Intl.DateTimeFormat() 仍会报 en-US（见 docs/bugs/080）。
  CefString(&settings.locale) = xhdisguise::PreferredLocale();

  if (!CefInitialize(mainArgs, settings, new XHCefApp(), nullptr)) {
    LogInitFailure(4, @"CefInitialize 失败（CEF 自己的日志见 Console）");
    return NO;
  }
  g_cef_ready = true;
  [self startHeartbeat];
  return YES;
}

// shortcut: 退出时不做 CefShutdown（进程退出即回收，省掉 OnBeforeClose → Shutdown 的时序坑），
// B2 接正式引擎、需要"关掉浏览器子系统"时再补这条路径。

+ (BOOL)isReady {
  return g_cef_ready;
}

+ (void)clearBrowsingDataWithCompletion:(void (^)(void))completion {
  if (!g_cef_ready) {
    if (completion) completion();
    return;
  }
  XHCefClearData(CefCookieManager::GetGlobalManager(nullptr),
                 CefRequestContext::GetGlobalContext(), completion);
}

+ (void)clearIncognitoDataWithCompletion:(void (^)(void))completion {
  if (!g_cef_ready || !g_incognito_context) {
    if (completion) completion();
    return;
  }
  CefRefPtr<CefCookieManager> manager = g_incognito_context->GetCookieManager(nullptr);
  XHCefClearData(manager, g_incognito_context, completion);
}

+ (BOOL)beginIncognitoSession {
  if (g_incognito_context) return YES;
  if (!g_cef_ready) {
    NSLog(@"[cef] beginIncognitoSession 在 CEF 未就绪时调用");
    return NO;
  }
  CefRequestContextSettings settings;
  // cache_path 留空 = off-the-record（cookie/localStorage/IndexedDB/HTTP 缓存全在内存）
  CefString(&settings.cache_path) = "";
  g_incognito_context = CefRequestContext::CreateContext(settings, nullptr);
  if (!g_incognito_context) {
    NSLog(@"[cef] 无痕 RequestContext 创建失败");
    return NO;
  }
  return YES;
}

+ (void)endIncognitoSession {
  if (!g_incognito_context) return;
  // 释放最后一个引用即销毁 context 与内存数据；仍存活的无痕 browser 持有自己的引用，不会被打断
  g_incognito_context = nullptr;
}

+ (void)pumpOnce {
  if (!g_cef_ready || g_pumping) return;
  // CEF 禁止在 CefDoMessageLoopWork 的调用栈里再泵一次（重入会破坏内部状态）
  g_pumping = true;
  // CefDoMessageLoopWork 内部是 RunUntilIdle（CEF main_runner.cc），但 MessagePumpExternal
  // 每轮最多跑 10ms 就会 break，一次调用不一定能把这一波任务推完。补几拍，同时用 5ms
  // 预算防止把主线程钉住：单拍就要 10ms 时只补 1 拍，快返回时才最多补到 4 拍。
  const CFAbsoluteTime deadline = CFAbsoluteTimeGetCurrent() + 0.005;
  for (int i = 0; i < 4; i++) {
    if (i > 0 && CFAbsoluteTimeGetCurrent() >= deadline) break;
    CefDoMessageLoopWork();
  }
  g_pumping = false;
}

+ (void)startHeartbeat {
  if (g_heartbeat || !g_cef_ready) return;
  // 33ms ≈ 30Hz：输入延迟够低，又比 60Hz 省一半唤醒；tolerance 让系统合并定时器唤醒。
  g_heartbeat = [NSTimer timerWithTimeInterval:0.033
                                       repeats:YES
                                         block:^(__unused NSTimer *timer) {
                                           [XHCefRuntime pumpOnce];
                                         }];
  g_heartbeat.tolerance = 0.005;
  [NSRunLoop.mainRunLoop addTimer:g_heartbeat forMode:NSRunLoopCommonModes];
}

@end

// MARK: - 下载用的 cookie 读取

/// `CefCookieManager::VisitUrlCookies` 是异步的（visitor 在 IO 线程逐个回调），
/// 收集完（visitor 析构）一次性回主线程。超时与析构由调用方去重。
class XHCefCookieCollector : public CefCookieVisitor {
 public:
  explicit XHCefCookieCollector(void (^completion)(NSArray<NSDictionary *> *))
      : completion_(completion) {}

  bool Visit(const CefCookie &cookie, int count, int total, bool &deleteCookie) override {
    // CEF 回调线程不保证有 autorelease pool：每次 Visit 自己包一层消息
    @autoreleasepool {
      NSMutableDictionary *item = [NSMutableDictionary dictionary];
      item[@"name"] = CefStringToNSString(CefString(&cookie.name));
      item[@"value"] = CefStringToNSString(CefString(&cookie.value));
      item[@"domain"] = CefStringToNSString(CefString(&cookie.domain));
      item[@"path"] = CefStringToNSString(CefString(&cookie.path));
      item[@"secure"] = @(cookie.secure);
      [items_ addObject:item];
    }
    return true;
  }

  ~XHCefCookieCollector() override {
    void (^done)(NSArray *) = completion_;
    NSArray *cookies = [items_ copy];
    RunOnMain(^{
      if (done) done(cookies);
    });
  }

 private:
  NSMutableArray<NSDictionary *> *items_ = [NSMutableArray array];
  void (^completion_)(NSArray<NSDictionary *> *);
  IMPLEMENT_REFCOUNTING(XHCefCookieCollector);
};

// MARK: - XHCefBrowserView

/// 后台标签（agent 工作区）不会进任何窗口，但 CEF 的 `CreateBrowser` 要父视图落在一个窗口里才有渲染宿主。
/// 给它们一个进程内共享的隐藏窗口当"停车位"：视图真正挂进侧栏时只是换父窗口，CEF 的子视图跟着走。
///
/// **必须留在屏幕内，且越小越好**：调度中心按「本空间所有窗口的包围盒」布局，窗口只要在屏
/// 就参与计算。曾经摆在 (-20000,-20000)、1280×800 —— 按 F3 把整个调度中心撑成一片空白
/// （所有 app 的窗口都被缩到看不见，退出 app 才恢复，见 `docs/bugs/067`）。
static NSWindow *XHCefParkingWindow(void) {
  static NSWindow *window = nil;
  static dispatch_once_t once;
  dispatch_once(&once, ^{
    window = [[NSWindow alloc] initWithContentRect:NSMakeRect(0, 0, 1, 1)
                                         styleMask:NSWindowStyleMaskBorderless
                                           backing:NSBackingStoreBuffered
                                             defer:NO];
    window.releasedWhenClosed = NO;
    window.alphaValue = 0;         // 全透明：即使 orderFront 也看不见，只当父窗口用
    window.ignoresMouseEvents = YES;  // 透明不等于不挡鼠标，1pt 的角也别吃点击
  });
  // 曾经被 performClose: 关掉过（DoClose 没接管前，关后台 tab 会打到这个隐藏窗）：
  // 关掉的窗口仍能 addSubview，但已脱离窗口层级，CEF 会建不出渲染宿主（白屏）。
  NSCAssert(NSThread.isMainThread, @"XHCefParkingWindow 只能在主线程调（要碰 AppKit）");
  if (!window.isVisible) [window orderFront:nil];
  return window;
}

/// 页面在进入 Space 的过渡里就关掉了：视图可以死，但窗口的 DidEnter 还得有人接。
/// 只用 window 起一次性观察者（不抓 XHCefBrowserView），DidEnter 后把 Space 退掉；
/// DidExit / 关窗 / 超时都自清。主线程使用。
@class XHCefPendingSpaceExit;
static NSMutableSet<XHCefPendingSpaceExit *> *gPendingSpaceExits = nil;

@interface XHCefPendingSpaceExit : NSObject
- (instancetype)initWithWindow:(NSWindow *)window;
- (void)start;
@end

@implementation XHCefPendingSpaceExit {
  NSWindow *_window;
  NSMutableArray<id> *_tokens;
}

- (instancetype)initWithWindow:(NSWindow *)window {
  self = [super init];
  if (self) {
    _window = window;
    _tokens = [NSMutableArray array];
  }
  return self;
}

- (void)start {
  NSAssert(NSThread.isMainThread, @"等待退 Space 的观察者只能在主线程起");
  if (!_window) return;
  if (!gPendingSpaceExits) gPendingSpaceExits = [NSMutableSet set];
  [gPendingSpaceExits addObject:self];

  NSNotificationCenter *center = [NSNotificationCenter defaultCenter];
  __weak XHCefPendingSpaceExit *weakSelf = self;
  NSArray<NSNotificationName> *names = @[
    NSWindowDidEnterFullScreenNotification,
    NSWindowDidExitFullScreenNotification,
    NSWindowWillCloseNotification,
  ];
  for (NSNotificationName name in names) {
    id token = [center addObserverForName:name
                                   object:_window
                                    queue:[NSOperationQueue mainQueue]
                               usingBlock:^(NSNotification *note) {
                                 XHCefPendingSpaceExit *strongSelf = weakSelf;
                                 if (!strongSelf) return;
                                 NSWindow *window = strongSelf->_window;
                                 BOOL entered = [note.name isEqualToString:NSWindowDidEnterFullScreenNotification];
                                 [strongSelf finish];
                                 if (entered && window && window.isVisible &&
                                     (window.styleMask & NSWindowStyleMaskFullScreen)) {
                                   [window toggleFullScreen:nil];
                                 }
                               }];
    [_tokens addObject:token];
  }
  // 通知丢失/进入失败时别把 window 永远按住：3s 后按当前状态收尾。
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(3 * NSEC_PER_SEC)),
                 dispatch_get_main_queue(), ^{
                   XHCefPendingSpaceExit *strongSelf = weakSelf;
                   if (!strongSelf || !strongSelf->_window) return;
                   NSWindow *window = strongSelf->_window;
                   BOOL fullscreen = window.isVisible &&
                       (window.styleMask & NSWindowStyleMaskFullScreen);
                   [strongSelf finish];
                   if (fullscreen) [window toggleFullScreen:nil];
                 });
}

- (void)finish {
  NSNotificationCenter *center = [NSNotificationCenter defaultCenter];
  for (id token in _tokens) {
    [center removeObserver:token];
  }
  [_tokens removeAllObjects];
  [gPendingSpaceExits removeObject:self];
  _window = nil;
}

@end

@implementation XHCefBrowserView {
  CefRefPtr<CefBrowser> _browser;
  CefRefPtr<XHCefClient> _client;
  NSString *_startURL;
  /// 无痕 tab：创建 browser 时用共享的 off-the-record context（弹窗由 CEF 从 opener 继承）
  BOOL _incognito;
  NSString *_pendingURL;      // browser 还没 OnAfterCreated 时来的导航，等 created 再补
  /// UA-CH 原生覆盖引导：先以 about:blank 建 browser，等初始 blank 加载结束/override 完成后
  /// 再 LoadURL 目标页，保证首次导航提交前 override 已生效；期间吞掉 blank 的 load 回调。
  BOOL _bootstrapping;
  BOOL _uaOverrideRequested;
  NSString *_deferredInitialURL;
  BOOL _browserRequested;
  BOOL _closeRequested;       // 创建窗口期内就被要求关闭（tab 秒关），created 后立刻回收
  BOOL _cefDoCloseSeen;       // CEF 已经调过 DoClose（页面自关）：别重复 CloseBrowser
  BOOL _isLoading;
  BOOL _canGoBack;
  BOOL _canGoForward;
  /// 进行中下载的取消句柄（CefDownloadItemCallback 只能在 OnDownloadUpdated 里用，必须留一份）
  std::map<int64_t, CefRefPtr<CefDownloadItemCallback>> _downloadCallbacks;
  /// 右键菜单：显示期间持有 callback（菜单是同步模态的，关闭后清掉）
  CefRefPtr<CefRunContextMenuCallback> _menuCallback;
  BOOL _menuPicked;
  NSMenu *_menu;
  /// DevTools 方法 id → 待回包；observer 注册由 CefRegistration 持有
  int _devtoolsMessageCounter;
  NSMutableDictionary<NSNumber *, id> *_devtoolsCompletions;
  CefRefPtr<CefRegistration> _devtoolsRegistration;
  /// 弹窗宿主：CEF 建 popup browser 时给的父视图（停在隐藏窗口，created 后把渲染视图搬进自己）
  NSView *_popupHostView;
  /// 页面 HTML5 全屏：CEF 的 requestFullscreen 在 Alloy 下只回调，窗口过渡由宿主搬视图完成。
  BOOL _isPageFullscreen;
  NSView *_fullscreenReturnSuperview;
  NSWindow *_fullscreenReturnWindow;
  id _fullscreenExitObserver;
  id _fullscreenEnterObserver;
  id _fullscreenWillExitObserver;
  BOOL _suppressFullscreenNotify;
  BOOL _enteredWindowFullscreen;
  /// 宿主窗口正在退出 Space（不管是我们发起还是用户按 ⌘⌃F）。
  BOOL _windowExitingFullscreen;
  /// 已经/将要请求宿主窗口进全屏 Space（用来判断“退出发生在进入过渡期”）。
  BOOL _windowFullscreenRequested;
  /// 我们自己发起了退 Space（页面退出），但过渡还没走完。
  BOOL _windowExitRequested;
  /// 页面在窗口进入过渡期结束前退出了：等 DidEnter 再退 Space。
  BOOL _pendingExitWindowFullscreen;
  NSWindow *_pendingExitWindow;
  /// 窗口退出过渡中页面又请求全屏：等 DidExit 再重新进 Space。
  BOOL _pendingEnterWindowFullscreen;
  /// 过渡看门狗代次：任何 DidEnter/DidExit/关闭都让它失效。
  NSUInteger _fullscreenWatchdogGen;
}

- (instancetype)initWithFrame:(NSRect)frame URLString:(NSString *)urlString {
  return [self initWithFrame:frame URLString:urlString incognito:NO];
}

- (instancetype)initWithFrame:(NSRect)frame URLString:(NSString *)urlString incognito:(BOOL)incognito {
  self = [super initWithFrame:frame];
  if (self) {
    _startURL = [urlString copy] ?: @"about:blank";
    _incognito = incognito;
    _devtoolsCompletions = [NSMutableDictionary dictionary];
  }
  return self;
}

- (BOOL)isIncognito {
  return _incognito;
}

- (void)cefSetIncognito:(BOOL)incognito {
  _incognito = incognito;
}

/// 弹窗宿主：浏览器由 CEF 创建（见 `OnBeforePopup`），本视图只提供 client 和落脚视图。
- (instancetype)initAsPopupHostWithURLString:(NSString *)urlString {
  self = [self initWithFrame:NSZeroRect URLString:urlString];
  if (self) {
    // 浏览器由 CEF 建，viewDidMoveToWindow 里绝不能再建一个
    _browserRequested = YES;
    _popupHostView = [[NSView alloc] initWithFrame:NSMakeRect(0, 0, 800, 600)];
    [XHCefParkingWindow().contentView addSubview:_popupHostView];
    _client = new XHCefClient(self);

    // 兜底：CEF 建浏览器失败不会通知我们（OnBeforePopupAborted 落在 opener 的 client 上），
    // 12s 还没拿到 browser 就当这个 tab 废了 —— 别留一张永远空白的页。
    __weak XHCefBrowserView *weakSelf = self;
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(12 * NSEC_PER_SEC)),
                   dispatch_get_main_queue(), ^{
                     XHCefBrowserView *strongSelf = weakSelf;
                     if (!strongSelf || strongSelf->_browser || strongSelf->_closeRequested) return;
                     NSLog(@"[cef] popup browser 12s 未创建，关掉这个 tab");
                     if (strongSelf.pageClosedExternally) strongSelf.pageClosedExternally();
                   });
  }
  return self;
}

- (NSView *)cefPopupParentView {
  return _popupHostView;
}

- (CefRefPtr<CefClient>)cefPopupClient {
  return _client;
}

- (BOOL)isFlipped {
  return YES;
}

- (void)viewDidMoveToWindow {
  [super viewDidMoveToWindow];
  if (self.window) {
    [self createBrowserIfNeeded];
  }
}

- (void)createBrowserIfNeeded {
  // 未就绪不置标记，等下次进窗口再试；已要求关闭就不再造（省一个白造的 renderer）
  if (_browserRequested || _closeRequested || !XHCefRuntime.isReady) return;
  // 先占位再停车：parkInHiddenWindowIfNeeded 的 addSubview 会同步触发 viewDidMoveToWindow，
  // 那里会重入本方法；标志晚设会建出两个 browser（双 renderer、双倍内存，键盘焦点还会留在
  // 隐藏的那个，Esc / 空格到不了可见页面）。
  _browserRequested = YES;
  // 后台标签没有窗口：先停进隐藏窗口，否则 CEF 建不出渲染宿主（页面永远不 commit）
  [self parkInHiddenWindowIfNeeded];

  _client = new XHCefClient(self);

  CefWindowInfo windowInfo;
  CefWindowHandle parent = (CefWindowHandle)(__bridge void *)self;
  windowInfo.SetAsChild(parent, CefRect(0, 0, (int)NSWidth(self.bounds), (int)NSHeight(self.bounds)));
  CefBrowserSettings browserSettings;
  browserSettings.background_color = 0xFFFFFFFF;

  // UA-CH 必须赶在首次导航提交前由 CDP Emulation.setUserAgentOverride 原生接管：
  // 先建 about:blank，等初始空白加载结束/override 完成后再 LoadURL 目标页（见 cefHandleBootstrapLoadEnd）。
  _bootstrapping = YES;
  _uaOverrideRequested = NO;
  _deferredInitialURL = [_startURL copy] ?: @"about:blank";

  // 无痕 tab 必须拿到共享的内存 context；拿不到就放弃创建，绝不静默落到普通 profile
  CefRefPtr<CefRequestContext> context = nullptr;
  if (_incognito) {
    if (!g_incognito_context) {
      NSLog(@"[cef] 无痕 tab 创建失败：无痕会话未建立，拒绝退回普通 profile");
      _browserRequested = NO;
      _client = nullptr;
      _bootstrapping = NO;
      _deferredInitialURL = nil;
      return;
    }
    context = g_incognito_context;
  }

  if (!CefBrowserHost::CreateBrowser(windowInfo, _client, "about:blank",
                                     browserSettings, nullptr, context)) {
    NSLog(@"[cef] CreateBrowser 失败（父视图或浏览器设置有问题），允许下次重试");
    _browserRequested = NO;
    _client = nullptr;
    _bootstrapping = NO;
    _deferredInitialURL = nil;
  }
}

/// 没有窗口时先停进进程内共享的隐藏窗口（只换父窗口，CEF 的子视图跟着走）
- (void)parkForProbe {
  [self parkInHiddenWindowIfNeeded];
}

- (void)parkInHiddenWindowIfNeeded {
  if (self.window) return;
  NSView *parking = XHCefParkingWindow().contentView;
  if (!parking) return;
  // 视口按停车尺寸给，别跟着停车窗的 1×1 走（那会把后台 tab 的页面压成 1×1，
  // 挂回侧栏再整页重排）。视图比停车窗大只会被裁剪，不影响 CEF 渲染。
  self.frame = NSMakeRect(0, 0, 1280, 800);
  [parking addSubview:self];
}

- (void)layout {
  [super layout];
  [self syncBrowserFrame];
}

- (void)setFrameSize:(NSSize)newSize {
  [super setFrameSize:newSize];
  [self syncBrowserFrame];
}

- (void)syncBrowserFrame {
  NSRect bounds = self.bounds;
  // CEF 会把自己的渲染子视图挂进来，它不跟随父视图尺寸，得我们同步。
  // 窗口模式（非 OSR）下 WasResized/WasHidden 是空操作，别调（会让人以为遮挡/尺寸问题已处理）。
  for (NSView *subview in self.subviews) {
    subview.frame = bounds;
  }
}

// MARK: - 页面全屏（Alloy）

- (BOOL)isPageFullscreen {
  return _isPageFullscreen;
}

- (void)focusBrowserIfPossible {
  if (!_browser) return;
  _browser->GetHost()->SetFocus(true);
  NSWindow *window = self.window;
  if (!window) return;
  NSView *target = XHCefFirstResponderTarget(self);
  if (target && window.firstResponder != target) {
    [window makeFirstResponder:target];
  }
}

- (void)removeFullscreenObservers {
  _fullscreenWatchdogGen++;
  NSNotificationCenter *center = [NSNotificationCenter defaultCenter];
  if (_fullscreenExitObserver) {
    [center removeObserver:_fullscreenExitObserver];
    _fullscreenExitObserver = nil;
  }
  if (_fullscreenEnterObserver) {
    [center removeObserver:_fullscreenEnterObserver];
    _fullscreenEnterObserver = nil;
  }
  if (_fullscreenWillExitObserver) {
    [center removeObserver:_fullscreenWillExitObserver];
    _fullscreenWillExitObserver = nil;
  }
}

- (void)cefFullscreenChanged:(BOOL)fullscreen {
  NSAssert(NSThread.isMainThread, @"全屏回调只能在主线程碰 AppKit");
  if (fullscreen) {
    [self enterPageFullscreen];
  } else {
    [self exitPageFullscreenRestoringView:YES];
  }
}

/// Alloy 的 requestFullscreen 只把页面内容铺满 browser 视图；窗口过渡（进原生全屏 Space）
/// 由宿主做：把本视图临时搬进主窗口 contentView 的最上层，必要时再 toggleFullScreen。
- (void)enterPageFullscreen {
  if (_isPageFullscreen) return;

  NSWindow *window = self.window;
  if (!window || window == XHCefParkingWindow() || !window.contentView) {
    NSLog(@"[cef] 忽略后台/无窗口标签的全屏请求");
    if (_browser) _browser->GetHost()->ExitFullscreen(true);
    return;
  }
  if (gPageFullscreenView && gPageFullscreenView != self) {
    NSLog(@"[cef] 已有页面在全屏，拒绝第二个全屏请求");
    if (_browser) _browser->GetHost()->ExitFullscreen(true);
    return;
  }

  // 上一次退 Space 可能已经走完：清掉残留标记；还在过渡里则由 DidExit 回调续进。
  if (_windowExitRequested && !(window.styleMask & NSWindowStyleMaskFullScreen)) {
    _windowExitRequested = NO;
    _windowFullscreenRequested = NO;
  }
  // 页面在“进入过渡期”里退出又立刻重新进全屏：取消待退，继续等 DidEnter。
  _pendingExitWindowFullscreen = NO;
  _pendingExitWindow = nil;
  _pendingEnterWindowFullscreen = NO;
  [self removeFullscreenObservers];

  _fullscreenReturnSuperview = self.superview;
  _fullscreenReturnWindow = window;
  BOOL windowExiting = _windowExitRequested || _windowExitingFullscreen;
  // 已经在系统全屏里的窗口不再 toggle；退出时也只把视频退全屏、留着窗口全屏。
  // 正在退 Space 的窗口例外：等它退完再重新进。
  _enteredWindowFullscreen = windowExiting || !(window.styleMask & NSWindowStyleMaskFullScreen);
  _isPageFullscreen = YES;
  gPageFullscreenView = self;

  [self removeFromSuperview];
  // SwiftUI 窗口的 contentView 是 NSHostingView：全屏过渡后它自己的内容层会盖在子视图上，
  // 把视图加进 contentView 会被整个 App 界面挡住。挂到 contentView 的 superview（NSThemeFrame）、
  // 排在 contentView 之上，才始终是整个窗口的最上层。
  NSView *contentView = window.contentView;
  NSView *overlayHost = contentView.superview ?: contentView;
  self.frame = [overlayHost convertRect:contentView.bounds fromView:contentView];
  self.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
  [overlayHost addSubview:self positioned:NSWindowAbove relativeTo:nil];
  [self syncBrowserFrame];
  [self focusBrowserIfPossible];

  __weak XHCefBrowserView *weakSelf = self;
  NSNotificationCenter *center = [NSNotificationCenter defaultCenter];
  _fullscreenExitObserver =
      [center addObserverForName:NSWindowDidExitFullScreenNotification
                          object:window
                           queue:[NSOperationQueue mainQueue]
                      usingBlock:^(NSNotification *note) {
                        (void)note;
                        [weakSelf cefHandleWindowExitFullScreen];
                      }];
  _fullscreenEnterObserver =
      [center addObserverForName:NSWindowDidEnterFullScreenNotification
                          object:window
                           queue:[NSOperationQueue mainQueue]
                      usingBlock:^(NSNotification *note) {
                        (void)note;
                        [weakSelf cefHandleWindowEnterFullScreen];
                      }];
  _fullscreenWillExitObserver =
      [center addObserverForName:NSWindowWillExitFullScreenNotification
                          object:window
                           queue:[NSOperationQueue mainQueue]
                      usingBlock:^(NSNotification *note) {
                        (void)note;
                        [weakSelf cefHandleWindowWillExitFullScreen];
                      }];

  if (windowExiting) {
    // 退 Space 动画中：等 DidExit 再重新进（cefHandleWindowExitFullScreen）。
    _pendingEnterWindowFullscreen = YES;
  } else if (_enteredWindowFullscreen && !_windowFullscreenRequested) {
    // 等这一拍把视图挂好再进 Space，免得过渡从侧栏那一帧开始。
    dispatch_async(dispatch_get_main_queue(), ^{
      XHCefBrowserView *strongSelf = weakSelf;
      if (!strongSelf || !strongSelf->_isPageFullscreen) return;
      NSWindow *target = strongSelf->_fullscreenReturnWindow;
      if (target && !(target.styleMask & NSWindowStyleMaskFullScreen)) {
        strongSelf->_windowFullscreenRequested = YES;
        [target toggleFullScreen:nil];
        [strongSelf armEnterWatchdogForWindow:target];
      }
    });
  } else if (!_enteredWindowFullscreen) {
    _windowFullscreenRequested = NO;
  }

  if (self.fullscreenDidChange) self.fullscreenDidChange(YES);
}

- (void)exitPageFullscreenRestoringView:(BOOL)restoreView {
  if (!_isPageFullscreen) return;
  _isPageFullscreen = NO;
  _pendingEnterWindowFullscreen = NO;
  if (gPageFullscreenView == self) gPageFullscreenView = nil;

  NSView *returnSuperview = _fullscreenReturnSuperview;
  NSWindow *window = _fullscreenReturnWindow;
  BOOL enteredWindowFullscreen = _enteredWindowFullscreen;
  _fullscreenReturnSuperview = nil;
  _fullscreenReturnWindow = nil;
  _enteredWindowFullscreen = NO;

  // 进入 Space 的请求已经发出、但 DidEnter 还没来：等它进来再退，否则会漏掉这次 toggle。
  // 不能只看 styleMask：进入过渡中 / 通知还没派发时 styleMask 可能已经带 fullscreen。
  // 正在退 Space 时也不要再记“进来再退”，那会变成反向 toggle。
  BOOL pendingSpaceExit = NO;
  if (enteredWindowFullscreen && !_windowExitRequested && !_windowExitingFullscreen &&
      _windowFullscreenRequested) {
    _pendingExitWindowFullscreen = YES;
    _pendingExitWindow = window;
    pendingSpaceExit = YES;
  }
  if (!pendingSpaceExit) [self removeFullscreenObservers];

  // 先退 Space 再挂回侧栏：toggleFullScreen 会先对当前窗口取过渡快照。先挂回侧栏会让快照
  // 变成"整套 App 界面"，退出动画里叠出两层窗口；保持页面铺满时再 toggle，动画才是页面缩回侧栏。
  // 已经完整进了 Space 才退；正在退（我们自己发起的/用户发起的）就不要重复 toggle。
  if (!pendingSpaceExit && enteredWindowFullscreen && !_windowExitRequested &&
      !_windowExitingFullscreen && window && window.isVisible &&
      (window.styleMask & NSWindowStyleMaskFullScreen)) {
    _windowFullscreenRequested = NO;
    _windowExitRequested = YES;
    [window toggleFullScreen:nil];
    [self armExitWatchdogForWindow:window];
  }

  [self removeFromSuperview];
  if (restoreView) {
    if (returnSuperview && returnSuperview.window) {
      self.frame = returnSuperview.bounds;
      self.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
      [returnSuperview addSubview:self];
    } else {
      // 全屏期间 SwiftUI 把侧栏拆了：先停停车位，下次 makeNSView 再挂回去。
      [self parkInHiddenWindowIfNeeded];
    }
  }
  [self syncBrowserFrame];
  [self focusBrowserIfPossible];
  // 关 tab 路径不再通知 Swift：宿主正拆视图，updateNSView 把视图抢回侧栏会多留一个引用。
  if (!_suppressFullscreenNotify && !_closeRequested && self.fullscreenDidChange) {
    self.fullscreenDidChange(NO);
  }
}

- (void)cefHandleWindowEnterFullScreen {
  _fullscreenWatchdogGen++;
  _windowFullscreenRequested = NO;
  _windowExitingFullscreen = NO;
  if (_pendingExitWindowFullscreen) {    // 页面在进入过渡期就退出了：现在 Space 已经进来，立刻退回去。
    _pendingExitWindowFullscreen = NO;
    NSWindow *window = _pendingExitWindow;
    _pendingExitWindow = nil;
    [self removeFullscreenObservers];
    if (window && window.isVisible) {
      _windowExitRequested = YES;
      [window toggleFullScreen:nil];
      [self armExitWatchdogForWindow:window];
    }
    return;
  }
  if (!_isPageFullscreen) {
    [self removeFullscreenObservers];
    return;
  }
  [self syncBrowserFrame];
  [self focusBrowserIfPossible];
}

- (void)cefHandleWindowWillExitFullScreen {
  _windowExitingFullscreen = YES;
  _fullscreenWatchdogGen++;
}

- (void)armEnterWatchdogForWindow:(NSWindow *)window {
  _fullscreenWatchdogGen++;
  NSUInteger gen = _fullscreenWatchdogGen;
  __weak XHCefBrowserView *weakSelf = self;
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(3 * NSEC_PER_SEC)),
                 dispatch_get_main_queue(), ^{
                   XHCefBrowserView *strongSelf = weakSelf;
                   if (!strongSelf || gen != strongSelf->_fullscreenWatchdogGen) return;
                   if (!strongSelf->_windowFullscreenRequested) return;
                   // 3s 还没收到 DidEnter / DidFail 回调：按进入失败处理，别让 R/PE 永久挂着。
                   BOOL hadPendingExit = strongSelf->_pendingExitWindowFullscreen;
                   strongSelf->_windowFullscreenRequested = NO;
                   strongSelf->_pendingExitWindowFullscreen = NO;
                   strongSelf->_pendingExitWindow = nil;
                   if (hadPendingExit) [strongSelf removeFullscreenObservers];
                   if (hadPendingExit && window && window.isVisible &&
                       (window.styleMask & NSWindowStyleMaskFullScreen)) {
                     [window toggleFullScreen:nil];
                   }
                 });
}

- (void)armExitWatchdogForWindow:(NSWindow *)window {
  _fullscreenWatchdogGen++;
  NSUInteger gen = _fullscreenWatchdogGen;
  __weak XHCefBrowserView *weakSelf = self;
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(3 * NSEC_PER_SEC)),
                 dispatch_get_main_queue(), ^{
                   XHCefBrowserView *strongSelf = weakSelf;
                   if (!strongSelf || gen != strongSelf->_fullscreenWatchdogGen) return;
                   if (!strongSelf->_windowExitRequested) return;
                   strongSelf->_windowExitRequested = NO;
                   strongSelf->_pendingEnterWindowFullscreen = NO;
                   if (!strongSelf->_isPageFullscreen) [strongSelf removeFullscreenObservers];
                 });
}

- (void)cefHandleWindowExitFullScreen {
  _fullscreenWatchdogGen++;
  _windowExitRequested = NO;
  _windowFullscreenRequested = NO;
  _windowExitingFullscreen = NO;
  if (_pendingExitWindowFullscreen) {
    _pendingExitWindowFullscreen = NO;
    _pendingExitWindow = nil;
    [self removeFullscreenObservers];
    return;
  }
  if (_isPageFullscreen && _pendingEnterWindowFullscreen) {
    // 退 Space 过渡中页面又进了全屏：等退完再重新进。
    _pendingEnterWindowFullscreen = NO;
    NSWindow *window = _fullscreenReturnWindow;
    if (window && window.isVisible) {
      _windowFullscreenRequested = YES;
      [window toggleFullScreen:nil];
      [self armEnterWatchdogForWindow:window];
    }
    return;
  }
  if (!_isPageFullscreen) {
    [self removeFullscreenObservers];
    return;
  }
  [self exitPageFullscreenRestoringView:YES];
  // 用户自己退了 Space：页面也要退出 HTML 全屏，否则视频仍占着全屏语义。
  if (_browser && _browser->GetHost()->IsFullscreen()) {
    _browser->GetHost()->ExitFullscreen(true);
  }
}

- (void)cefExitPageFullscreenIfNeeded {
  if (!_isPageFullscreen) return;
  [self exitPageFullscreenRestoringView:YES];
  if (_browser && _browser->GetHost()->IsFullscreen()) {
    _browser->GetHost()->ExitFullscreen(true);
  }
}

- (void)cefExitPageFullscreenForClose {
  BOOL previousSuppress = _suppressFullscreenNotify;
  _suppressFullscreenNotify = YES;
  if (_isPageFullscreen) {
    [self exitPageFullscreenRestoringView:NO];
  }
  // 进 Space 的请求还在飞：交给一个只持有 window 的一次性观察者，
  // 这样 tab 关掉 / 视图 dealloc 后 DidEnter 仍有人把 Space 退掉。
  if (_pendingExitWindowFullscreen && _pendingExitWindow) {
    XHCefPendingSpaceExit *pending = [[XHCefPendingSpaceExit alloc] initWithWindow:_pendingExitWindow];
    [pending start];
  }
  [self removeFullscreenObservers];
  _pendingExitWindowFullscreen = NO;
  _pendingEnterWindowFullscreen = NO;
  _pendingExitWindow = nil;
  _windowFullscreenRequested = NO;
  _windowExitRequested = NO;
  _windowExitingFullscreen = NO;
  _fullscreenWatchdogGen++;
  _suppressFullscreenNotify = previousSuppress;
}

- (void)loadURLString:(NSString *)urlString {
  if (_browser) {
    if (_bootstrapping) {
      // UA override 引导尚未完成：先记下目标 URL，等 override 生效后再真正 LoadURL
      _startURL = [urlString copy] ?: @"about:blank";
      _pendingURL = [_startURL copy];
      return;
    }
    _isLoading = YES;
    if (self.stateDidChange) self.stateDidChange();
    _browser->GetMainFrame()->LoadURL(urlString.UTF8String);
  } else {
    _startURL = [urlString copy] ?: @"about:blank";
    _pendingURL = [_startURL copy];
    // 后台标签（agent 工作区）从来没进过窗口：就地建，CEF 不要求窗口可见，只要求父视图有窗口
    [self createBrowserIfNeeded];
  }
}

- (void)loadHTMLString:(NSString *)html {
  NSString *base64 = [[html dataUsingEncoding:NSUTF8StringEncoding] base64EncodedStringWithOptions:0];
  [self loadURLString:[@"data:text/html;charset=utf-8;base64," stringByAppendingString:base64]];
}

- (void)devToolsCallMethod:(NSString *)method
                paramsJSON:(NSString *)paramsJSON
                completion:(void (^)(NSString * _Nullable resultJSON,
                                     NSString * _Nullable error))completion {
  if (!_browser) {
    completion(nil, @"页面还没准备好（浏览器未创建）");
    return;
  }
  if (method.length == 0) {
    completion(nil, @"method 不能为空");
    return;
  }
  if (!_devtoolsRegistration) {
    __weak XHCefBrowserView *weakSelf = self;
    CefRefPtr<XHCefDevToolsObserver> observer =
        new XHCefDevToolsObserver(^(int messageId, bool success, NSString *payload) {
          XHCefBrowserView *strongSelf = weakSelf;
          if (strongSelf) [strongSelf cefDevToolsResult:messageId success:success payload:payload];
        });
    _devtoolsRegistration = _browser->GetHost()->AddDevToolsMessageObserver(observer);
    if (!_devtoolsRegistration) {
      completion(nil, @"AddDevToolsMessageObserver 失败");
      return;
    }
  }
  CefRefPtr<CefDictionaryValue> params;
  if (paramsJSON.length > 0) {
    CefRefPtr<CefValue> parsed =
        CefParseJSON(CefString(paramsJSON.UTF8String), JSON_PARSER_RFC);
    if (!parsed || parsed->GetType() != VTYPE_DICTIONARY) {
      completion(nil, @"paramsJSON 不是合法 JSON 对象");
      return;
    }
    params = parsed->GetDictionary();
  }
  const int messageId = ++_devtoolsMessageCounter;
  _devtoolsCompletions[@(messageId)] = [completion copy];
  const int submitted = _browser->GetHost()->ExecuteDevToolsMethod(
      messageId, CefString(method.UTF8String), params);
  if (submitted == 0) {
    [_devtoolsCompletions removeObjectForKey:@(messageId)];
    completion(nil, @"ExecuteDevToolsMethod 提交失败（返回 0）");
    return;
  }
  NSMutableDictionary<NSNumber *, id> *pendingMap = _devtoolsCompletions;
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(5 * NSEC_PER_SEC)),
                 dispatch_get_main_queue(), ^{
                   id pending = pendingMap[@(messageId)];
                   if (!pending) return;
                   [pendingMap removeObjectForKey:@(messageId)];
                   ((void (^)(NSString *, NSString *))pending)(nil, @"DevTools 方法超时（5s）");
                 });
}

- (void)cefDevToolsResult:(int)messageId success:(BOOL)success payload:(NSString *)payload {
  id pending = _devtoolsCompletions[@(messageId)];
  if (!pending) return;
  [_devtoolsCompletions removeObjectForKey:@(messageId)];
  void (^completion)(NSString *, NSString *) = pending;
  if (success) {
    completion(payload ?: @"{}", nil);
  } else {
    completion(nil, payload.length > 0 ? payload : @"DevTools 方法失败");
  }
}

// zoom level ↔ 缩放比：Chromium 默认一级约 1.2 倍
- (double)zoomScale {
  if (!_browser) return 1.0;
  return pow(1.2, _browser->GetHost()->GetZoomLevel());
}

- (void)setZoomScale:(double)scale {
  if (!_browser || scale <= 0) return;
  _browser->GetHost()->SetZoomLevel(log(scale) / log(1.2));
}

- (void)findString:(NSString *)text forward:(BOOL)forward matchCase:(BOOL)matchCase {
  if (!_browser) return;
  if (text.length == 0) {
    _browser->GetHost()->StopFinding(YES);
    return;
  }
  _browser->GetHost()->Find(text.UTF8String, forward, matchCase, false);
}

- (void)stopFinding:(BOOL)clearSelection {
  if (_browser) _browser->GetHost()->StopFinding(clearSelection);
}

- (void)reload {
  if (_browser) {
    _browser->Reload();
    return;
  }
  // browser 还没建出来（初始化失败 / CreateBrowser 被拒）：刷新等价于重发这次导航，
  // 否则错误页上的「重试」是个空按钮。
  if (_startURL.length > 0 && !_closeRequested) {
    [self loadURLString:_startURL];
  }
}

- (void)stopLoading {
  if (_browser) _browser->StopLoad();
}

- (void)goBack {
  if (_browser && _browser->CanGoBack()) _browser->GoBack();
}

- (void)goForward {
  if (_browser && _browser->CanGoForward()) _browser->GoForward();
}

- (BOOL)isLoading {
  return _isLoading;
}

- (BOOL)canGoBack {
  return _canGoBack;
}

- (BOOL)canGoForward {
  return _canGoForward;
}

- (void)cefLoadingStateChanged:(BOOL)isLoading
                     canGoBack:(BOOL)canGoBack
                  canGoForward:(BOOL)canGoForward {
  _isLoading = isLoading;
  _canGoBack = canGoBack;
  _canGoForward = canGoForward;
  if (self.stateDidChange) self.stateDidChange();
}

/// renderer 崩了（OOM / 信号 / 启动失败）：不会再有人发 loading 收尾，这里补上，
/// 再把错误交给宿主（tab 的错误页 + 重试按钮；agent 正在等的那次加载也会立即失败）。
- (void)cefRendererTerminated:(int)status code:(int)code text:(NSString *)text {
  if (_closeRequested) return;
  [self cefExitPageFullscreenIfNeeded];
  _isLoading = NO;
  if (self.stateDidChange) self.stateDidChange();
  NSString *detail = text.length > 0
      ? [NSString stringWithFormat:@"渲染进程崩溃（status=%d code=%d）：%@", status, code, text]
      : [NSString stringWithFormat:@"渲染进程崩溃（status=%d code=%d）", status, code];
  if (self.loadDidFail) self.loadDidFail((NSInteger)code, detail, @"");
  if (self.loadDidFinish) self.loadDidFinish(NO);
}

- (void)closeBrowser {
  _closeRequested = YES;
  // removeFromSuperview 可能就是最后一个强引用（dealloc 里也会走到本方法）：先钉住 self，
  // 否则下面 _browser 的访问会落在已释放内存上。
  __attribute__((objc_precise_lifetime)) XHCefBrowserView *keepAlive = self;
  (void)keepAlive;
  // 全屏 overlay 是 contentView 的最后一个强引用；先收掉，否则本视图永远不 dealloc。
  [self cefExitPageFullscreenForClose];
  // 停进 parking window 的后台 tab 由那个窗口的 contentView 强持有（addSubview 会 retain），
  // 不主动摘掉就永远不会 dealloc → CEF 的内部宿主视图不放 → 浏览器/renderer 永不销毁。
  // 摘掉之后没人再持有本视图时立即 dealloc，销毁链（WindowDestroyed → OnBeforeClose）才走得通。
  if (self.superview == XHCefParkingWindow().contentView) [self removeFromSuperview];
  if (!_browser) return;   // 还在创建中：OnAfterCreated 里看到标记会立刻关（见 cefBrowserCreated）
  // 页面自关（window.close()）已经进过 DoClose：再 CloseBrowser 一次不会推进销毁
  // （DoClose 返回 true 时销毁靠视图释放）。上面已经把 parked 视图摘掉了，
  // 这里只要别再发一次 CloseBrowser。
  // CEF 156 没有 IsClosing()，只能自己记（cef_browser.h 只有 IsValid）。
  if (_cefDoCloseSeen) return;
  // force_close=true：否则 renderer 进程会赖着（240MB/页的先例）
  _browser->GetHost()->CloseBrowser(true);
}

- (void)cefBrowserCreated:(CefRefPtr<CefBrowser>)browser {
  _browser = browser;
  if (_closeRequested) {
    // tab 在 CreateBrowser 的异步窗口期就被关了：此刻才拿到 browser，就地收掉。
    // 异步一拍再关，避免在 OnAfterCreated 回调栈里同步 CloseBrowser（CFE 没禁止，但没必要赌重入）。
    dispatch_async(dispatch_get_main_queue(), ^{
      browser->GetHost()->CloseBrowser(true);
    });
    return;
  }
  // 弹窗：CEF 先把渲染视图挂在停车位里，这里搬到自己的视图树（cefclient 的 ShowPopup 同款）
  if (_popupHostView) {
    // 弹窗 tab 是同步建的，SwiftUI 这时还没把本视图挂进窗口 —— 先自己停进停车位，
    // 否则渲染视图落在一个没有窗口的父视图里（就是 B7 的"页面永不 commit"）。
    [self parkInHiddenWindowIfNeeded];
    NSArray<NSView *> *renderViews = _popupHostView.subviews.copy;
    for (NSView *subview in renderViews) {
      [subview removeFromSuperview];
      [self addSubview:subview];
    }
    [_popupHostView removeFromSuperview];
    _popupHostView = nil;
  }
  [self syncBrowserFrame];
  if (_bootstrapping) {
    // 初始 about:blank 的 OnLoadEnd 到达后再应用 override + LoadURL 目标页（避免 blank 完成事件抢跑）
    return;
  }
  // 弹窗 browser 由 CEF 直接带 target_url 创建：这里立刻下发 override（主 tab 路径走 bootstrap 严格串行）
  [self applyUserAgentOverrideWithCompletion:^(NSString *error) {
    if (error.length > 0) NSLog(@"[cef] UA-CH override 失败: %@", error);
  }];
  if (_pendingURL) {
    browser->GetMainFrame()->LoadURL(_pendingURL.UTF8String);
    _pendingURL = nil;
  }
}

- (BOOL)cefIsBootstrapping {
  return _bootstrapping;
}

/// 初始 about:blank 加载结束：吞掉这次 loadDidFinish，应用 CDP UA override，成功后加载目标页。
- (BOOL)cefHandleBootstrapLoadEnd {
  if (!_bootstrapping) return NO;
  if (_uaOverrideRequested) return YES;
  _uaOverrideRequested = YES;
  __weak XHCefBrowserView *weakSelf = self;
  [self applyUserAgentOverrideWithCompletion:^(NSString *error) {
    XHCefBrowserView *strongSelf = weakSelf;
    if (!strongSelf) return;
    if (error.length > 0) NSLog(@"[cef] UA-CH override 失败: %@", error);
    if (strongSelf->_closeRequested) return;
    strongSelf->_bootstrapping = NO;
    NSString *target = strongSelf->_pendingURL ?: strongSelf->_deferredInitialURL ?: strongSelf->_startURL;
    strongSelf->_pendingURL = nil;
    strongSelf->_deferredInitialURL = nil;
    if (target.length > 0) {
      [strongSelf loadURLString:target];
    }
  }];
  return YES;
}

- (void)applyUserAgentOverrideWithCompletion:(void (^)(NSString * _Nullable error))completion {
  NSString *paramsJSON = XHCefUserAgentOverrideParamsJSON();
  [self devToolsCallMethod:@"Emulation.setUserAgentOverride"
                paramsJSON:paramsJSON
                completion:^(NSString *resultJSON, NSString *error) {
                  (void)resultJSON;
                  if (completion) completion(error);
                }];
}

- (void)cefBrowserShouldClose {
  _cefDoCloseSeen = YES;
  // 页面自己关（window.close）：宿主马上收 tab，全屏 overlay 不拆会把主窗口留在全屏 Space。
  [self cefExitPageFullscreenForClose];
  // 我们自己发起的关闭（⌘W / 关 tab / agent close → tearDownWebView → CloseBrowser）：
  // 宿主马上会拆视图，视图释放后 CEF 自己销毁浏览器 —— 这里不要重复通知宿主。
  if (_closeRequested) return;
  void (^notify)(void) = self.pageClosedExternally;
  if (!notify) {
    // 没人接这条回调（裸视图 / --cef-smoke）：没人会来拆视图，自己再催一次关闭
    _closeRequested = YES;
    CefRefPtr<CefBrowser> browser = _browser;
    NSLog(@"[cef] DoClose 但没接 pageClosedExternally：自收（url=%@）", _startURL);
    dispatch_async(dispatch_get_main_queue(), ^{
      if (browser) browser->GetHost()->CloseBrowser(true);
    });
    return;
  }
  // 页面自己 window.close()（弹窗登录完自关那种）：通知宿主收掉这个 tab。
  // 不复用 cefBrowserDidClose 的通知 —— 那条要等浏览器真销毁，而浏览器要等视图被拆才销毁。
  _closeRequested = YES;
  dispatch_async(dispatch_get_main_queue(), notify);   // 别在 DoClose 栈里关 tab
}

- (void)cefBrowserDidClose {
  // 只放 browser；client 留到本视图 dealloc。
  // 在 OnBeforeClose 栈里把 client 引用清零，CEF 那份引用一放就是"成员函数执行中 delete this"。
  [self cefExitPageFullscreenForClose];
  _browser = nullptr;
  _devtoolsRegistration = nullptr;
  // 关页时把还等着的 CDP 调用一律失败掉，别让 agent 工具等到超时
  NSArray<id> *pendingDevTools = _devtoolsCompletions.allValues;
  [_devtoolsCompletions removeAllObjects];
  for (id block in pendingDevTools) {
    ((void (^)(NSString *, NSString *))block)(nil, @"页面已关闭");
  }
  // 不是我们主动关的 → 页面自己 window.close() 了（弹窗登录完自动关自己的那种）：
  // 通知宿主收掉 tab，否则留下的是一张不会再响应的死页面。
  if (!_closeRequested && self.pageClosedExternally) {
    void (^notify)(void) = self.pageClosedExternally;
    dispatch_async(dispatch_get_main_queue(), notify);   // 别在 OnBeforeClose 栈里关 tab
  }
}

- (void)dealloc {
  // 兜底：正常 closeBrowser 已拆；真走到这里说明视图没经过关闭路径，别留下 contentView 的环。
  if (_isPageFullscreen) {
    if (gPageFullscreenView == self) gPageFullscreenView = nil;
    [self removeFullscreenObservers];
    _pendingExitWindowFullscreen = NO;
    _pendingEnterWindowFullscreen = NO;
    _pendingExitWindow = nil;
    _windowFullscreenRequested = NO;
    _windowExitRequested = NO;
    _windowExitingFullscreen = NO;
    _isPageFullscreen = NO;
    [self removeFromSuperview];
  }
  [self removeFullscreenObservers];
  _pendingExitWindow = nil;
  [_popupHostView removeFromSuperview];   // 弹窗浏览器没建起来就走了：别在停车位里留个空视图
  // 视图先走、OnBeforeClose 还没到：把还等着的 CDP 调用失败掉（异步 resume，别在析构栈里跑 Swift）
  NSDictionary<NSNumber *, id> *pendingDevTools = [_devtoolsCompletions copy];
  if (pendingDevTools.count > 0) {
    dispatch_async(dispatch_get_main_queue(), ^{
      for (id block in pendingDevTools.allValues) {
        ((void (^)(NSString *, NSString *))block)(nil, @"页面已关闭");
      }
    });
  }
  [self closeBrowser];
}

- (void)cookiesForURLString:(NSString *)urlString
                 completion:(void (^)(NSArray<NSDictionary<NSString *, id> *> *))completion {
  if (!_browser || urlString.length == 0) {
    NSLog(@"[cef] 取 cookie 跳过（browser 未就绪 / 空 URL）：%@", urlString);
    completion(@[]);
    return;
  }
  // 按 browser 自己的 request context 取 cookie：无痕 tab 用无痕会话的 cookie
  CefRefPtr<CefRequestContext> context = _browser->GetHost()->GetRequestContext();
  CefRefPtr<CefCookieManager> manager = context ? context->GetCookieManager(nullptr) : nullptr;
  if (!manager) {
    NSLog(@"[cef] cookie manager 不可用，下载将不带 Cookie");
    completion(@[]);
    return;
  }
  __block BOOL finished = NO;
  void (^finish)(NSArray *) = ^(NSArray *cookies) {
    if (finished) return;   // 超时兜底与 visitor 析构只认第一个
    finished = YES;
    completion(cookies);
  };
  CefRefPtr<XHCefCookieCollector> visitor = new XHCefCookieCollector(finish);
  if (!manager->VisitUrlCookies(urlString.UTF8String, true, visitor)) {
    NSLog(@"[cef] VisitUrlCookies 失败（url=%@），下载将不带 Cookie", urlString);
    finish(@[]);
    return;
  }
  // 兜底：profile 还没初始化完时 visitor 可能迟迟不析构，别让下载卡住
  dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(3 * NSEC_PER_SEC)),
                 dispatch_get_main_queue(), ^{
                   if (finished) return;
                   NSLog(@"[cef] 取 cookie 超时（3s），下载将不带 Cookie：%@", urlString);
                   finish(@[]);
                 });
}

// MARK: 下载

- (void)cefDownloadRegister:(int64_t)downloadId callback:(CefRefPtr<CefDownloadItemCallback>)callback {
  _downloadCallbacks[downloadId] = callback;
}

- (void)cefDownloadDrop:(int64_t)downloadId {
  _downloadCallbacks.erase(downloadId);
}

- (void)cancelDownload:(int64_t)downloadId {
  auto it = _downloadCallbacks.find(downloadId);
  if (it == _downloadCallbacks.end()) return;
  if (it->second) it->second->Cancel();
  _downloadCallbacks.erase(it);
}

// MARK: 右键菜单

/// CEF 的菜单标签带 Windows/Linux 风格的助记符标记（`&Back` → Alt+B），macOS 原生菜单不认。
/// 按标准规则反转义：`&&` → 字面 `&`，单个 `&X` → `X`。
static NSString *XHMenuLabel(NSString *raw) {
  if ([raw rangeOfString:@"&"].location == NSNotFound) return raw;
  NSMutableString *out = [NSMutableString stringWithCapacity:raw.length];
  const NSUInteger length = raw.length;
  for (NSUInteger i = 0; i < length; i++) {
    unichar c = [raw characterAtIndex:i];
    if (c == '&' && i + 1 < length) {
      unichar next = [raw characterAtIndex:i + 1];
      if (next == '&') {
        [out appendString:@"&"];
        i++;
      }
      continue;   // 单个 & 只是助记符标记，丢掉
    }
    [out appendFormat:@"%C", c];
  }
  return out;
}

/// 把 CefMenuModel 递归摊成 NSMenu 项；tag 存 command_id，选中后原样交回 CEF。
static void XHAppendMenuItems(NSMenu *menu, CefRefPtr<CefMenuModel> model, id target) {
  const size_t count = model->GetCount();
  for (size_t i = 0; i < count; i++) {
    switch (model->GetTypeAt(i)) {
      case MENUITEMTYPE_NONE:
        break;
      case MENUITEMTYPE_SEPARATOR:
        [menu addItem:[NSMenuItem separatorItem]];
        break;
      case MENUITEMTYPE_SUBMENU: {
        NSString *title = XHMenuLabel(CefStringToNSString(model->GetLabelAt(i)));
        if (title.length == 0) break;
        NSMenuItem *item = [[NSMenuItem alloc] initWithTitle:title action:nil keyEquivalent:@""];
        NSMenu *sub = [[NSMenu alloc] initWithTitle:title];
        sub.autoenablesItems = NO;
        XHAppendMenuItems(sub, model->GetSubMenuAt(i), target);
        item.submenu = sub;
        [menu addItem:item];
        break;
      }
      default: {
        NSString *title = XHMenuLabel(CefStringToNSString(model->GetLabelAt(i)));
        if (title.length == 0) break;
        NSMenuItem *item = [[NSMenuItem alloc] initWithTitle:title
                                                     action:@selector(xhMenuItemPicked:)
                                              keyEquivalent:@""];
        item.target = target;
        item.tag = model->GetCommandIdAt(i);
        item.enabled = model->IsEnabledAt(i);
        if (model->GetTypeAt(i) != MENUITEMTYPE_COMMAND) {
          item.state = model->IsCheckedAt(i) ? NSControlStateValueOn : NSControlStateValueOff;
        }
        [menu addItem:item];
        break;
      }
    }
  }
}

- (void)cefShowMenu:(CefRefPtr<CefMenuModel>)model
           callback:(CefRefPtr<CefRunContextMenuCallback>)callback {
  _menuCallback = callback;
  _menuPicked = NO;
  _menu = [[NSMenu alloc] initWithTitle:@"context"];
  _menu.autoenablesItems = NO;   // 我们自己按模型设 enabled，交给 AppKit 自动判会全灰
  _menu.delegate = self;
  XHAppendMenuItems(_menu, model, self);
  if (_menu.numberOfItems == 0) {
    // 空模型：没有可显示的东西，直接 Cancel，别让渲染进程以为菜单还开着
    _menu = nil;
    if (_menuCallback) _menuCallback->Cancel();
    _menuCallback = nullptr;
    return;
  }
  if (NSEvent *event = NSApp.currentEvent) {
    [NSMenu popUpContextMenu:_menu withEvent:event forView:self];
  } else {
    NSPoint location = [self convertPoint:self.window.mouseLocationOutsideOfEventStream fromView:nil];
    [_menu popUpMenuPositioningItem:nil atLocation:location inView:self];
  }
}

- (void)xhMenuItemPicked:(NSMenuItem *)sender {
  _menuPicked = YES;
  if (_menuCallback) _menuCallback->Continue((int)sender.tag, EVENTFLAG_NONE);
  _menuCallback = nullptr;
}

- (void)menuDidClose:(NSMenu *)menu {
  // 点空白/按 Esc 关掉：告诉 CEF 菜单没选中，别让渲染进程以为还开着
  if (!_menuPicked && _menuCallback) _menuCallback->Cancel();
  _menuCallback = nullptr;
  _menu = nil;
}

@end

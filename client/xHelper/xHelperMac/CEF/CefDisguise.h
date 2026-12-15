// CEF 四层伪装（docs/design/mac-apps/browser-chromium-migration.md 第三章）。
//
// 第 1 层（UA）和第 2 层（sec-ch-ua 请求头）在浏览器进程用；第 3 层（navigator.userAgentData）
// 和第 4 层（window.chrome 清理）必须在渲染进程的 OnContextCreated 里注，所以本头被
// `xHelperMac/CEF/CefBridge.mm` 和 `CEF/helper_main.mm` **两个二进制**共用 —— 只在 .mm 里
// include（用到 Foundation / ObjC++）。
//
// 版本号一律取自 cef_version.h：升级内核后 UA 与 brands 自动跟上，不会出现「UA 写死 156、内核已 160」
// 这种最隐蔽的错（10.1 的 A 档检查因此不需要再单独 grep UA 常量）。
#ifndef XH_CEF_DISGUISE_H_
#define XH_CEF_DISGUISE_H_

#import <Foundation/Foundation.h>

#include <string>
#include <vector>

#include "include/cef_render_process_handler.h"
#include "include/cef_v8.h"
#include "include/cef_version.h"

namespace xhdisguise {

/// 把 UTF-8 源码包成 JS 字符串字面量（agent 传的脚本可以含引号/换行/反斜杠，不能直接拼）。
inline std::string JsStringLiteral(const std::string &utf8) {
  std::string out;
  out.reserve(utf8.size() + 2);
  out.push_back('"');
  for (unsigned char c : utf8) {
    switch (c) {
      case '"': out += "\\\""; break;
      case '\\': out += "\\\\"; break;
      case '\n': out += "\\n"; break;
      case '\r': out += "\\r"; break;
      case '\t': out += "\\t"; break;
      default:
        if (c < 0x20) {
          char buf[8];
          snprintf(buf, sizeof(buf), "\\u%04x", c);
          out += buf;
        } else {
          out.push_back(static_cast<char>(c));  // UTF-8 多字节直接透传
        }
    }
  }
  out.push_back('"');
  return out;
}

/// 包一层 eval：既能跑表达式也能跑语句（取完成值），结果序列化成 JSON。
/// **返回的是字符串**（信封 `{"ok":true,"json":"…"}` / `{"ok":false,"error":"…"}`），
/// 不返回对象：跨回浏览器进程读 V8 对象的属性在实测里拿不到值（`GetValue("ok")` 空），
/// 只认一个字符串最省事也最稳。
inline std::string EvalWrapper(const std::string &script) {
  return "(function(){try{var __r=(0,eval)(" + JsStringLiteral(script) +
         ");return JSON.stringify({ok:true,json:JSON.stringify(__r===undefined?null:__r)});}"
         "catch(e){return JSON.stringify({ok:false,error:String((e&&e.message)||e)});}})()";
}

inline std::string ChromeVersion() {
  return std::to_string(CHROME_VERSION_MAJOR) + "." + std::to_string(CHROME_VERSION_MINOR) + "." +
         std::to_string(CHROME_VERSION_BUILD) + "." + std::to_string(CHROME_VERSION_PATCH);
}

inline std::string Major() { return std::to_string(CHROME_VERSION_MAJOR); }

// macOS 的 UA 里 OS 版本永远是冻结的 10_15_7（Apple 的 UA 精简规则），真实系统版本只出现在
// UA-CH 的 high-entropy 里 —— 别"修正"成 Mac OS X 26。
//
// Chrome 版本同理：Chrome 101 起 UA 里只报 major.0.0.0（UA reduction），完整版本只出现在
// sec-ch-ua-full-version-list 和 navigator.userAgentData 的 high-entropy 里。写成
// Chrome/156.0.8078.88 是任何真 Chrome 都不会发出的形态（见 docs/bugs/079）。
inline std::string UserAgent() {
  return "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) "
         "Chrome/" +
         Major() + ".0.0.0 Safari/537.36";
}

// 系统首选语言的标准 BCP47 形态（与 Chrome 的 navigator.language / Intl 默认 locale 对齐）：
// zh-Hans-CN → zh-CN；en-US → en-US；没有 region 时只报语言。
inline std::string PreferredLocale() {
  NSString* ident = NSLocale.preferredLanguages.firstObject;
  if (ident.length == 0) return "en-US";

  NSLocale* locale = [NSLocale localeWithLocaleIdentifier:ident];
  NSString* language = locale.languageCode;
  NSString* region = locale.regionCode;  // zh-Hans-CN → zh + CN；script 子标签由 NSLocale 自己消化
  if (language.length == 0) return "en-US";

  std::string base(language.UTF8String);
  if (region.length == 0) return base;
  return base + "-" + region.UTF8String;
}

// CEF 的 Accept-Language 默认是 en-US，不跟系统（中文系统也发 en-US），和同机真 Chrome 的
// "zh-CN,zh" 对不上 —— 对国内站点是一层额外的异常信号。跟随系统首选语言并补基础语言：
// zh-Hans-CN → "zh-CN,zh"。**这里只给语言码，不带 q 值**：CefSettings.accept_language_list
// 的契约就是「comma delimited language codes without whitespace」，q 由 CEF 生成请求头时自己补。
// 只取首选一条，Chrome 在 macOS 上的 navigator.languages 就是 [首选, 基语言]，不是全部偏好列表。
inline std::string AcceptLanguageList() {
  const std::string locale = PreferredLocale();
  const size_t dash = locale.find('-');
  if (dash == std::string::npos) return locale;
  return locale + "," + locale.substr(0, dash);
}

struct UABrand {
  std::string brand;
  std::string version;
};

// GREASE 陪跑品牌/版本/顺序按 Chromium 的算法从 major 生成
// （components/embedder_support/user_agent_utils.cc）：品牌字符和版本取模，品牌表按 major 洗牌。
// 不要再手写常量 —— 升级内核后形态会自动跟上。
inline std::vector<UABrand> BrandList(bool full_version) {
  const int seed = CHROME_VERSION_MAJOR;
  static const char* const kChars[] = {" ", "(", ":", "-", ".", "/", ")", ";", "=", "?", "_"};
  static const char* const kVersions[] = {"8", "99", "24"};
  static const int kOrders[6][3] = {
      {0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}};

  const std::string grease_brand = std::string("Not") + kChars[seed % 11] + "A" +
                                   kChars[(seed + 1) % 11] + "Brand";
  const std::string grease_version = kVersions[seed % 3];
  const std::string chromium_version = full_version ? ChromeVersion() : Major();

  const UABrand base[3] = {
      {grease_brand, full_version ? grease_version + ".0.0.0" : grease_version},
      {"Chromium", chromium_version},
      {"Google Chrome", chromium_version},
  };
  const int* order = kOrders[seed % 6];
  std::vector<UABrand> out(3);
  for (int i = 0; i < 3; ++i) out[order[i]] = base[i];
  return out;
}

inline std::string BrandsJson(bool full_version) {
  std::string out = "[";
  bool first = true;
  for (const UABrand& b : BrandList(full_version)) {
    if (!first) out += ",";
    first = false;
    out += "{\"brand\":\"" + b.brand + "\",\"version\":\"" + b.version + "\"}";
  }
  out += "]";
  return out;
}

inline std::string SecChUa() {
  std::string out;
  for (const UABrand& b : BrandList(false)) {
    if (!out.empty()) out += ", ";
    out += "\"" + b.brand + "\";v=\"" + b.version + "\"";
  }
  return out;
}

// Chrome 的 platformVersion 是完整的 major.minor.patch（Chromium GetPlatformVersion），不是 .0。
inline std::string PlatformVersion() {
  NSOperatingSystemVersion v = NSProcessInfo.processInfo.operatingSystemVersion;
  return std::to_string(v.majorVersion) + "." + std::to_string(v.minorVersion) + "." +
         std::to_string(v.patchVersion);
}

// 第 3/4 层：document-start 注入的 JS。
//
// 第 3 层只补 UA-CH 的“名义层”：保留 CEF 原生的 Navigator.userAgentData 实例，
// 只覆盖 NavigatorUAData.prototype 上的 brands/mobile/platform 和 getHighEntropyValues。
// 不碰 plugins/WebGL 这类深层指纹 —— 内核本来就是 Chromium，伪造只会制造更多不一致。
// 第 4 层不再整体替换 window.chrome（实测会被原生对象覆盖，且原生对象已经和 Chrome 同形），
// 只删 CEF 多出来的键并把键序对齐 Chrome。
inline std::string JavaScript() {
  std::string js = R"JS((function () {
  // 每层单独兜：任何一层炸了都要在 Console 里喊一声（注入失败不许静默），且不影响其它层。
  function fail(layer, e) {
    try { console.error("[cef-disguise] " + layer + " 注入失败: " + ((e && e.stack) || e)); } catch (_) {}
  }
)JS";
  js += "  var major = " + JsStringLiteral(Major()) + ", full = " +
        JsStringLiteral(ChromeVersion()) + ";\n";
  js += "  var brands = " + BrandsJson(false) + ";\n";
  js += "  var fullVersionList = " + BrandsJson(true) + ";\n";
  js += R"JS(
  try {
    // 真 Chrome 每次访问都返回新的 FrozenArray + 新的 brand 对象；
    // getHighEntropyValues / toJSON 里的 brands 则不冻结。这里也按调用给副本。
    function copyBrands() {
      return brands.map(function (b) { return { brand: b.brand, version: b.version }; });
    }
    function copyFull() {
      return fullVersionList.map(function (b) { return { brand: b.brand, version: b.version }; });
    }
    if (typeof NavigatorUAData !== "function" || !NavigatorUAData.prototype) {
      throw new Error("NavigatorUAData 不存在");
    }
    var uadProto = NavigatorUAData.prototype;
    function defineGetter(name, getter) {
      Object.defineProperty(uadProto, name,
                            { get: getter, configurable: true, enumerable: true });
    }
    defineGetter("brands", function () { return Object.freeze(copyBrands()); });
    defineGetter("mobile", function () { return false; });
    defineGetter("platform", function () { return "macOS"; });

    var extra = {
      architecture: "arm", bitness: "64", model: "",
      platformVersion: )JS";
  js += JsStringLiteral(PlatformVersion());
  js += R"JS(, uaFullVersion: full,
      wow64: false, formFactors: ["Desktop"]
    };
    Object.defineProperty(uadProto, "getHighEntropyValues", {
      value: function (hints) {
        // 真 Chrome 的契约：不管请求哪些 hint，返回对象都带低熵三项。
        var out = { brands: copyBrands(), mobile: false, platform: "macOS" };
        (hints || []).forEach(function (h) {
          if (h === "fullVersionList") out.fullVersionList = copyFull();
          else if (Object.prototype.hasOwnProperty.call(extra, h)) {
            out[h] = h === "formFactors" ? extra[h].slice() : extra[h];
          }
        });
        return Promise.resolve(out);
      },
      writable: true, configurable: true, enumerable: true
    });
    // 原生 toJSON 走 C++ 的 brand_set_，不读我们覆盖的 JS getter；必须一起换掉。
    Object.defineProperty(uadProto, "toJSON", {
      value: function () { return { brands: copyBrands(), mobile: false, platform: "macOS" }; },
      writable: true, configurable: true, enumerable: true
    });
    // CEF 156 主框架应该有原生 accessor；万一没有（或被裁掉），用同一个原型造一个，
    // 别让站点看到 navigator.userAgentData === undefined。
    if (typeof navigator !== "undefined" && !navigator.userAgentData) {
      var fallback = Object.create(uadProto);
      Object.defineProperty(Navigator.prototype, "userAgentData", {
        get: function () { return fallback; }, configurable: true, enumerable: true
      });
    }
  } catch (e) { fail("navigator.userAgentData", e); }

  try {
    // CEF 156 的原生 chrome 已经和 Chrome 同形（app/csi/loadTimes），只多一个空 runtime；
    // 不要整体替换成一个 JS 对象（原生函数和 installState 反而丢了）。
    function cleanupChrome() {
      var c = window.chrome;
      if (!c) return;
      try { delete c.runtime; } catch (_) {}
      ["setSyncEncryptionKeys", "setClientEncryptionKeys",
       "addTrustedSyncEncryptionRecoveryMethod"].forEach(function (k) {
        try { delete c[k]; } catch (_) {}
      });
      // 键序也按 Chrome：loadTimes, csi, app（原生是 app, csi, loadTimes）。
      var vals = { loadTimes: c.loadTimes, csi: c.csi, app: c.app };
      ["loadTimes", "csi", "app"].forEach(function (k) {
        try { delete c[k]; } catch (_) {}
      });
      ["loadTimes", "csi", "app"].forEach(function (k) {
        if (vals[k] === undefined) return;
        try {
          Object.defineProperty(c, k,
                                { value: vals[k], writable: true, enumerable: true, configurable: true });
        } catch (_) {}
      });
    }
    cleanupChrome();
    if (typeof queueMicrotask === "function") queueMicrotask(cleanupChrome);
    if (typeof setTimeout === "function") setTimeout(cleanupChrome, 0);
  } catch (e) { fail("window.chrome", e); }

  try {
    // CEF 是嵌入视图：Chromium 报 outerWidth/outerHeight/screenX/screenY 全是 0，
    // 这是典型的 webview / 无头浏览器信号。真 Chrome（macOS）outerWidth = innerWidth、
    // outerHeight = innerHeight + 87（tab strip + toolbar）；窗口位置给屏幕内合理值。
    function outerWidthValue() {
      return window.innerWidth;
    }
    function outerHeightValue() {
      var h = window.innerHeight + 87;
      if (h > screen.height) h = screen.height;
      if (h < window.innerHeight) h = window.innerHeight;
      return h;
    }
    Object.defineProperty(window, "outerWidth", {
      get: outerWidthValue, set: function () {}, configurable: true, enumerable: true
    });
    Object.defineProperty(window, "outerHeight", {
      get: outerHeightValue, set: function () {}, configurable: true, enumerable: true
    });
    function screenXValue() {
      var w = outerWidthValue();
      if (w >= screen.width) return 0;
      if (w > screen.availWidth) return screen.width - w;   // 全屏/超宽时贴屏幕左上
      var maxX = screen.availLeft + Math.max(0, screen.availWidth - w);
      var x = screen.availLeft + Math.round(screen.availWidth * 0.05);
      return Math.min(Math.max(x, screen.availLeft), maxX);
    }
    function screenYValue() {
      var h = outerHeightValue();
      if (h >= screen.height) return 0;
      if (h > screen.availHeight) return screen.height - h;  // 全屏/超高时贴屏幕顶部
      var maxY = screen.availTop + Math.max(0, screen.availHeight - h);
      var y = screen.availTop + Math.round(screen.availHeight * 0.03);
      return Math.min(Math.max(y, screen.availTop), maxY);
    }
    [["screenX", screenXValue], ["screenLeft", screenXValue],
     ["screenY", screenYValue], ["screenTop", screenYValue]].forEach(function (pair) {
      Object.defineProperty(window, pair[0], {
        get: pair[1], set: function () {}, configurable: true, enumerable: true
      });
    });
  } catch (e) { fail("window.outer/screen", e); }
})();)JS";
  return js;
}

/// 媒体检测第 2/3 层（三层检测里的后两层，第 1 层是域名白名单）：
/// 主引擎（CEF 标准构建）不含 H.264/AAC，非白名单站点的视频会**静默播不了**（黑屏/无声音，不报错）。
/// 这里在 document-start 注入一个探针：能力判断（`isTypeSupported`）+ `<video>` 的 error 事件，
/// 一旦发现播不了就 `console.error("XHMEDIA:…")` —— 浏览器进程的 OnConsoleMessage 接住，转成 UI 提示。
///
/// 只报"确定坏"，判断不了就当好的（宁可不提示，也不要天天误报）。
inline std::string MediaProbeJavaScript() {
  return R"JS((function () {
  function report(reason) { try { console.error("XHMEDIA:" + reason); } catch (e) {} }
  var supported = null;
  function canH264() {
    if (supported !== null) return supported;
    try {
      var mime = 'video/mp4; codecs="avc1.42E01E"';
      var byMS = !!(window.MediaSource && window.MediaSource.isTypeSupported && window.MediaSource.isTypeSupported(mime));
      var byCanPlay = document.createElement('video').canPlayType(mime) !== '';
      supported = byMS || byCanPlay;
    } catch (e) { supported = true; }   // 判断不了就当能播，不误报
    return supported;
  }
  // 第 3 层：明确的解码/源不支持（MEDIA_ERR_SRC_NOT_SUPPORTED = 4）
  document.addEventListener('error', function (ev) {
    var t = ev && ev.target;
    if (!t || (t.tagName !== 'VIDEO' && t.tagName !== 'AUDIO')) return;
    var code = t.error && t.error.code;
    if (code !== 4) return;
    report(canH264() ? 'media-src-unsupported' : 'no-h264');
  }, true);
  // 第 2 层：一开始加载就能力不符（有些站不抛 error，直接黑屏）。
  // 只对**看着像 H.264** 的源报（.mp4/.m4v/.mov），否则 VP9/WebM 页面明明能播也会被劝去兼容引擎。
  // 判不出来的（blob: / 无 src / MSE）不报 —— 真坏会落到第 3 层的 error.code 4。
  function looksLikeH264(el) {
    var src = el.currentSrc || el.src || '';
    if (!src) {
      try { var s = el.querySelector && el.querySelector('source[src]'); src = s ? s.src : ''; } catch (e) {}
    }
    return /\.(mp4|m4v|mov)([?#]|$)/i.test(src);
  }
  document.addEventListener('loadstart', function (ev) {
    var t = ev && ev.target;
    if (!t || t.tagName !== 'VIDEO') return;
    if (!canH264() && looksLikeH264(t)) report('no-h264');
  }, true);
})();)JS";
}

/// 渲染进程的注入钩子。Helper 进程在 `CefExecuteProcess` 里拿到本类（见 CEF/helper_main.mm），
/// 每个 frame（含 iframe —— 谷歌登录判定跑在 iframe 里）在上下文创建时注一次。
class XHCefRenderProcessHandler : public CefRenderProcessHandler {
 public:
  /// 浏览器进程发来的 `xh_eval`：代跑一段 JS，把结果 JSON 回给 `xh_eval_result`。
  /// CEF 的 `CefFrame::ExecuteJavaScript` 没有返回值，agent 工具（快照/点击/读正文）全靠这条通道。
  bool OnProcessMessageReceived(CefRefPtr<CefBrowser> browser,
                                CefRefPtr<CefFrame> frame,
                                CefProcessId source_process,
                                CefRefPtr<CefProcessMessage> message) override {
    if (!frame || !message) return false;
    const std::string name = message->GetName().ToString();
    const bool raw = name == "xh_eval_raw";   // 探针：直接 Eval（不套 (0,eval) wrapper）
    if (name != "xh_eval" && !raw) return false;
    CefRefPtr<CefListValue> args = message->GetArgumentList();
    if (!args || args->GetSize() < 2) return false;
    const int requestId = args->GetInt(0);
    const std::string script = args->GetString(1).ToString();

    std::string json;    // 信封 {"ok":true,"json":"…"} / {"ok":false,"error":"…"}
    std::string error;   // C++ 级失败（编译错/上下文不可用），正常为空
    CefRefPtr<CefV8Context> context = frame->GetV8Context();
    if (!context) {
      error = "渲染进程上下文不可用（页面正在导航或已崩溃）";
    } else if (!context->Enter()) {
      error = "进入 V8 上下文失败";
    } else {
      CefRefPtr<CefV8Value> result;
      CefRefPtr<CefV8Exception> exception;
      const bool ok = context->Eval(raw ? script : EvalWrapper(script), frame->GetURL(), 0,
                                    result, exception);
      context->Exit();
      if (!ok) {
        error = exception ? exception->GetMessage().ToString() : "JS 执行失败（无异常信息）";
      } else if (!result || !result->IsString()) {
        error = "JS 结果形态异常（不是信封字符串）";
      } else {
        json = result->GetStringValue().ToString();   // 信封，浏览器进程再解
      }
    }

    CefRefPtr<CefProcessMessage> reply = CefProcessMessage::Create("xh_eval_result");
    CefRefPtr<CefListValue> replyArgs = reply->GetArgumentList();
    replyArgs->SetInt(0, requestId);
    replyArgs->SetString(1, json);
    replyArgs->SetString(2, error);
    frame->SendProcessMessage(PID_BROWSER, reply);
    return true;
  }

  void OnContextCreated(CefRefPtr<CefBrowser> browser,
                        CefRefPtr<CefFrame> frame,
                        CefRefPtr<CefV8Context> context) override {
    // 同步 Eval，而不是 frame->ExecuteJavaScript：后者是投任务，"谁先跑"是赌博，赌输了页面脚本
    // 看到的就是没清洗过的 navigator/window.chrome，等于没做。此刻上下文还没执行任何页面代码。
    if (!context) return;
    if (!context->Enter()) {
      NSLog(@"[cef] 伪装注入：进入 V8 上下文失败（fatal，本 frame 未伪装）");
      return;
    }
    CefRefPtr<CefV8Value> result;
    CefRefPtr<CefV8Exception> error;
    const bool ok = context->Eval(JavaScript(), frame->GetURL(), 0, result, error);
    context->Exit();
    if (!ok) {
      NSString *reason = error ? CefStringToNSStringNoThrow(error->GetMessage()) : @"unknown";
      NSLog(@"[cef] 伪装注入失败（语法/编译错）：%@", reason);
    }

    // 媒体探针（三层检测第 2/3 层）：失败不致命，只影响"视频静默坏"的提示能力
    if (context->Enter()) {
      CefRefPtr<CefV8Value> mediaResult;
      CefRefPtr<CefV8Exception> mediaError;
      const bool mediaOK = context->Eval(MediaProbeJavaScript(), frame->GetURL(), 0, mediaResult, mediaError);
      context->Exit();
      if (!mediaOK) {
        NSString *reason = mediaError ? CefStringToNSStringNoThrow(mediaError->GetMessage()) : @"unknown";
        NSLog(@"[cef] 媒体探针注入失败：%@", reason);
      }
    }
  }

 private:
  static NSString *CefStringToNSStringNoThrow(const CefString &value) {
    return [NSString stringWithUTF8String:value.ToString().c_str()] ?: @"";
  }

  IMPLEMENT_REFCOUNTING(XHCefRenderProcessHandler);
};

}  // namespace xhdisguise

#endif  // XH_CEF_DISGUISE_H_

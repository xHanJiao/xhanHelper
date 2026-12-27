#!/bin/bash
# CEF 四层伪装 + 编解码回归（主文档第三章 + 10.2）。**每次升级 CEF 之后、以及改伪装层之后先跑这个。**
#
# 为什么必须跑：伪装是"服务端/页面看到了什么"的事，本地看代码永远是自洽的。
# 用法：
#   scripts/cef-regression.sh [xhanHelper.app 路径]     # 不给就取最新 DerivedData 的 Debug 产物
#   XH_CEF_PROBE_URL=https://postman-echo.com/headers scripts/cef-regression.sh
#
# 不覆盖的部分（要人点，脚本替不了）：
#   - 谷歌登录页输一个假邮箱，看是否照常报"找不到账号"（而不是拒绝/风控页）
#   - 百度三站（首页/地图/百科）各开一次，看有没有验证码
set -uo pipefail

cd "$(dirname "$0")/.." || exit 1

REPORT="${XH_CEF_PROBE_REPORT:-$HOME/Library/Application Support/xhanHelper-dev/cef-probe.json}"
PROBE_URL="${XH_CEF_PROBE_URL:-https://httpbin.org/headers}"
APP="${1:-}"

if [ -z "$APP" ]; then
  APP=$(ls -dt "$HOME"/Library/Developer/Xcode/DerivedData/*/Build/Products/Debug/xhanHelper.app \
        2>/dev/null | head -1)
fi
[ -n "$APP" ] && [ -d "$APP" ] || {
  echo "找不到 xhanHelper.app：先 ⌘B 构建，或把 .app 路径当第一个参数传进来" >&2
  exit 2
}

# 探针用独立 profile（`$TMPDIR/xh-cef-probe`），不碰日常实例正在用的那份，所以可以边用 app 边跑。
# 报告仍落在数据根，方便与 dev 数据对照。
if pgrep -f "$APP/Contents/MacOS/xhanHelper" >/dev/null; then
  echo "注意：xhanHelper 正在运行，探针会另开一个实例（独立 profile，不影响正在用的数据）"
fi

if ! curl -sS -o /dev/null -m 8 -I "$PROBE_URL"; then
  echo "回显地址不可达：${PROBE_URL}（用 XH_CEF_PROBE_URL=... 换一个 echo 服务）" >&2
  exit 2
fi

rm -f "$REPORT"
echo "探针启动：$APP"
echo "回显地址：$PROBE_URL"
open -n "$APP" --args "--cef-probe=$PROBE_URL"

for _ in $(seq 1 60); do
  [ -s "$REPORT" ] && break
  sleep 0.5
done

if [ ! -s "$REPORT" ]; then
  echo "FAIL 30s 内没等到报告：$REPORT" >&2
  echo "     排查：Console 里过滤 [cef] / [cef-probe]；缺 framework 时先跑 scripts/fetch-cef.sh" >&2
  exit 1
fi

if python3 - "$REPORT" "$(cat CEF_VERSION)" <<'PY'
import json, re, subprocess, sys

report_path, cef_version = sys.argv[1], sys.argv[2]
report = json.load(open(report_path))

fails = []
def check(name, ok, detail=""):
    print(("PASS " if ok else "FAIL ") + name + ("" if ok or not detail else "\n     实际：" + str(detail)[:300]))
    if not ok:
        fails.append(name)

if "error" in report:
    check("探针拿到结果", False, report["error"])
    print("\n%d 项未过" % len(fails))
    sys.exit(1)

# 内核版本是唯一事实来源（cef_version.h 编进 UA/brands，这里再对一次）
core = cef_version.split("+chromium-")[-1]      # 156.0.8078.88
major = core.split(".")[0]

# GREASE 的期望值必须从 major 算（Chromium user_agent_utils.cc）：
# 品牌字符/版本取模，品牌表按 major 洗牌。硬编码常量会在升级内核后漂。
_grease_chars = [" ", "(", ":", "-", ".", "/", ")", ";", "=", "?", "_"]
_grease_versions = ["8", "99", "24"]
_brand_orders = [(0, 1, 2), (0, 2, 1), (1, 0, 2), (1, 2, 0), (2, 0, 1), (2, 1, 0)]
_seed = int(major)
_grease_brand = "Not" + _grease_chars[_seed % 11] + "A" + _grease_chars[(_seed + 1) % 11] + "Brand"
_grease_version = _grease_versions[_seed % 3]
_base_brands = [(_grease_brand, _grease_version), ("Chromium", major), ("Google Chrome", major)]
_expected_brands = [None] * 3
_expected_full = [None] * 3
for _i, _pos in enumerate(_brand_orders[_seed % 6]):
    _brand, _ver = _base_brands[_i]
    _expected_brands[_pos] = {"brand": _brand, "version": _ver}
    _expected_full[_pos] = {"brand": _brand,
                            "version": (_grease_version + ".0.0.0") if _brand == _grease_brand else core}

# ── 第 1 层：UA
# Chrome 101 起 UA 里只报 major.0.0.0（UA reduction），完整版本只出现在 UA-CH high-entropy 里。
# 这条能抓到「UA 写成完整内核版本」的回退：真 Chrome 不会发那种形态（docs/bugs/079）。
ua = report.get("ua") or ""
check("UA 是 Chrome 精简形态（Chrome/%s.0.0.0）" % major, ("Chrome/" + major + ".0.0.0") in ua, ua)
check("UA 不是 Headless/CEF 形态", "Headless" not in ua and "Cef" not in ua, ua)
check("UA 是 macOS 冻结形态（Intel Mac OS X 10_15_7）", "Macintosh; Intel Mac OS X 10_15_7" in ua, ua)

# ── 第 2 层：服务端收到的请求头（echo 服务回显）
body = report.get("body") or ""
try:
    headers = json.loads(body).get("headers", {})
except Exception:
    headers = {}
if not headers:
    check("回显服务返回可解析的 headers JSON", False, body[:200])

def header(name):
    for k, v in headers.items():
        if k.lower() == name.lower():
            return v
    return None

ch_ua = header("Sec-Ch-Ua")
check("服务端收到 sec-ch-ua 且报 Google Chrome 同代",
      bool(ch_ua) and "Google Chrome" in ch_ua and ('v="%s"' % major) in ch_ua, ch_ua)
_expected_ch_ua = ", ".join('"%s";v="%s"' % (b["brand"], b["version"]) for b in _expected_brands)
check("服务端 sec-ch-ua 的 GREASE/顺序与 Chromium 算法一致",
      ch_ua == _expected_ch_ua, "expected=%s actual=%s" % (_expected_ch_ua, ch_ua))
check("sec-ch-ua-platform = macOS", (header("Sec-Ch-Ua-Platform") or "").strip('"') == "macOS",
      header("Sec-Ch-Ua-Platform"))
check("sec-ch-ua-mobile = ?0", header("Sec-Ch-Ua-Mobile") == "?0", header("Sec-Ch-Ua-Mobile"))
check("请求头 UA 与 navigator.userAgent 一致", header("User-Agent") == ua, header("User-Agent"))

# ── 语言：跟随系统首选语言，且请求头与 JS 一致（CEF 默认是 en-US，不跟系统）
langs = report.get("langs") or []
lang = report.get("lang") or ""
accept = header("Accept-Language") or ""
accept_tokens = [t.split(";")[0].strip() for t in accept.split(",") if t.strip()]
check("Accept-Language 已设置", bool(accept_tokens), accept)
check("Accept-Language 与 navigator.languages 一致", accept_tokens == langs,
      "header=%s js=%s" % (accept, langs))
check("navigator.language = navigator.languages[0]", bool(langs) and lang == langs[0],
      "lang=%s langs=%s" % (lang, langs))

# 期望值照 CefDisguise.h::AcceptLanguageList 的规则算：去掉 script 子标签，补基础语言。
sys_langs = []
try:
    proc = subprocess.run(["defaults", "read", "-g", "AppleLanguages"],
                          capture_output=True, text=True, timeout=5)
    if proc.returncode == 0:
        sys_langs = re.findall(r'"([^"]+)"', proc.stdout)
        if not sys_langs:
            print("note：defaults 输出无法解析，跳过跟随系统检查：%r" % proc.stdout[:120])
    else:
        print("note：defaults 读取系统语言失败（exit %d），跳过跟随系统检查：%s"
              % (proc.returncode, (proc.stderr or "").strip()[:120]))
except Exception as exc:
    print("note：取不到系统首选语言（%s），跳过跟随系统检查" % exc)
if sys_langs:
    def expected_langs(ident):
        parts = ident.split("-")
        region = next((p for p in parts[1:] if len(p) == 2 or (len(p) == 3 and p.isdigit())), None)
        if not region:
            return [parts[0]]
        return [parts[0] + "-" + region, parts[0]]
    expected = expected_langs(sys_langs[0])
    check("Accept-Language 跟随系统首选语言（%s）" % sys_langs[0], accept_tokens == expected,
          "expected=%s header=%s" % (expected, accept))
    expected_locale = expected[0]
    check("Intl 默认 locale 跟随系统（%s）" % expected_locale,
          report.get("intl") == expected_locale, report.get("intl"))
    worker = report.get("worker")
    if isinstance(worker, dict):
        check("worker Intl 跟随系统（%s）" % expected_locale,
              worker.get("intl") == expected_locale, worker.get("intl"))
        check("worker navigator.languages 与主上下文一致", worker.get("langs") == langs,
              worker.get("langs"))
    else:
        check("worker 探针返回完整对象（含 UA-CH）", False, worker)

# platformVersion 是 high-entropy，和 Intl 一样只能真机验；系统版本用 sw_vers 取。
sys_ver = ""
try:
    proc = subprocess.run(["sw_vers", "-productVersion"], capture_output=True, text=True, timeout=5)
    if proc.returncode == 0:
        sys_ver = proc.stdout.strip()
    else:
        print("note：sw_vers 读系统版本失败（exit %d），跳过 platformVersion 检查" % proc.returncode)
except Exception as exc:
    print("note：取不到系统版本（%s），跳过 platformVersion 检查" % exc)

# ── 第 3 层：navigator.userAgentData
uad = report.get("uad") or {}
brands = uad.get("brands") or []
gc = [b for b in brands if b.get("brand") == "Google Chrome"]
check("userAgentData.brands 含 Google Chrome 同代",
      bool(gc) and gc[0].get("version") == major, brands)
check("userAgentData.brands 的 GREASE/顺序与 Chromium 算法一致",
      brands == _expected_brands, "expected=%s actual=%s" % (_expected_brands, brands))
check("userAgentData.platform = macOS", uad.get("platform") == "macOS", uad.get("platform"))
check("userAgentData.mobile = false", uad.get("mobile") is False, uad.get("mobile"))
check("userAgentData 伪装成 NavigatorUAData", uad.get("tag") == "[object NavigatorUAData]", uad.get("tag"))
check("userAgentData 是原生 NavigatorUAData 实例", uad.get("instanceof") is True, uad.get("instanceof"))
check("userAgentData.brands 是冻结数组", uad.get("brandsFrozen") is True, uad.get("brandsFrozen"))
check("userAgentData.brands 每次访问是新数组", uad.get("brandsSame") is False, uad.get("brandsSame"))
check("userAgentData.brands 元素每次访问是新对象",
      uad.get("brandsElementSame") is False, uad.get("brandsElementSame"))
check("userAgentData 自身没有属性", uad.get("own") == [], uad.get("own"))
check("userAgentData.constructor = NavigatorUAData",
      uad.get("ctor") == "NavigatorUAData", uad.get("ctor"))

uad_native = report.get("uadNative") or {}
for _k in ("brands", "mobile", "platform"):
    _d = uad_native.get(_k) or {}
    check("NavigatorUAData.prototype.%s 是原生 getter（toString 不可检测）" % _k,
          _d.get("getNative") is True, _d)
for _k in ("getHighEntropyValues", "toJSON"):
    _d = uad_native.get(_k) or {}
    check("NavigatorUAData.prototype.%s 是原生函数" % _k,
          _d.get("valueNative") is True, _d)
_nav_uad = uad_native.get("navigatorUserAgentData") or {}
check("Navigator.prototype.userAgentData 是原生 accessor",
      _nav_uad.get("getNative") is True, _nav_uad)

uad_json = report.get("uadJSON")
try:
    uad_json = json.loads(uad_json) if isinstance(uad_json, str) else {}
except Exception:
    uad_json = {}
check("JSON.stringify(userAgentData) 的 brands 正确",
      uad_json.get("brands") == _expected_brands and uad_json.get("mobile") is False and
      uad_json.get("platform") == "macOS", uad_json)

he = report.get("he")
if not isinstance(he, dict):
    he = {}
check("getHighEntropyValues 返回低熵三项",
      he.get("brands") == _expected_brands and he.get("mobile") is False and
      he.get("platform") == "macOS", he)
check("getHighEntropyValues.fullVersionList 的版本/顺序正确",
      he.get("fullVersionList") == _expected_full,
      "expected=%s actual=%s" % (_expected_full, he.get("fullVersionList")))
check("getHighEntropyValues.brands 每次访问是新数组",
      report.get("heBrandsSame") is False, report.get("heBrandsSame"))
check("getHighEntropyValues.brands 不冻结",
      report.get("heBrandsFrozen") is False, report.get("heBrandsFrozen"))
check("getHighEntropyValues.fullVersionList 不冻结",
      report.get("heFullFrozen") is False, report.get("heFullFrozen"))
check("getHighEntropyValues.uaFullVersion = %s" % core, he.get("uaFullVersion") == core,
      he.get("uaFullVersion"))
if sys_ver:
    check("platformVersion 跟随系统（%s）" % sys_ver, he.get("platformVersion") == sys_ver,
          he.get("platformVersion"))
check("UA-CH architecture = arm", he.get("architecture") == "arm", he.get("architecture"))
check("UA-CH bitness = 64", he.get("bitness") == "64", he.get("bitness"))
check("UA-CH model 为空", he.get("model") == "", he.get("model"))
check("UA-CH wow64 = false", he.get("wow64") is False, he.get("wow64"))
check("UA-CH formFactors = [Desktop]", he.get("formFactors") == ["Desktop"], he.get("formFactors"))

# Worker UA-CH：CDP Emulation.setUserAgentOverride 原生接管后与主上下文一致
if isinstance(worker, dict):
    wuad = worker.get("uad") or {}
    check("Worker userAgentData.brands 含 Google Chrome 同代且 GREASE/顺序一致",
          wuad.get("brands") == _expected_brands, wuad)
    check("Worker userAgentData.platform = macOS", wuad.get("platform") == "macOS",
          wuad.get("platform"))
    check("Worker userAgentData.mobile = false", wuad.get("mobile") is False, wuad.get("mobile"))
    whe = worker.get("he") if isinstance(worker.get("he"), dict) else {}
    check("Worker getHighEntropyValues 返回低熵三项",
          whe.get("brands") == _expected_brands and whe.get("mobile") is False and
          whe.get("platform") == "macOS", whe)
    check("Worker getHighEntropyValues.fullVersionList 版本/顺序正确",
          whe.get("fullVersionList") == _expected_full,
          "expected=%s actual=%s" % (_expected_full, whe.get("fullVersionList")))
    check("Worker getHighEntropyValues.uaFullVersion = %s" % core,
          whe.get("uaFullVersion") == core, whe.get("uaFullVersion"))
    if sys_ver:
        check("Worker platformVersion 跟随系统（%s）" % sys_ver,
              whe.get("platformVersion") == sys_ver, whe.get("platformVersion"))
    check("Worker UA-CH 架构/位数/model/wow64/formFactors 正确",
          whe.get("architecture") == "arm" and whe.get("bitness") == "64" and
          whe.get("model") == "" and whe.get("wow64") is False and
          whe.get("formFactors") == ["Desktop"], whe)
    check("Worker navigator.userAgent 与主上下文一致", worker.get("ua") == ua, worker.get("ua"))

# ── 第 4 层：window.chrome
keys = report.get("chrome")
check("window.chrome 存在", isinstance(keys, list), keys)
keys = keys if isinstance(keys, list) else []
cef_only = [k for k in ("setSyncEncryptionKeys", "setClientEncryptionKeys",
                        "addTrustedSyncEncryptionRecoveryMethod") if k in keys]
check("window.chrome 没有 CEF 专属加密函数", not cef_only, keys)
check("window.chrome 键序与真 Chrome 一致", keys == ["loadTimes", "csi", "app"], keys)
check("window.chrome 没有 runtime", "runtime" not in keys, keys)
check("window.chrome.runtime 已删除", report.get("chromeRuntime") is False,
      report.get("chromeRuntime"))

# 窗口尺寸：CEF 嵌入视图会报 outerWidth/outerHeight = 0（典型 webview / 无头信号）。
dims = report.get("dims") or {}
inner = dims.get("inner") or [0, 0]
outer = dims.get("outer") or [0, 0]
screen_size = dims.get("screen") or [0, 0]
avail_left = dims.get("availLeft", 0)
avail_top = dims.get("availTop", 0)
check("outerWidth/Height 不是 0（webview 信号）", outer[0] > 0 and outer[1] > 0, dims)
check("outer 尺寸不超过屏幕",
      outer[0] <= screen_size[0] and outer[1] <= screen_size[1], dims)
check("outer 与 inner 的差像真 Chrome（87 或屏幕 clamp）",
      outer[0] == inner[0] and
      (outer[1] == inner[1] + 87 or outer[1] == screen_size[1]), dims)
min_y = avail_top if outer[1] <= dims.get("availHeight", 0) else 0
check("screenX/Y 在可用区域内且不同时为原点",
      dims.get("screenX", -1) >= avail_left and dims.get("screenY", -1) >= min_y and
      not (dims.get("screenX") == 0 and dims.get("screenY") == 0), dims)
max_right = avail_left + dims.get("availWidth", 0)
max_bottom = avail_top + dims.get("availHeight", 0)
if outer[0] > dims.get("availWidth", 0):
    max_right = screen_size[0]
if outer[1] > dims.get("availHeight", 0):
    max_bottom = screen_size[1]
check("screenX/Y 窗口不越出可用区域",
      dims.get("screenX", -1) + outer[0] <= max_right and
      dims.get("screenY", -1) + outer[1] <= max_bottom, dims)
check("screenLeft/Top 与 screenX/Y 一致",
      dims.get("screenLeft") == dims.get("screenX") and
      dims.get("screenTop") == dims.get("screenY"), dims)

# ── 编解码：官方 CEF 包这几项为空；codec 构建（D12 修订）必须能过
media = report.get("media") or {}
h264 = media.get("h264")
aac = media.get("aac")
check("H.264 可播放（codec 构建生效）", h264 in ("probably", "maybe"), h264)
check("AAC 可播放（codec 构建生效）", aac in ("probably", "maybe"), aac)
check("MSE H.264 可用", media.get("mseH264") is True, media.get("mseH264"))
if (media.get("hevc") or "") not in ("probably", "maybe"):
    print("note：HEVC canPlayType 为空（不硬失败；macOS 可能只走硬件解码）")

if fails:
    print("\n%d 项未过：%s" % (len(fails), "、".join(fails)))
    sys.exit(1)
print("\n四层伪装 + 编解码自洽。还差人眼两项：谷歌登录假邮箱、百度三站无验证码。")
PY
then :; else
  echo "回归未过，不写戳（check-cef-version.sh 会继续提示先跑回归）" >&2
  exit 1
fi

# ── 无痕会话隔离探针（本地 fixture HTTP server，能发 Set-Cookie；open -n 不继承 shell env，端口走参数）
INCOG_REPORT="${XH_CEF_INCOGNITO_REPORT:-$(dirname "$REPORT")/cef-incognito-probe.json}"
FIXTURE_DIR="$(mktemp -d "${TMPDIR:-/tmp}/xh-incognito-fixture.XXXXXX")"
FIXTURE_PORT_FILE="$FIXTURE_DIR/port"
FIXTURE_PID=""
cleanup_fixture() {
  if [ -n "$FIXTURE_PID" ]; then
    kill "$FIXTURE_PID" 2>/dev/null || true
    FIXTURE_PID=""
  fi
  rm -rf "$FIXTURE_DIR"
}
trap cleanup_fixture EXIT
python3 - "$FIXTURE_PORT_FILE" <<'PY' &
import http.server
import sys
import urllib.parse

port_file = sys.argv[1]


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        return

    def do_HEAD(self):
        self.send_response(200)
        self.end_headers()

    def do_GET(self):
        url = urllib.parse.urlparse(self.path)
        query = urllib.parse.parse_qs(url.query)
        cookies = []
        if url.path == "/set-cookie":
            http_only = query.get("http", ["0"])[0] == "1"
            values = query.get("value", ["1"])
            for idx, name in enumerate(query.get("name", [])):
                value = values[min(idx, len(values) - 1)]
                cookies.append("%s=%s; Path=/%s" % (name, value, "; HttpOnly" if http_only else ""))
        title = "Popup" if url.path == "/popup" else "Fixture"
        body = ("<!doctype html><meta charset='utf-8'><title>%s</title><h1>%s</h1>" % (title, title)).encode("utf-8")
        self.send_response(200)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        for cookie in cookies:
            self.send_header("Set-Cookie", cookie)
        self.end_headers()
        self.wfile.write(body)


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
with open(port_file, "w", encoding="utf-8") as fh:
    fh.write(str(server.server_address[1]))
server.serve_forever()
PY
FIXTURE_PID=$!
for _ in $(seq 1 40); do
  [ -s "$FIXTURE_PORT_FILE" ] && break
  sleep 0.1
done
if [ ! -s "$FIXTURE_PORT_FILE" ]; then
  echo "FAIL 本地无痕 fixture server 没有起来" >&2
  exit 1
fi
FIXTURE_URL="http://127.0.0.1:$(cat "$FIXTURE_PORT_FILE")/page"
rm -f "$INCOG_REPORT"
echo "无痕探针启动：$FIXTURE_URL"
open -n "$APP" --args "--cef-incognito-probe=$FIXTURE_URL"
for _ in $(seq 1 90); do
  [ -s "$INCOG_REPORT" ] && break
  sleep 0.5
done
if [ ! -s "$INCOG_REPORT" ]; then
  echo "FAIL 45s 内没等到无痕探针报告：$INCOG_REPORT" >&2
  exit 1
fi
cleanup_fixture
if ! python3 - "$INCOG_REPORT" <<'PY'
import json
import sys

report = json.load(open(sys.argv[1]))
fails = []


def check(name, ok, detail=""):
    print(("PASS " if ok else "FAIL ") + name + ("" if ok or not detail else "\n     实际：" + str(detail)[:300]))
    if not ok:
        fails.append(name)


def obj(key):
    value = report.get(key)
    return value if isinstance(value, dict) else {}


def cookie(key):
    return str(obj(key).get("cookie") or "")


def ls(key):
    return str(obj(key).get("ls") or "")


def names(key):
    value = report.get(key)
    return [str(x) for x in value] if isinstance(value, list) else []


if "error" in report:
    check("无痕探针拿到结果", False, report["error"])
    print("\n%d 项未过" % len(fails))
    sys.exit(1)

check("无痕会话已建立", report.get("beginIncognito") is True, report.get("beginIncognito"))
check("普通页写入 cookie/localStorage", "xh_norm=normval" in cookie("normalSet") and ls("normalSet") == "normval", obj("normalSet"))
check("无痕页读不到普通 cookie", "xh_norm" not in cookie("incognitoAInitial"), obj("incognitoAInitial"))
check("无痕页读不到普通 localStorage", ls("incognitoAInitial") == "", obj("incognitoAInitial"))
check("无痕页写入自己的 cookie", "xh_inc=incval" in cookie("incognitoASet"), obj("incognitoASet"))
check("另一张无痕页共享 cookie", "xh_inc=incval" in cookie("incognitoB"), obj("incognitoB"))
check("另一张无痕页共享 localStorage", ls("incognitoB") == "incval", obj("incognitoB"))
check("普通页读不到无痕 cookie", "xh_inc" not in cookie("normalAfterIncognito"), obj("normalAfterIncognito"))
check("普通页读不到无痕 localStorage", ls("normalAfterIncognito") == "", obj("normalAfterIncognito"))
check("无痕页 window.open 弹出 popup", report.get("popupOpened") is True and report.get("popupLoaded") is True, report.get("popupOpened"))
popup = obj("popup")
check("popup 保留 window.opener", popup.get("opener") is True, popup)
check("popup 共享无痕会话 cookie", "xh_inc=incval" in cookie("popup"), popup)
check("popup 共享无痕 localStorage", ls("popup") == "incval", popup)
check("普通页 cookiesForURLString 只含普通 cookie",
      "xh_norm_http" in names("cookiesForNormal") and "xh_inc_http" not in names("cookiesForNormal"),
      names("cookiesForNormal"))
check("无痕页 cookiesForURLString 只含无痕 cookie",
      "xh_inc_http" in names("cookiesForIncognito") and "xh_norm_http" not in names("cookiesForIncognito"),
      names("cookiesForIncognito"))
check("关完无痕重开后 cookie 已清", "xh_inc" not in cookie("afterResetIncognito"), obj("afterResetIncognito"))
check("关完无痕重开后 localStorage 已清", ls("afterResetIncognito") == "", obj("afterResetIncognito"))
check("关完无痕重开后 HttpOnly cookie 已清", "xh_inc_http" not in names("afterResetCookiesIncognito"), names("afterResetCookiesIncognito"))
check("重开无痕不影响普通 cookie", "xh_norm=normval" in cookie("afterResetNormal"), obj("afterResetNormal"))
check("重开无痕不影响普通 localStorage", ls("afterResetNormal") == "normval", obj("afterResetNormal"))
check("重开无痕不影响普通 HttpOnly cookie", "xh_norm_http" in names("afterResetCookiesNormal"), names("afterResetCookiesNormal"))
if fails:
    print("\n%d 项未过：%s" % (len(fails), "、".join(fails)))
    sys.exit(1)
print("\n无痕隔离探针通过。")
PY
then
  echo "无痕探针未过，不写戳" >&2
  exit 1
fi

# 通过才写戳：check-cef-version.sh 用它判断"装进 app 的这个版本已做过伪装回归"。
# 版本与变体都取 app 里 framework 的实际值（权威来源），读不到就退回 pin / unknown —— 但要说清，别假装验过。
STAMP="${XH_CEF_REGRESSION_STAMP:-${CEF_CACHE_DIR:-$HOME/Library/Caches/xhanHelper-cef}/regression-stamp.json}"
SHIPPED="$(/usr/bin/plutil -extract CFBundleShortVersionString raw -o - \
  "$APP/Contents/Frameworks/Chromium Embedded Framework.framework/Versions/Current/Resources/Info.plist" \
  2>/dev/null || true)"
APP_VARIANT=""
for p in "$APP/Contents/Frameworks/Chromium Embedded Framework.framework/Versions/Current/Resources/CEF_VARIANT" \
         "$APP/Contents/Frameworks/Chromium Embedded Framework.framework/Resources/CEF_VARIANT"; do
  if [ -f "$p" ]; then
    APP_VARIANT="$(tr -d '[:space:]' < "$p")"
    break
  fi
done
if [ -z "$SHIPPED" ]; then
  SHIPPED="$(cut -d+ -f1 "$(cat CEF_VERSION)")"
  echo "note：读不到 app 里 framework 的版本，戳里记 pin 的 $SHIPPED" >&2
fi
if [ -z "$APP_VARIANT" ]; then
  APP_VARIANT="unknown"
  echo "note：读不到 app 的变体标记（旧安装），戳里记 unknown；重装后再跑一次" >&2
fi
mkdir -p "$(dirname "$STAMP")"
printf '{"version":"%s","variant":"%s","pinned":"%s","at":"%s"}\n' \
  "$SHIPPED" "$APP_VARIANT" "$(cat CEF_VERSION)" "$(date +%Y-%m-%d)" > "$STAMP"
echo "戳已写：${STAMP}（${SHIPPED} / ${APP_VARIANT}）"

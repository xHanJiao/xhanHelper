import Foundation
import WebKit
import os

/// 内嵌 WebView 的 HttpOnly Cookie 认证辅助。
/// Cookie 名必须与服务端 middleware.SessionCookieName 一致（xhan_auth）。
enum XHWebViewAuth {
    static let cookieName = "xhan_auth"
    private static let log = Logger(subsystem: "com.xhan.xhanHelper", category: "webview-auth")

    /// 用 Set-Cookie 头解析出 HttpOnly Cookie：HTTPCookie(properties:) 没有 HttpOnly 键，
    /// 走 cookies(withResponseHeaderFields:for:) 才能保留 HttpOnly/SameSite 属性。
    static func makeAuthCookie(token: String, for url: URL) -> HTTPCookie? {
        let value = token.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !value.isEmpty else { return nil }
        guard !value.contains(where: { $0 == ";" || $0 == "\r" || $0 == "\n" }) else {
            log.error("refuse malformed token for auth cookie")
            return nil
        }
        let secure = url.scheme?.lowercased() == "https"
        let header = "\(cookieName)=\(value); Path=/; HttpOnly; SameSite=Lax" + (secure ? "; Secure" : "")
        guard let cookie = HTTPCookie.cookies(withResponseHeaderFields: ["Set-Cookie": header], for: url).first else {
            log.error("failed to build auth cookie host=\(url.host ?? "nil", privacy: .public)")
            return nil
        }
        return cookie
    }

    static func makeAuthCookies(token: String, webBaseURL: String) -> [HTTPCookie] {
        guard let url = URL(string: webBaseURL), let host = url.host, !host.isEmpty else {
            log.error("invalid webBaseURL for auth cookie")
            return []
        }
        guard let cookie = makeAuthCookie(token: token, for: url) else { return [] }
        return [cookie]
    }

    /// 先清同名旧 Cookie 再写入新值：换 token / 登出后不能把旧会话留在共享 CookieStore。
    @MainActor
    static func replaceAuthCookies(_ cookies: [HTTPCookie], in store: WKHTTPCookieStore) async {
        let existing = await store.allCookies()
        for old in existing where old.name == cookieName {
            await store.deleteCookie(old)
        }
        for cookie in cookies {
            await withCheckedContinuation { continuation in
                store.setCookie(cookie) {
                    continuation.resume()
                }
            }
        }
    }

    @MainActor
    static func clearAuthCookies(in store: WKHTTPCookieStore? = nil) async {
        await replaceAuthCookies([], in: store ?? WKWebsiteDataStore.default().httpCookieStore)
    }
}

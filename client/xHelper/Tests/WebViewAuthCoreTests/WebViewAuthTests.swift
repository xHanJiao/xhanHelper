import XCTest
import Foundation
@testable import WebViewAuthCore

final class WebViewAuthTests: XCTestCase {
    private func cookie(token: String, url: String) -> HTTPCookie? {
        XHWebViewAuth.makeAuthCookie(token: token, for: URL(string: url)!)
    }

    func testHTTPSAuthCookieAttrs() throws {
        let ck = try XCTUnwrap(cookie(token: "abc-123", url: "https://helper.xhanx.cn/admin"))
        XCTAssertEqual(ck.name, "xhan_auth")
        XCTAssertEqual(ck.value, "abc-123")
        XCTAssertEqual(ck.path, "/")
        XCTAssertEqual(ck.domain, "helper.xhanx.cn")
        XCTAssertTrue(ck.isHTTPOnly)
        XCTAssertTrue(ck.isSecure)
        XCTAssertEqual(ck.sameSitePolicy, HTTPCookieStringPolicy(rawValue: "lax"))
    }

    func testHTTPAuthCookieNoSecure() throws {
        let ck = try XCTUnwrap(cookie(token: "local-token", url: "http://127.0.0.1:18923/admin"))
        XCTAssertTrue(ck.isHTTPOnly)
        XCTAssertFalse(ck.isSecure)
        XCTAssertEqual(ck.domain, "127.0.0.1")
    }

    func testMalformedOrEmptyTokenRejected() {
        XCTAssertNil(cookie(token: "", url: "https://helper.xhanx.cn"))
        XCTAssertNil(cookie(token: "  ", url: "https://helper.xhanx.cn"))
        XCTAssertNil(cookie(token: "bad;token", url: "https://helper.xhanx.cn"))
        XCTAssertNil(cookie(token: "bad\ntoken", url: "https://helper.xhanx.cn"))
    }

    func testMakeAuthCookiesValidation() {
        XCTAssertTrue(XHWebViewAuth.makeAuthCookies(token: "abc", webBaseURL: "not-a-url").isEmpty)
        XCTAssertTrue(XHWebViewAuth.makeAuthCookies(token: "", webBaseURL: "https://helper.xhanx.cn").isEmpty)
        XCTAssertEqual(XHWebViewAuth.makeAuthCookies(token: "abc", webBaseURL: "https://helper.xhanx.cn").count, 1)
    }
}

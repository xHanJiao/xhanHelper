import XCTest
@testable import BrowserIncognitoPolicyCore

final class BrowserIncognitoPolicyTests: XCTestCase {
    func testHistoryAndFaviconOnlyForNormalTabs() {
        XCTAssertTrue(BrowserIncognitoPolicy.recordsHistory(isIncognito: false))
        XCTAssertFalse(BrowserIncognitoPolicy.recordsHistory(isIncognito: true))
    }

    func testAddressBarHistorySuggestionsOnlyForNormalTabs() {
        XCTAssertTrue(BrowserIncognitoPolicy.includesHistorySuggestions(isIncognito: false))
        XCTAssertFalse(BrowserIncognitoPolicy.includesHistorySuggestions(isIncognito: true))
    }

    func testClearCacheStoreSelection() {
        XCTAssertEqual(
            BrowserIncognitoPolicy.cacheClearTarget(isIncognito: false, hasIncognitoWKStore: false),
            .default)
        XCTAssertEqual(
            BrowserIncognitoPolicy.cacheClearTarget(isIncognito: false, hasIncognitoWKStore: true),
            .default)
        XCTAssertEqual(
            BrowserIncognitoPolicy.cacheClearTarget(isIncognito: true, hasIncognitoWKStore: true),
            .incognito)
        // 只有 CEF 无痕 tab 时没有 WK store：no-op，绝不回落到默认 store
        XCTAssertEqual(
            BrowserIncognitoPolicy.cacheClearTarget(isIncognito: true, hasIncognitoWKStore: false),
            .none)
    }
}

import XCTest
@testable import LocalBackendCore

final class TestInstanceTests: XCTestCase {
    func testSanitize() {
        XCTAssertEqual(TestInstance.sanitize("UITest Probe!"), "uitest-probe")
        XCTAssertNil(TestInstance.sanitize("---"))
        XCTAssertEqual(TestInstance.sanitize("A_1  B"), "a-1-b")
        XCTAssertEqual(TestInstance.sanitize(String(repeating: "a", count: 30))?.count, 20)
    }

    func testSlugFromBundleID() {
        XCTAssertEqual(TestInstance.slug(fromBundleID: "xhanx.cn.xHelperMac.dev.uitest-probe"), "uitest-probe")
        XCTAssertNil(TestInstance.slug(fromBundleID: "xhanx.cn.xHelperMac.dev"))
        XCTAssertNil(TestInstance.slug(fromBundleID: "xhanx.cn.xHelperMac"))
    }

    func testStableHash() {
        XCTAssertEqual(TestInstance.stableHash("uitest-probe"), TestInstance.stableHash("uitest-probe"))
        XCTAssertNotEqual(TestInstance.stableHash("a"), TestInstance.stableHash("b"))
    }
}

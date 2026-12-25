import XCTest
#if os(macOS)
@testable import MCPCore

final class MCPRiskPolicyTests: XCTestCase {
    func testTrustedTrueIsL2NoMandatory() {
        XCTAssertEqual(MCPRiskPolicy.level(trusted: true), 2)
        XCTAssertFalse(MCPRiskPolicy.requiresMandatory(trusted: true))
    }

    func testTrustedFalseIsL4Mandatory() {
        XCTAssertEqual(MCPRiskPolicy.level(trusted: false), 4)
        XCTAssertTrue(MCPRiskPolicy.requiresMandatory(trusted: false))
    }

    func testTrustedNilIsL4Mandatory() {
        XCTAssertEqual(MCPRiskPolicy.level(trusted: nil), 4)
        XCTAssertTrue(MCPRiskPolicy.requiresMandatory(trusted: nil))
    }
}
#endif

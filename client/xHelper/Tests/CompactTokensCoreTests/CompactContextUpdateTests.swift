import XCTest
@testable import CompactTokensCore

final class CompactContextUpdateTests: XCTestCase {
    func testSubtractsDeltaFromCurrent() {
        XCTAssertEqual(
            CompactContextUpdate.adjustedTokens(current: 30_000, tokensBefore: 25_660, tokensAfter: 16_348),
            20_688
        )
    }

    func testClampsToZeroWhenCurrentSmallerThanDelta() {
        XCTAssertEqual(
            CompactContextUpdate.adjustedTokens(current: 5_000, tokensBefore: 25_660, tokensAfter: 16_348),
            0
        )
    }

    func testNoUpdateWhenFieldsMissing() {
        XCTAssertNil(CompactContextUpdate.adjustedTokens(current: 30_000, tokensBefore: nil, tokensAfter: 16_348))
        XCTAssertNil(CompactContextUpdate.adjustedTokens(current: 30_000, tokensBefore: 25_660, tokensAfter: nil))
        XCTAssertNil(CompactContextUpdate.adjustedTokens(current: 30_000, tokensBefore: nil, tokensAfter: nil))
    }

    func testNoUpdateWhenNotReduced() {
        XCTAssertNil(CompactContextUpdate.adjustedTokens(current: 30_000, tokensBefore: 20_000, tokensAfter: 20_000))
        XCTAssertNil(CompactContextUpdate.adjustedTokens(current: 30_000, tokensBefore: 15_000, tokensAfter: 20_000))
    }

    func testZeroCurrentStaysZero() {
        XCTAssertEqual(
            CompactContextUpdate.adjustedTokens(current: 0, tokensBefore: 25_660, tokensAfter: 16_348),
            0
        )
    }
}

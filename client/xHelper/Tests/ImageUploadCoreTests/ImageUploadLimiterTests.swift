import XCTest
@testable import ImageUploadCore

@MainActor
private final class UploadState {
    var active = 0
    var maxActive = 0
}

@MainActor
final class ImageUploadLimiterTests: XCTestCase {
    func testLimitsConcurrencyAndDrainsWaiters() async {
        let limiter = ImageUploadLimiter(limit: 2)
        let state = UploadState()
        await withTaskGroup(of: Void.self) { group in
            for _ in 0..<8 {
                group.addTask { @MainActor in
                    await limiter.acquire()
                    state.active += 1
                    state.maxActive = max(state.maxActive, state.active)
                    await Task.yield()
                    state.active -= 1
                    limiter.release()
                }
            }
        }
        XCTAssertEqual(state.maxActive, 2)
        XCTAssertEqual(state.active, 0)
    }

    func testWaiterResumesOnlyAfterRelease() async {
        let limiter = ImageUploadLimiter(limit: 1)
        await limiter.acquire()

        let state = UploadState()
        let waiter = Task { @MainActor in
            await limiter.acquire()
            state.active += 1
            limiter.release()
        }
        await Task.yield()
        XCTAssertEqual(state.active, 0)

        limiter.release()
        await waiter.value
        XCTAssertEqual(state.active, 1)
    }
}

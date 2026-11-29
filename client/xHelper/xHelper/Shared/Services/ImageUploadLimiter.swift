import Foundation

/// 选图即传的并发闸：阿里云带宽有限，开满 20 个只会互相挤。
/// 超过上限的调用挂起，release 时按先来后到唤醒。
@MainActor
final class ImageUploadLimiter {
    private let limit: Int
    private var active = 0
    private var waiters: [CheckedContinuation<Void, Never>] = []

    init(limit: Int) {
        self.limit = max(1, limit)
    }

    func acquire() async {
        if active < limit {
            active += 1
            return
        }
        await withCheckedContinuation { waiters.append($0) }
    }

    func release() {
        if waiters.isEmpty {
            active = max(0, active - 1)
        } else {
            waiters.removeFirst().resume()
        }
    }
}

import XCTest
@testable import ProactiveCore

final class ProactiveReflectionTests: XCTestCase {
    private func decodeConfig(_ json: String) throws -> ProactiveReflectionConfig {
        try JSONDecoder().decode(ProactiveReflectionConfig.self, from: Data(json.utf8))
    }

    private func decodeEligible(_ json: String) throws -> ProactiveReflectionEligibleResponse {
        try JSONDecoder().decode(ProactiveReflectionEligibleResponse.self, from: Data(json.utf8))
    }

    func testConfigDecodingCodingKeysAndDefaults() throws {
        let cfg = try decodeConfig(#"{"enabled":true,"active_seconds":60,"idle_reset_seconds":90}"#)
        XCTAssertTrue(cfg.enabled)
        XCTAssertEqual(cfg.activeSeconds, 60)
        XCTAssertEqual(cfg.idleResetSeconds, 90)
        let partial = try decodeConfig(#"{"enabled":true}"#)
        XCTAssertEqual(partial.activeSeconds, 1800)
        XCTAssertEqual(partial.idleResetSeconds, 180)
        let empty = try decodeConfig("{}")
        XCTAssertFalse(empty.enabled)
    }

    func testEligibleResponseDecodingAndDateParsing() throws {
        let cooldown = try decodeEligible(#"{"accepted":false,"reason":"cooldown","next_eligible_at":"2026-12-26T10:00:00Z"}"#)
        XCTAssertFalse(cooldown.accepted)
        XCTAssertEqual(cooldown.reason, "cooldown")
        let d1 = try XCTUnwrap(ProactiveReflectionDateParser.parse(cooldown.nextEligibleAtRaw))
        XCTAssertEqual(d1.timeIntervalSince1970, 1798279200, accuracy: 0.01)
        let frac = try decodeEligible(#"{"accepted":true,"next_eligible_at":"2026-12-26T10:00:00.123Z"}"#)
        let d2 = ProactiveReflectionDateParser.parse(frac.nextEligibleAtRaw)
        XCTAssertNotNil(d2)
        let nullResp = try decodeEligible(#"{"accepted":false,"reason":"busy","next_eligible_at":null}"#)
        XCTAssertNil(nullResp.nextEligibleAtRaw)
        let missing = try decodeEligible(#"{"accepted":true}"#)
        XCTAssertTrue(missing.accepted)
        XCTAssertNil(missing.reason)
        let unknown = try decodeEligible(#"{"accepted":true,"future":"x","next_eligible_at":"2026-12-26T10:00:00Z"}"#)
        XCTAssertNotNil(ProactiveReflectionDateParser.parse(unknown.nextEligibleAtRaw))
        XCTAssertNil(ProactiveReflectionDateParser.parse("not-a-date"))
    }

    func testTrackerAccumulatesThresholdOnceAndResets() {
        let t0 = Date(timeIntervalSince1970: 1_000_000)
        let tracker = ProactiveReflectionTracker(config: ProactiveReflectionConfig(enabled: true, activeSeconds: 90, idleResetSeconds: 180))
        var reported = 0
        for i in 1...3 {
            let due = tracker.observe(now: t0.addingTimeInterval(Double(i * 30)), isSystemActive: true, idleSeconds: 10, deltaSeconds: 30)
            if due { reported += 1 }
        }
        XCTAssertEqual(reported, 1)
        XCTAssertEqual(tracker.accumulatedSeconds, 0)
        // 未到阈值不报
        XCTAssertFalse(tracker.observe(now: t0.addingTimeInterval(120), isSystemActive: true, idleSeconds: 10, deltaSeconds: 30))
        XCTAssertEqual(tracker.accumulatedSeconds, 30)
        // disabled 清零不上报
        tracker.updateConfig(ProactiveReflectionConfig(enabled: false, activeSeconds: 90, idleResetSeconds: 180))
        XCTAssertFalse(tracker.observe(now: t0.addingTimeInterval(150), isSystemActive: true, idleSeconds: 0, deltaSeconds: 60))
        XCTAssertEqual(tracker.accumulatedSeconds, 0)
    }

    func testTrackerIdleLockAndDeltaCapReset() {
        let t0 = Date(timeIntervalSince1970: 2_000_000)
        let tracker = ProactiveReflectionTracker(config: ProactiveReflectionConfig(enabled: true, activeSeconds: 180, idleResetSeconds: 180))
        // 短暂 idle ≤ reset 仍累计
        _ = tracker.observe(now: t0, isSystemActive: true, idleSeconds: 180, deltaSeconds: 60)
        XCTAssertEqual(tracker.accumulatedSeconds, 60)
        // 大 delta 被 tracker 封顶 60（不把时间跳变算进活跃）
        let triggered = tracker.observe(now: t0.addingTimeInterval(3600), isSystemActive: true, idleSeconds: 0, deltaSeconds: 3600)
        XCTAssertFalse(triggered)
        XCTAssertEqual(tracker.accumulatedSeconds, 120)
        // idle 超阈清零
        _ = tracker.observe(now: t0.addingTimeInterval(3660), isSystemActive: true, idleSeconds: 181, deltaSeconds: 30)
        XCTAssertEqual(tracker.accumulatedSeconds, 0)
        // 锁屏/睡眠清零
        _ = tracker.observe(now: t0.addingTimeInterval(3690), isSystemActive: true, idleSeconds: 0, deltaSeconds: 60)
        XCTAssertEqual(tracker.accumulatedSeconds, 60)
        _ = tracker.observe(now: t0.addingTimeInterval(3720), isSystemActive: false, idleSeconds: 0, deltaSeconds: 60)
        XCTAssertEqual(tracker.accumulatedSeconds, 0)
        // 恢复重新从 0 累计；采样失败（非有限 idle）按要求不活跃处理
        _ = tracker.observe(now: t0.addingTimeInterval(3750), isSystemActive: true, idleSeconds: .nan, deltaSeconds: 60)
        XCTAssertEqual(tracker.accumulatedSeconds, 0)
    }

    func testTrackerNextEligibleAndResponseHandling() throws {
        let t0 = Date(timeIntervalSince1970: 3_000_000)
        let tracker = ProactiveReflectionTracker(config: ProactiveReflectionConfig(enabled: true, activeSeconds: 60, idleResetSeconds: 180))
        XCTAssertTrue(tracker.observe(now: t0, isSystemActive: true, idleSeconds: 0, deltaSeconds: 60))
        let cooldownUntil = t0.addingTimeInterval(240)
        let cooldownResp = ProactiveReflectionEligibleResponse(accepted: false, reason: "cooldown", nextEligibleAt: ISO8601DateFormatter().string(from: cooldownUntil))
        tracker.markReported(now: t0, response: cooldownResp)
        XCTAssertEqual(tracker.nextEligibleAt, cooldownUntil)
        // 冷却期内不触发（继续累计但封顶）
        XCTAssertFalse(tracker.observe(now: t0.addingTimeInterval(60), isSystemActive: true, idleSeconds: 0, deltaSeconds: 60))
        XCTAssertEqual(tracker.accumulatedSeconds, 60)
        // 冷却到期后再次触发
        XCTAssertTrue(tracker.observe(now: cooldownUntil, isSystemActive: true, idleSeconds: 0, deltaSeconds: 60))
        // disabled 响应关闭 tracker
        tracker.markReported(now: cooldownUntil, response: ProactiveReflectionEligibleResponse(accepted: false, reason: "disabled"))
        XCTAssertFalse(tracker.config.enabled)
        XCTAssertNil(tracker.nextEligibleAt)
        // accepted 清 next 并重置
        let t2 = ProactiveReflectionTracker(config: ProactiveReflectionConfig(enabled: true, activeSeconds: 60, idleResetSeconds: 180))
        t2.markReported(now: t0, response: ProactiveReflectionEligibleResponse(accepted: true))
        XCTAssertNil(t2.nextEligibleAt)
        XCTAssertEqual(t2.accumulatedSeconds, 0)
        // 关闭配置立即清零
        t2.updateConfig(ProactiveReflectionConfig(enabled: false, activeSeconds: 60, idleResetSeconds: 180))
        XCTAssertEqual(t2.accumulatedSeconds, 0)
    }

    func testOwnerPolicyAndHelloOrigin() throws {
        XCTAssertEqual(ProactiveOwnerPolicy.owner(runID: "r1", origin: "reflection"), "reflection:r1")
        XCTAssertEqual(ProactiveOwnerPolicy.owner(runID: "r1", origin: "user"), "proactive:r1")
        XCTAssertEqual(ProactiveOwnerPolicy.owner(runID: "r1", origin: nil), "proactive:r1")
        XCTAssertTrue(ProactiveOwnerPolicy.isReflection("reflection:r1"))
        XCTAssertFalse(ProactiveOwnerPolicy.isReflection("proactive:r1"))
        XCTAssertFalse(ProactiveOwnerPolicy.isReflection(nil))
        let hello = try JSONDecoder().decode(ProactiveHello.self, from: Data(#"{"run_id":"r1","origin":"reflection","grant":{"version":1}}"#.utf8))
        XCTAssertEqual(hello.origin, "reflection")
    }
}

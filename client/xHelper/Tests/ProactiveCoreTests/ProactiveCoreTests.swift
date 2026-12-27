import XCTest
@testable import ProactiveCore

final class ProactiveCoreTests: XCTestCase {
    func testGrantAllowsMatchesServerFixtures() {
        let grant = ProactiveGrant(
            version: 1,
            server: ["document": ["get_document", "create_document"]],
            mcp: [ProactiveMCPGrant(server: "mi-fitness", tools: ["sync_recent", "get_health_context"])],
            client: ["fs": ["read"], "browser": ["agent_browser_open"]])
        let allow: [(String, [String: Any])] = [
            ("datetime__get_current_time", [:]),
            ("calculator__evaluate", ["expression": "1+1"]),
            ("document__create_document", ["title": "x"]),
            ("mcp__list_tools", [:]),
            ("mcp__call_tool", ["server": "mi-fitness", "tool": "sync_recent"]),
            ("fs__read", ["path": "/tmp/x"]),
            ("browser__agent_browser_open", ["url": "https://example.com"]),
        ]
        for (flat, args) in allow {
            XCTAssertTrue(ProactiveGrantCore.allows(flatName: flat, arguments: args, grant: grant), "should allow \(flat)")
        }
        let deny: [(String, [String: Any])] = [
            ("document__update_document", [:]),
            ("document__delete_document", [:]),
            ("record_memory__record_memory", [:]),
            ("task__run", [:]),
            ("shell__run", ["command": "ls"]),
            ("ui__ask_user", [:]),
            ("mcp__call_tool", ["server": "mi-fitness", "tool": "write_health"]),
            ("mcp__call_tool", ["server": "other", "tool": "sync_recent"]),
            ("fs__write", ["path": "/tmp/x"]),
            ("browser__agent_browser_click", ["tabId": "t"]),
            ("unknown__fn", [:]),
        ]
        for (flat, args) in deny {
            XCTAssertFalse(ProactiveGrantCore.allows(flatName: flat, arguments: args, grant: grant), "should deny \(flat) \(args)")
        }
        // 精确边界：call_tool 必须双字段 string
        XCTAssertFalse(ProactiveGrantCore.allows(flatName: "mcp__call_tool", arguments: ["server": "mi-fitness"], grant: grant))
        XCTAssertFalse(ProactiveGrantCore.allows(flatName: "mcp__call_tool", arguments: ["server": 1, "tool": "sync_recent"], grant: grant))
        let emptyGrant = ProactiveGrant()
        XCTAssertFalse(ProactiveGrantCore.allows(flatName: "mcp__list_tools", arguments: [:], grant: emptyGrant))
        let decision = ProactiveGrantCore.decide(flatName: "fs__write", arguments: [:], grant: grant)
        XCTAssertFalse(decision.allowed)
        XCTAssertTrue(decision.reason?.contains("permission_denied") == true)
    }

    func testNotificationPlannerSingleMergedPrivacy() {
        let items = (0..<5).map { i in
            ProactiveDeliveryItem(id: "d\(i)", kind: "result", title: "睡眠采集", body: "第\(i)条摘要 token=abc123 Authorization: Bearer xyz.abc sk-1234567890", taskName: "任务\(i)", runID: "r\(i)", createdAt: nil, expiresAt: nil)
        }
        XCTAssertNil(ProactiveNotificationPlanner.plan(newItems: [], alreadyNotified: []))
        let single = ProactiveNotificationPlanner.plan(newItems: [items[0]], alreadyNotified: [])
        XCTAssertEqual(single?.title, "睡眠采集")
        XCTAssertEqual(single?.isMerged, false)
        XCTAssertEqual(single?.deliveryIDs, ["d0"])
        XCTAssertEqual(single?.identifier, "proactive_d0")
        XCTAssertFalse(single?.body.contains("abc123") ?? true)
        XCTAssertFalse(single?.body.contains("xyz.abc") ?? true)
        XCTAssertFalse(single?.body.contains("sk-1234567890") ?? true)
        // 已通知的不重复
        XCTAssertNil(ProactiveNotificationPlanner.plan(newItems: [items[0]], alreadyNotified: ["d0"]))
        // 合并：列前 3 + 余数；userInfo 只带 ids
        let merged = ProactiveNotificationPlanner.plan(newItems: items, alreadyNotified: [])
        XCTAssertEqual(merged?.title, "主动任务有 5 条更新")
        XCTAssertEqual(merged?.isMerged, true)
        XCTAssertEqual(merged?.deliveryIDs, items.map(\.id))
        let lines = merged?.body.split(separator: "\n") ?? []
        XCTAssertEqual(lines.count, 4)
        XCTAssertTrue(lines[3].contains("还有 2 条"))
        XCTAssertTrue(merged?.body.contains("任务0：") == true)
        // 通知正文有界
        let long = ProactiveDeliveryItem(id: "long", kind: "result", title: "T", body: String(repeating: "长", count: 500), taskName: "T", runID: nil, createdAt: nil, expiresAt: nil)
        let plan = ProactiveNotificationPlanner.plan(newItems: [long], alreadyNotified: [])
        XCTAssertTrue((plan?.body.count ?? 0) <= ProactiveNotificationPlanner.maxBodyRunes + 1)
        // 重启后（alreadyNotified 为空）仍 pending 的会再次提示
        XCTAssertNotNil(ProactiveNotificationPlanner.plan(newItems: [items[0]], alreadyNotified: []))
        // alreadyNotified 混入场景
        let plan2 = ProactiveNotificationPlanner.plan(newItems: items, alreadyNotified: ["d0", "d1"])
        XCTAssertEqual(plan2?.deliveryIDs, ["d2", "d3", "d4"])
        XCTAssertEqual(plan2?.title, "主动任务有 3 条更新")
    }

    func testInAppCardPlannerOneCardPerDeliveryAndDisplayFields() {
        let items = [
            ProactiveDeliveryItem(id: "d0", kind: "result", title: "  任务 A  ", body: "  摘要 A token=abc123  ", taskName: "任务 A", runID: "r0", createdAt: nil, expiresAt: nil),
            ProactiveDeliveryItem(id: "", kind: "result", title: "空 id", body: "b", taskName: "t", runID: nil, createdAt: nil, expiresAt: nil),
            ProactiveDeliveryItem(id: "d1", kind: "result", title: "", body: String(repeating: "长", count: 400), taskName: "任务 B", runID: "r1", createdAt: nil, expiresAt: nil),
            ProactiveDeliveryItem(id: "d2", kind: "question", title: "任务 C", body: "摘要 C", taskName: "任务 C", runID: "r2", createdAt: nil, expiresAt: nil),
            ProactiveDeliveryItem(id: "d3", kind: "result", title: "任务 D", body: "摘要 D", taskName: "任务 D", runID: "r3", createdAt: nil, expiresAt: nil),
        ]
        // 一个投递一张卡；空 id 跳过；默认收本批全部；已展示过的跳过；保持原顺序
        let cards = ProactiveInAppCardPlanner.newCards(items: items, shownIDs: [])
        XCTAssertEqual(cards.map(\.id), ["d0", "d1", "d2", "d3"])
        let limited = ProactiveInAppCardPlanner.newCards(items: items, shownIDs: [], limit: 3)
        XCTAssertEqual(limited.map(\.id), ["d0", "d1", "d2"])
        let afterShown = ProactiveInAppCardPlanner.newCards(items: items, shownIDs: ["d0", "d2"])
        XCTAssertEqual(afterShown.map(\.id), ["d1", "d3"])
        XCTAssertTrue(ProactiveInAppCardPlanner.newCards(items: items, shownIDs: [], limit: 0).isEmpty)
        XCTAssertEqual(ProactiveInAppCardPlanner.maxBatchCards, 50)

        // 标题来自投递自身 title（trim），为空就没有标题；正文脱敏且有界
        XCTAssertEqual(items[0].inAppDisplayTitle, "任务 A")
        XCTAssertEqual(items[2].inAppDisplayTitle, "")
        let body = items[0].inAppPreviewBody
        XCTAssertFalse(body.contains("abc123"))
        XCTAssertTrue(body.hasPrefix("摘要 A"))
        XCTAssertLessThanOrEqual(items[2].inAppPreviewBody.count, ProactiveInAppCardPlanner.maxBodyRunes + 1)
    }

    func testPendingTapQueueDedupeRetryAndTerminal() {
        var q = ProactivePendingTapQueue()
        // 未登录也入队；同 id 连点去重
        XCTAssertTrue(q.enqueue(ids: ["a", "b", "a"]))
        XCTAssertFalse(q.enqueue(ids: ["b"]))
        XCTAssertFalse(q.enqueue(ids: [" ", ""]))
        XCTAssertNil(q.next(isLoggedIn: false, now: Date()))
        let now = Date(timeIntervalSince1970: 1000)
        XCTAssertEqual(q.next(isLoggedIn: true, now: now), ["a", "b"])
        // 失败（网络）保留并退避
        let outcome = q.fail(statusCode: nil, now: now)
        XCTAssertEqual(outcome, .retry(after: 1))
        XCTAssertNil(q.next(isLoggedIn: true, now: now))
        XCTAssertEqual(q.next(isLoggedIn: true, now: now.addingTimeInterval(1)), ["a", "b"])
        // 再次失败退避 2s
        XCTAssertEqual(q.fail(statusCode: 500, now: now), .retry(after: 2))
        // 成功后移除；同 id 可重新入队
        q.succeed()
        XCTAssertTrue(q.isEmpty)
        XCTAssertTrue(q.enqueue(ids: ["a"]))
        // 不同组按序消费
        XCTAssertTrue(q.enqueue(ids: ["c", "d"]))
        XCTAssertEqual(q.next(isLoggedIn: true, now: now), ["a"])
        q.succeed()
        XCTAssertEqual(q.next(isLoggedIn: true, now: now), ["c", "d"])
        // 404 / 410 终态丢弃
        XCTAssertEqual(q.fail(statusCode: 404, now: now), .dropped)
        XCTAssertTrue(q.isEmpty)
        XCTAssertTrue(q.enqueue(ids: ["expired"]))
        XCTAssertEqual(q.fail(statusCode: 410, now: now), .dropped)
        XCTAssertTrue(q.isEmpty)
        // 不转发：404 丢弃后下一组立即可发（不同组顺序）
        XCTAssertTrue(q.enqueue(ids: ["g1"]))
        XCTAssertTrue(q.enqueue(ids: ["g2"]))
        XCTAssertEqual(q.next(isLoggedIn: true, now: now), ["g1"])
        XCTAssertEqual(q.fail(statusCode: 404, now: now), .dropped)
        XCTAssertEqual(q.next(isLoggedIn: true, now: now), ["g2"])
    }

    func testErrorPolicyStopsOnlyOn401() {
        XCTAssertTrue(ProactiveErrorPolicy.shouldStop(statusCode: 401))
        XCTAssertFalse(ProactiveErrorPolicy.shouldStop(statusCode: 403))
        XCTAssertFalse(ProactiveErrorPolicy.shouldStop(statusCode: 404))
        XCTAssertFalse(ProactiveErrorPolicy.shouldStop(statusCode: 500))
        XCTAssertFalse(ProactiveErrorPolicy.shouldStop(statusCode: 0))
    }

    func testPollStateMachine() {
        var st = ProactivePollState(pollInterval: 30)
        let t0 = Date(timeIntervalSince1970: 1000)
        // 未登录不 poll
        XCTAssertFalse(st.beginPoll(now: t0))
        XCTAssertFalse(st.beginExecute(runID: "r1"))
        st.setLoggedIn(true)
        XCTAssertEqual(st.phase, .idle)
        XCTAssertTrue(st.beginPoll(now: t0))
        XCTAssertFalse(st.beginPoll(now: t0.addingTimeInterval(10))) // 间隔未到
        XCTAssertTrue(st.beginPoll(now: t0.addingTimeInterval(31)))
        // 执行中不 poll、不能再执行第二条流
        XCTAssertTrue(st.beginExecute(runID: "run1"))
        XCTAssertEqual(st.phase, .executing(runID: "run1"))
        XCTAssertFalse(st.beginPoll(now: t0.addingTimeInterval(100)))
        XCTAssertFalse(st.beginExecute(runID: "run2"))
        st.finishExecute(now: t0.addingTimeInterval(40))
        XCTAssertEqual(st.phase, .idle)
        XCTAssertFalse(st.beginPoll(now: t0.addingTimeInterval(50))) // 刚 finish，一个间隔内不 poll
        XCTAssertTrue(st.beginPoll(now: t0.addingTimeInterval(75)))
        // 瞬时错误不永久停：继续下轮
        st.handleTransientError(now: t0.addingTimeInterval(80))
        XCTAssertEqual(st.phase, .idle)
        XCTAssertFalse(st.beginPoll(now: t0.addingTimeInterval(90)))
        XCTAssertTrue(st.beginPoll(now: t0.addingTimeInterval(120)))
        // 401 停止，不再 poll / execute
        st.onUnauthorized()
        XCTAssertEqual(st.phase, .stopped)
        XCTAssertFalse(st.beginPoll(now: t0.addingTimeInterval(500)))
        XCTAssertFalse(st.beginExecute(runID: "x"))
        // 登出停；重新登录恢复
        st.setLoggedIn(true)
        st.setLoggedIn(false)
        XCTAssertEqual(st.phase, .stopped)
        XCTAssertFalse(st.beginPoll(now: t0.addingTimeInterval(600)))
        st.setLoggedIn(true)
        XCTAssertTrue(st.beginPoll(now: t0.addingTimeInterval(700)))
        // 执行中登出：停止并清当前 run
        XCTAssertTrue(st.beginExecute(runID: "run3"))
        st.setLoggedIn(false)
        XCTAssertEqual(st.phase, .stopped)
    }
}

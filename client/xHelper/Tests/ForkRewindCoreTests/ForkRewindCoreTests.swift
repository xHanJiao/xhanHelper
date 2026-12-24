import XCTest
@testable import ForkRewindCore

final class ForkRewindCoreTests: XCTestCase {
    func testForkTitleTruncatesTo200Scalars() {
        XCTAssertEqual(ForkRewindCore.forkTitle(sourceTitle: "原会话"), "原会话（分叉）")
        XCTAssertEqual(ForkRewindCore.forkTitle(sourceTitle: "   "), "新对话（分叉）")
        XCTAssertEqual(ForkRewindCore.forkTitle(sourceTitle: nil), "新对话（分叉）")
        for n in [198, 199, 200, 201] {
            let out = ForkRewindCore.forkTitle(sourceTitle: String(repeating: "中", count: n))
            XCTAssertEqual(out.unicodeScalars.count, 200, "source=\(n)")
            XCTAssertTrue(out.hasSuffix(ForkRewindCore.forkSuffix))
        }
        let emoji = String(repeating: "😀", count: 220)
        let out = ForkRewindCore.forkTitle(sourceTitle: emoji)
        XCTAssertEqual(out.unicodeScalars.count, 200)
        XCTAssertTrue(out.hasSuffix(ForkRewindCore.forkSuffix))
        // 组合 emoji（多 scalar）按 unicodeScalars 截断，后端 rune/200 校验不能超。
        let family = String(repeating: "👨‍👩‍👧‍👦", count: 60)
        let familyOut = ForkRewindCore.forkTitle(sourceTitle: family)
        XCTAssertLessThanOrEqual(familyOut.unicodeScalars.count, 200)
        XCTAssertEqual(familyOut.unicodeScalars.count, 200)
        XCTAssertTrue(familyOut.hasSuffix(ForkRewindCore.forkSuffix))
    }

    func testRealMessageID() {
        XCTAssertTrue(ForkRewindCore.isRealMessageID("8f0c1e2a-0001-4000-8000-000000000001"))
        XCTAssertFalse(ForkRewindCore.isRealMessageID(""))
        XCTAssertFalse(ForkRewindCore.isRealMessageID(nil))
        XCTAssertFalse(ForkRewindCore.isRealMessageID("1700000000000"))
        XCTAssertFalse(ForkRewindCore.isRealMessageID("local-1"))
        XCTAssertFalse(ForkRewindCore.isRealMessageID("local_1"))
        XCTAssertFalse(ForkRewindCore.isRealMessageID("pending-2"))
        XCTAssertFalse(ForkRewindCore.isRealMessageID("temp-3"))
        XCTAssertFalse(ForkRewindCore.isRealMessageID("voice-4"))
        XCTAssertFalse(ForkRewindCore.isRealMessageID("__streaming__"))
    }

    func testMenuState() {
        let normal = ForkRewindCore.menuState(
            role: "user", id: "m1", isHistory: true, isEphemeral: false,
            isTurnActive: false, isCompacting: false, isBusy: false)
        XCTAssertEqual(normal, ForkRewindCore.MenuState(showFork: true, showRewind: true, disabled: false))

        let ephemeral = ForkRewindCore.menuState(
            role: "user", id: "m1", isHistory: true, isEphemeral: true,
            isTurnActive: false, isCompacting: false, isBusy: false)
        XCTAssertEqual(ephemeral, ForkRewindCore.MenuState(showFork: false, showRewind: true, disabled: false))

        for busyArgs in [(true, false, false), (false, true, false), (false, false, true)] {
            let busy = ForkRewindCore.menuState(
                role: "user", id: "m1", isHistory: true, isEphemeral: false,
                isTurnActive: busyArgs.0, isCompacting: busyArgs.1, isBusy: busyArgs.2)
            XCTAssertEqual(busy, ForkRewindCore.MenuState(showFork: true, showRewind: true, disabled: true))
        }
        for role in ["assistant", "tool"] {
            let state = ForkRewindCore.menuState(
                role: role, id: "m1", isHistory: true, isEphemeral: false,
                isTurnActive: false, isCompacting: false, isBusy: false)
            XCTAssertFalse(state.showFork || state.showRewind)
        }
        let local = ForkRewindCore.menuState(
            role: "user", id: "local-x", isHistory: false, isEphemeral: false,
            isTurnActive: false, isCompacting: false, isBusy: false)
        XCTAssertFalse(local.showFork || local.showRewind)
        // 本地乐观/流式/语音临时 ID 即使标成历史消息也不可 fork/rewind。
        for tempID in ["local_1", "local-2", "voice-3", "pending-4", "__streaming__"] {
            let state = ForkRewindCore.menuState(
                role: "user", id: tempID, isHistory: true, isEphemeral: false,
                isTurnActive: false, isCompacting: false, isBusy: false)
            XCTAssertFalse(state.showFork || state.showRewind, tempID)
        }
    }

    func testRequestPathsAndBodies() {
        XCTAssertEqual(ForkRewindCore.forkPath("c1"), "/api/conversations/c1/fork")
        XCTAssertEqual(ForkRewindCore.rewindPath("c1"), "/api/conversations/c1/rewind")
        let forkBody = ForkRewindCore.forkBody(messageId: "m1", title: "标题（分叉）")
        XCTAssertEqual(forkBody["message_id"] as? String, "m1")
        XCTAssertEqual(forkBody["title"] as? String, "标题（分叉）")
        let noTitle = ForkRewindCore.forkBody(messageId: "m1", title: nil)
        XCTAssertNil(noTitle["title"])
        let rewindBody = ForkRewindCore.rewindBody(messageId: "m1")
        XCTAssertEqual(rewindBody["message_id"] as? String, "m1")
        XCTAssertNil(rewindBody["title"])
    }

    func testForkDraftSeed() {
        let full = ForkRewindCore.draftSeed(text: "目标问题", imageIdsJSON: #"["img-1","img-2","img-1","  "]"#)
        XCTAssertEqual(full, ForkDraftSeed(text: "目标问题", imageIds: ["img-1", "img-2"]))

        // 空文本带图仍保留 imageIds
        let imageOnly = ForkRewindCore.draftSeed(text: "", imageIdsJSON: #"["img-9"]"#)
        XCTAssertEqual(imageOnly, ForkDraftSeed(text: "", imageIds: ["img-9"]))

        // nil / 空串 / 空白无图
        XCTAssertEqual(ForkRewindCore.draftSeed(text: "纯文字", imageIdsJSON: nil),
                       ForkDraftSeed(text: "纯文字", imageIds: []))
        XCTAssertEqual(ForkRewindCore.draftSeed(text: "纯文字", imageIdsJSON: "  "),
                       ForkDraftSeed(text: "纯文字", imageIds: []))

        // 非法 JSON / 非字符串数组：正文保留、按空图降级
        XCTAssertEqual(ForkRewindCore.draftSeed(text: "保留正文", imageIdsJSON: "{bad"),
                       ForkDraftSeed(text: "保留正文", imageIds: []))
        XCTAssertEqual(ForkRewindCore.draftSeed(text: "保留正文", imageIdsJSON: #"[1,2]"#),
                       ForkDraftSeed(text: "保留正文", imageIds: []))
    }

    func testRewindConfirmBodyMatchesExclusiveContract() {
        XCTAssertEqual(
            ForkRewindCore.rewindConfirmBody,
            "将隐藏这条消息及之后的内容；当前会话的计划会被清空。此操作无法撤销。"
        )
        XCTAssertFalse(ForkRewindCore.rewindConfirmBody.contains("保留"))
    }

    func testRewindHiddenRangeIncludesTargetAndAnchoredCards() {
        let messages = [
            (id: "u1", createdAt: "2026-12-24T10:00:00Z"),
            (id: "a1", createdAt: "2026-12-24T10:00:01Z"),
            (id: "u2", createdAt: "2026-12-24T10:00:02Z"),
            (id: "a2", createdAt: "2026-12-24T10:00:03Z"),
        ]
        // user 目标 exclusive：目标自身（锚点卡片）与之后的消息都进入裁剪范围，更早消息保留。
        let middle = ForkRewindCore.rewindHiddenRange(messages: messages, targetMessageID: "u2")
        XCTAssertEqual(middle, ForkRewindCore.RewindHiddenRange(ids: ["u2", "a2"], since: "2026-12-24T10:00:02Z"))
        XCTAssertFalse(middle.ids.contains("u1"))
        XCTAssertFalse(middle.ids.contains("a1"))

        let first = ForkRewindCore.rewindHiddenRange(messages: messages, targetMessageID: "u1")
        XCTAssertEqual(first.ids, ["u1", "a1", "u2", "a2"])
        XCTAssertEqual(first.since, "2026-12-24T10:00:00Z")

        let last = ForkRewindCore.rewindHiddenRange(messages: messages, targetMessageID: "a2")
        XCTAssertEqual(last.ids, ["a2"])
        XCTAssertEqual(last.since, "2026-12-24T10:00:03Z")

        let missing = ForkRewindCore.rewindHiddenRange(messages: messages, targetMessageID: "nope")
        XCTAssertEqual(missing, ForkRewindCore.RewindHiddenRange(ids: [], since: nil))
    }

    func testRewindResponseDecoding() throws {
        let json = #"{"status":"rewound","conversation_id":"c1","message_id":"m1"}"#
        let resp = try JSONDecoder().decode(RewindResponse.self, from: Data(json.utf8))
        XCTAssertEqual(resp, RewindResponse(status: "rewound", conversationId: "c1", messageId: "m1"))
    }

    func testConversationForkedFromDecoding() throws {
        func decode(_ json: String) throws -> Conversation {
            try JSONDecoder().decode(Conversation.self, from: Data(json.utf8))
        }
        let base = #"{"id":"c1","user_id":"u1","title":"t","agent_id":null,"agent_name":null,"created_at":"2026-12-24T10:00:00Z","updated_at":"2026-12-24T10:00:00Z"}"#
        let old = try decode(base)
        XCTAssertNil(old.forkedFromConversationId)
        XCTAssertNil(old.forkedFromMessageId)

        let missingNulls = #"{"id":"c1","user_id":"u1","title":"t","agent_id":null,"agent_name":null,"forked_from_conversation_id":null,"forked_from_message_id":null,"created_at":"2026-12-24T10:00:00Z","updated_at":"2026-12-24T10:00:00Z"}"#
        let nulls = try decode(missingNulls)
        XCTAssertNil(nulls.forkedFromConversationId)
        XCTAssertNil(nulls.forkedFromMessageId)

        let full = #"{"id":"c2","user_id":"u1","title":"t（分叉）","agent_id":null,"agent_name":null,"mode":"work","ephemeral":false,"pinned":false,"forked_from_conversation_id":"c1","forked_from_message_id":"m1","created_at":"2026-12-24T10:00:00Z","updated_at":"2026-12-24T10:00:00Z"}"#
        let conv = try decode(full)
        XCTAssertEqual(conv.forkedFromConversationId, "c1")
        XCTAssertEqual(conv.forkedFromMessageId, "m1")
        XCTAssertEqual(conv.title, "t（分叉）")
    }
}

import XCTest
@testable import ImageCardsCore

final class ImageCardTests: XCTestCase {
    private func card(_ id: String, status: ImageCard.Status? = nil, width: Int? = nil) -> ImageCard {
        ImageCard(id: id, width: width, available: status == nil, localStatus: status)
    }

    func testDecodeServerCard() throws {
        let json = """
        {"id":"a","url":"/api/images/a/file","mime":"image/jpeg","bytes":183240,
         "width":1024,"height":1280,"ratio":"4:5","resolution":"1K","available":true}
        """
        let decoded = try JSONDecoder().decode(ImageCard.self, from: Data(json.utf8))
        XCTAssertEqual(decoded.id, "a")
        XCTAssertEqual(decoded.width, 1024)
        XCTAssertEqual(decoded.resolution, "1K")
        XCTAssertEqual(decoded.status, .ready)
        XCTAssertNil(decoded.localStatus)
    }

    func testMissingRecordIsUnavailable() throws {
        let json = """
        {"id":"gone","url":"/api/images/gone/file","mime":"","bytes":0,
         "ratio":"9:16","resolution":"2K","available":false}
        """
        let decoded = try JSONDecoder().decode(ImageCard.self, from: Data(json.utf8))
        XCTAssertEqual(decoded.status, .unavailable)
        XCTAssertEqual(decoded.subtitle, "2K · 9:16")
    }

    func testCardTitleUsesPrompt() throws {
        let json = """
        {"id":"a","url":"/api/images/a/file","mime":"image/png","bytes":1,
         "ratio":"4:3","resolution":"1K","prompt":"雪夜山谷里的小木屋，暖黄灯光","available":true}
        """
        let decoded = try JSONDecoder().decode(ImageCard.self, from: Data(json.utf8))
        XCTAssertEqual(decoded.prompt, "雪夜山谷里的小木屋，暖黄灯光")
        XCTAssertEqual(decoded.cardTitle, "雪夜山谷里的小木屋，暖黄灯光")
    }

    func testCardTitleFallsBackWithoutPrompt() {
        let ready = card("a")
        XCTAssertEqual(ready.cardTitle, "图片已生成", "老图没有 prompt，退回状态文案")
        XCTAssertEqual(card("b", status: .generating).cardTitle, "正在生成图片…")
        XCTAssertEqual(card("c", status: .error).cardTitle, "这次没有生成成功")
        let blank = ImageCard(id: "d", prompt: "  \n", available: true)
        XCTAssertEqual(blank.cardTitle, "图片已生成", "空白 prompt 也不当标题")
    }

    func testMergeKeepsOrderAndLatest() {
        let merged = ImageCard.merge(
            [card("a", width: 1), card("b", width: 2)],
            with: [card("b", width: 20), card("c", width: 3), card("a", width: 10)]
        )
        XCTAssertEqual(merged.map(\.id), ["a", "b", "c"])
        XCTAssertEqual(merged[0].width, 10)
        XCTAssertEqual(merged[1].width, 20)
    }

    func testReplacingPending() {
        let pending = ImageCard(id: "pending:call_1", ratio: "4:5", resolution: "1K", localStatus: .generating)
        let ready = ImageCard(id: "img_1", width: 1024, height: 1280, ratio: "4:5", resolution: "1K", available: true)
        var list = ImageCard.replacingPending([pending], toolCallID: "call_1", card: ready)
        XCTAssertEqual(list.count, 1)
        XCTAssertEqual(list[0].id, "img_1")
        XCTAssertEqual(list[0].status, .ready)

        list = ImageCard.replacingPending(list, toolCallID: "call_1", card: ready)
        XCTAssertEqual(list.count, 1, "同一张图不应重复")
    }

    func testToolResultFailureMarksPendingError() {
        let pending = ImageCard(id: "pending:call_1", ratio: "4:5", resolution: "1K", localStatus: .generating)
        let list = ImageCard.applyingToolResult([pending], toolCallID: "call_1", success: false,
                                                cards: nil, error: "今日生图额度已用完")
        XCTAssertEqual(list.count, 1)
        XCTAssertEqual(list[0].status, .error)
        XCTAssertEqual(list[0].localError, "今日生图额度已用完")
        XCTAssertEqual(list[0].ratio, "4:5")
    }

    func testImageCardWithoutPendingAppendsByID() {
        let first = ImageCard.replacingPending([], toolCallID: nil, card: ImageCard(id: "img_1", available: true))
        XCTAssertEqual(first.map(\.id), ["img_1"])
        let again = ImageCard.replacingPending(first, toolCallID: nil,
                                               card: ImageCard(id: "img_1", width: 1024, available: true))
        XCTAssertEqual(again.count, 1, "同一张图不应重复")
        XCTAssertEqual(again[0].width, 1024)
    }

    func testToolResultSuccessWithoutCardsMarksError() {
        let pending = ImageCard(id: "pending:call_1", ratio: "4:5", resolution: "1K", localStatus: .generating)
        let list = ImageCard.applyingToolResult([pending], toolCallID: "call_1", success: true,
                                                cards: [], error: nil)
        XCTAssertEqual(list[0].status, .error)
        XCTAssertEqual(list[0].localError, "未收到图片")
    }

    func testToolResultSuccessDedupesAgainstEvent() {
        let ready = ImageCard(id: "img_1", width: 1, available: true, localStatus: .ready)
        let authoritative = ImageCard(id: "img_1", width: 1024, height: 1280, available: true)
        let list = ImageCard.applyingToolResult([ready], toolCallID: "call_1", success: true,
                                                cards: [authoritative], error: nil)
        XCTAssertEqual(list.count, 1)
        XCTAssertEqual(list[0].width, 1024, "tool_result 应覆盖逐张事件的值")
    }

    func testDoneKeepsLocalErrorsAndServerWinsSameID() {
        let streaming = [
            ImageCard(id: "img_1", width: 1, available: true, localStatus: .ready),
            ImageCard(id: "img_2", ratio: "1:1", localStatus: .error, localError: "超时")
        ]
        let server = [
            ImageCard(id: "img_1", width: 1024, available: true),
            ImageCard(id: "img_3", width: 800, available: true)
        ]
        let list = ImageCard.forDone(streaming, server: server)
        XCTAssertEqual(list.map(\.id), ["img_1", "img_3", "img_2"])
        XCTAssertEqual(list[0].width, 1024)
        XCTAssertEqual(list[2].status, .error)
    }

    func testMarkGeneratingAsError() {
        let list = ImageCard.markGeneratingAsError(
            [card("a", status: .generating), card("b", status: .ready), card("c", status: .error)],
            message: "生成未完成"
        )
        XCTAssertEqual(list[0].status, .error)
        XCTAssertEqual(list[0].localError, "生成未完成")
        XCTAssertEqual(list[1].status, .ready)
        XCTAssertEqual(list[2].status, .error)
    }
}

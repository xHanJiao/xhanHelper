import XCTest
@testable import LocalArtifactsCore

/// worker `writes` → 卡片映射：html 出灵阅卡，document 出文档 patch；
/// 未知 kind / 缺 id 安静跳过（旧客户端兼容）。
final class WorkerWriteCardsTests: XCTestCase {

    func testHTMLCard() {
        let write = WorkerWriteCards.parse([
            "kind": "html", "id": "a1", "action": "created",
            "title": "页", "summary": "摘要"
        ])
        XCTAssertNotNil(write)
        let card = write.flatMap(WorkerWriteCards.htmlCard)
        XCTAssertEqual(card?.id, "a1")
        XCTAssertEqual(card?.title, "页")
        XCTAssertEqual(card?.summary, "摘要")
        XCTAssertNil(write.flatMap(WorkerWriteCards.documentPatch))
    }

    func testDocumentPatchCreateSemantics() {
        let write = WorkerWriteCards.parse([
            "kind": "document", "id": "d1", "action": "created",
            "title": "文档", "tags": "测试，草稿", "preview": "第一段\n第二段"
        ])
        let patch = write.flatMap(WorkerWriteCards.documentPatch)
        XCTAssertEqual(patch?.id, "d1")
        XCTAssertEqual(patch?.title, "文档")
        XCTAssertEqual(patch?.tags, ["测试", "草稿"])
        XCTAssertEqual(patch?.preview, "第一段 第二段")
    }

    func testDocumentExplicitClearTags() {
        let write = WorkerWriteCards.parse([
            "kind": "document", "id": "d1", "action": "updated", "tags": ""
        ])
        let patch = write.flatMap(WorkerWriteCards.documentPatch)
        XCTAssertEqual(patch?.tags, [])          // 空数组 = 显式清空
        XCTAssertNil(patch?.title)               // 空标题 = 保留旧值
        XCTAssertNil(patch?.preview)             // 无摘要 = 保留旧值
    }

    func testPushedActionMapsToCards() {
        let html = WorkerWriteCards.parse([
            "kind": "html", "id": "a1", "action": "pushed",
            "title": "旧页面", "summary": "摘要"
        ])
        let card = html.flatMap(WorkerWriteCards.htmlCard)
        XCTAssertEqual(card?.id, "a1")
        XCTAssertEqual(card?.title, "旧页面")
        XCTAssertEqual(card?.summary, "摘要")

        let doc = WorkerWriteCards.parse([
            "kind": "document", "id": "d1", "action": "pushed",
            "title": "旧文档", "tags": "", "preview": "正文"
        ])
        let patch = doc.flatMap(WorkerWriteCards.documentPatch)
        XCTAssertEqual(patch?.id, "d1")
        XCTAssertEqual(patch?.title, "旧文档")
        XCTAssertEqual(patch?.tags, [], "空 tags 串 = 显式清空")
        XCTAssertEqual(patch?.preview, "正文")
    }

    func testInvalidWritesSkipped() {
        XCTAssertNil(WorkerWriteCards.parse(["kind": "html"]))
        XCTAssertNil(WorkerWriteCards.parse(["id": "a1"]))
        XCTAssertNil(WorkerWriteCards.parse(["kind": "", "id": "a1"]))
        let unknown = WorkerWriteCards.parse(["kind": "bill", "id": "b1"])
        XCTAssertNotNil(unknown)
        XCTAssertNil(unknown.flatMap(WorkerWriteCards.htmlCard))
        XCTAssertNil(unknown.flatMap(WorkerWriteCards.documentPatch))
    }
}

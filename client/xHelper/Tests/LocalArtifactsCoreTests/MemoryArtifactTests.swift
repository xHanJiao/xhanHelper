import XCTest
@testable import LocalArtifactsCore

final class MemoryArtifactTests: XCTestCase {
    func testAddUsesPersistedTopicAndValue() {
        let ref = MemoryArtifactProducer.ref(
            function: "record_memory",
            args: ["topic": "入参主题", "summary": "入参摘要"],
            data: ["action": "add", "id": "mem-1", "topic": "旅行", "memory_value": "计划十月去杭州"]
        )
        XCTAssertEqual(ref?.id, "mem-1")
        XCTAssertEqual(ref?.topic, "旅行")
        XCTAssertEqual(ref?.content, "计划十月去杭州")
        XCTAssertEqual(ref?.title, "旅行")
    }

    func testUpdateFallsBackToArgsOnOldServer() {
        let ref = MemoryArtifactProducer.ref(
            function: "record_memory",
            args: ["topic": "旅行", "summary": "改期到十一月"],
            data: ["action": "update", "id": "mem-1", "summary": "改期到十一月"]
        )
        XCTAssertEqual(ref?.topic, "旅行")
        XCTAssertEqual(ref?.content, "改期到十一月")
    }

    func testNonWriteActionsReturnNil() {
        for action in ["confirm", "none", "delete"] {
            XCTAssertNil(MemoryArtifactProducer.ref(
                function: "record_memory",
                args: ["topic": "旅行", "summary": "x"],
                data: ["action": action, "id": "mem-1", "memory_value": "x"]
            ), action)
        }
    }

    func testMissingIDOrContentReturnsNil() {
        XCTAssertNil(MemoryArtifactProducer.ref(
            function: "record_memory",
            args: ["summary": "x"], data: ["action": "add", "id": ""]
        ))
        XCTAssertNil(MemoryArtifactProducer.ref(
            function: "record_memory",
            args: [:], data: ["action": "add", "id": "m"]
        ))
    }

    func testPushCardUsesDataWithoutActionOrArgs() {
        let ref = MemoryArtifactProducer.ref(
            function: "push_card",
            args: ["topic": "入参主题", "summary": "入参摘要", "id": "mem-arg"],
            data: ["id": "mem-1", "topic": "旅行", "memory_value": "计划十月去杭州"]
        )
        XCTAssertEqual(ref?.id, "mem-1")
        XCTAssertEqual(ref?.topic, "旅行")
        XCTAssertEqual(ref?.content, "计划十月去杭州")
    }

    func testPushCardRequiresIDAndMemoryValueInData() {
        XCTAssertNil(MemoryArtifactProducer.ref(
            function: "push_card",
            args: ["id": "mem-arg", "topic": "入参", "summary": "入参摘要"],
            data: ["id": "mem-1", "topic": "旅行"]
        ), "data 缺 memory_value 不能回退 args")
        XCTAssertNil(MemoryArtifactProducer.ref(
            function: "push_card",
            args: ["id": "mem-arg", "topic": "入参", "summary": "入参摘要"],
            data: ["topic": "旅行", "memory_value": "正文"]
        ), "data 缺 id 不能回退 args")
        XCTAssertNil(MemoryArtifactProducer.ref(
            function: "push_card",
            args: [:],
            data: ["id": "", "memory_value": "正文"]
        ))
    }

    func testUnknownFunctionReturnsNil() {
        XCTAssertNil(MemoryArtifactProducer.ref(
            function: "other",
            args: ["topic": "旅行", "summary": "x"],
            data: ["action": "add", "id": "mem-1", "memory_value": "x"]
        ))
    }

    func testEmptyTopicFallsBackToTitle() {
        let ref = MemoryRef(id: "m", topic: "", content: "内容")
        XCTAssertEqual(ref.title, "记忆")
    }
}

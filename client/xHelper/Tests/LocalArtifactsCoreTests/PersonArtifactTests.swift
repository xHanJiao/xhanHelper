import XCTest
@testable import LocalArtifactsCore

final class PersonArtifactTests: XCTestCase {
    func testWriteActionsProduceRef() {
        for action in ["created", "updated", "facts_added", "summary_updated", "merged"] {
            let ref = PersonArtifactProducer.ref(
                function: "record_person",
                args: ["name": "入参名", "relation": "入参关系", "circle": "入参圈"],
                data: ["action": action, "person_id": "p1", "name": "常勇", "relation": "弟弟", "circle": "家人"]
            )
            XCTAssertEqual(ref?.id, "p1", action)
            XCTAssertEqual(ref?.name, "常勇", action)
            XCTAssertEqual(ref?.relation, "弟弟", action)
            XCTAssertEqual(ref?.circle, "家人", action)
            XCTAssertEqual(ref?.action, action)
        }
    }

    func testNonWriteActionsReturnNil() {
        for action in ["none", "forgotten", "unknown"] {
            XCTAssertNil(PersonArtifactProducer.ref(
                function: "record_person",
                args: ["name": "常勇"],
                data: ["action": action, "person_id": "p1", "name": "常勇"]
            ), action)
        }
    }

    func testRequiresFunctionAndPersonID() {
        XCTAssertNil(PersonArtifactProducer.ref(
            function: "record_memory",
            args: [:],
            data: ["action": "created", "person_id": "p1"]
        ))
        XCTAssertNil(PersonArtifactProducer.ref(
            function: "record_person",
            args: ["name": "常勇"],
            data: ["action": "created", "person_id": ""]
        ))
        XCTAssertNil(PersonArtifactProducer.ref(
            function: "record_person",
            args: ["name": "常勇"],
            data: ["action": "created"]
        ))
        XCTAssertNil(PersonArtifactProducer.ref(function: "record_person", args: ["name": "常勇"], data: nil))
    }

    func testDataKeyPresenceDecidesFallbackToArgs() {
        // data 明确返回空串（如合并/清空后的空 relation）不回退 args，避免把旧关系带回来。
        let cleared = PersonArtifactProducer.ref(
            function: "record_person",
            args: ["name": "旧名", "relation": "旧关系", "circle": "旧圈"],
            data: ["action": "updated", "person_id": "p1", "name": "常勇", "relation": "", "circle": ""]
        )
        XCTAssertEqual(cleared?.name, "常勇")
        XCTAssertEqual(cleared?.relation, "")
        XCTAssertEqual(cleared?.circle, "")

        // 旧服务端 data 缺这些 key → 回退 args。
        let fallback = PersonArtifactProducer.ref(
            function: "record_person",
            args: ["name": "常勇", "relation": "弟弟", "circle": "家人"],
            data: ["action": "created", "person_id": "p1"]
        )
        XCTAssertEqual(fallback?.name, "常勇")
        XCTAssertEqual(fallback?.relation, "弟弟")
        XCTAssertEqual(fallback?.circle, "家人")
    }

    func testSubtitleAndActionLabels() {
        let full = PersonRef(id: "p1", name: "常勇", relation: "弟弟", circle: "家人", action: "created")
        XCTAssertEqual(full.title, "常勇")
        XCTAssertEqual(full.subtitle, "家人 · 弟弟")

        let circleOnly = PersonRef(id: "p1", name: "常勇", relation: "", circle: "同事", action: "updated")
        XCTAssertEqual(circleOnly.subtitle, "同事")

        let relationOnly = PersonRef(id: "p1", name: "常勇", relation: "弟弟", circle: "", action: "facts_added")
        XCTAssertEqual(relationOnly.subtitle, "弟弟")

        let labels: [(String, String)] = [
            ("created", "已记录人物"),
            ("updated", "已更新人物"),
            ("facts_added", "新增人物事实"),
            ("summary_updated", "更新人物摘要"),
            ("merged", "已合并人物卡"),
        ]
        for (action, label) in labels {
            let ref = PersonRef(id: "p1", name: "常勇", relation: "", circle: "", action: action)
            XCTAssertEqual(ref.subtitle, label, action)
        }

        let unnamed = PersonRef(id: "p1", name: "", relation: "", circle: "", action: "created")
        XCTAssertEqual(unnamed.title, "人物")
        let fallback = PersonRef(id: "p1", name: "常勇", relation: "", circle: "", action: "other")
        XCTAssertEqual(fallback.actionLabel, "人物")
    }

    func testLocalArtifactPersonRoundTripAndCardFlag() throws {
        let ref = PersonRef(id: "p1", name: "常勇", relation: "弟弟", circle: "家人", action: "created")
        let artifact = LocalArtifact.person(ref)
        XCTAssertEqual(artifact.type, .person)
        XCTAssertTrue(artifact.isCardArtifact)
        XCTAssertEqual(try LocalArtifact(type: .person, payload: artifact.payload()), artifact)
        XCTAssertNil(LocalArtifact(type: .person, payload: Data("{not json".utf8)))
    }
}

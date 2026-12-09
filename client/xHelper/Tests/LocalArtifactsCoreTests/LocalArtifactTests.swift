import XCTest
@testable import LocalArtifactsCore

final class LocalArtifactTests: XCTestCase {
    func testChartRoundTrip() throws {
        let chart = ChartData(
            type: .bar,
            title: "月度收支",
            labels: ["1月", "2月"],
            datasets: [ChartDataset(label: "支出", data: [1.5, 2.5])]
        )
        let artifact = LocalArtifact.chart(chart)
        XCTAssertEqual(artifact.type, .chart)
        XCTAssertEqual(try LocalArtifact(type: .chart, payload: artifact.payload()), artifact)
    }

    func testDocRefsRoundTrip() throws {
        let refs = [
            DocumentRef(id: "d1", title: "回归测试文档 v2", tags: ["v2", "回归测试"], preview: "标题《回归测试文档 v2》，变更记录…"),
            DocumentRef(id: "d2", title: "无标签", tags: [], preview: nil),
        ]
        let artifact = LocalArtifact.docRefs(refs)
        XCTAssertEqual(artifact.type, .docRefs)
        XCTAssertEqual(try LocalArtifact(type: .docRefs, payload: artifact.payload()), artifact)
    }

    func testEmptyDocRefsRoundTrip() throws {
        let artifact = LocalArtifact.docRefs([])
        XCTAssertEqual(try LocalArtifact(type: .docRefs, payload: artifact.payload()), artifact)
    }

    func testBillRoundTrip() throws {
        let ref = BillRef(id: "bill-1", category: "餐饮/堂食", item: "午饭", amount: 28.5)
        let artifact = LocalArtifact.bill(ref)
        XCTAssertEqual(artifact.type, .bill)
        XCTAssertEqual(try LocalArtifact(type: .bill, payload: artifact.payload()), artifact)
    }

    func testMemoryRoundTrip() throws {
        let ref = MemoryRef(id: "mem-1", topic: "旅行", content: "计划十月去杭州")
        let artifact = LocalArtifact.memory(ref)
        XCTAssertEqual(artifact.type, .memory)
        XCTAssertEqual(try LocalArtifact(type: .memory, payload: artifact.payload()), artifact)
    }

    func testUnicodePreviewAndTagsSurviveRoundTrip() throws {
        let ref = DocumentRef(id: "d", title: "标题😀", tags: ["标签", "a b"], preview: "换行 与 emoji 保留")
        let decoded = try LocalArtifact(type: .docRefs, payload: LocalArtifact.docRefs([ref]).payload())
        XCTAssertEqual(decoded, .docRefs([ref]))
    }

    func testMalformedPayloadReturnsNil() {
        XCTAssertNil(LocalArtifact(type: .docRefs, payload: Data("{not json".utf8)))
        XCTAssertNil(LocalArtifact(type: .chart, payload: Data("{not json".utf8)))
    }

    func testWrongShapePayloadReturnsNil() {
        XCTAssertNil(LocalArtifact(type: .docRefs, payload: Data(#"{"id":"x"}"#.utf8)))
        XCTAssertNil(LocalArtifact(type: .chart, payload: Data("[1,2,3]".utf8)))
    }

    /// 只有卡片类产物进横向卡片条；chart 是全宽图表，不进（也天然打断分组）
    func testIsCardArtifact() {
        XCTAssertTrue(LocalArtifact.docRefs([DocumentRef(id: "d", title: "t")]).isCardArtifact)
        XCTAssertTrue(LocalArtifact.bill(BillRef(id: "b", category: "", item: "x", amount: 1)).isCardArtifact)
        XCTAssertTrue(LocalArtifact.memory(MemoryRef(id: "m", topic: "", content: "x")).isCardArtifact)
        XCTAssertFalse(LocalArtifact.chart(ChartData(
            type: .bar, title: nil, labels: [], datasets: []
        )).isCardArtifact)
    }
}

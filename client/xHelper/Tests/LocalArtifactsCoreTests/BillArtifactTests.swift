import XCTest
@testable import LocalArtifactsCore

final class BillArtifactTests: XCTestCase {
    func testCreateUsesServerData() {
        let ref = BillArtifactProducer.ref(
            function: "create_bill",
            args: ["item": "入参午饭", "amount": 1, "category1": "入参", "category2": "入参二"],
            data: ["id": "bill-1", "item": "午饭", "amount": 28.5, "category1": "餐饮", "category2": "堂食"]
        )
        XCTAssertEqual(ref?.id, "bill-1")
        XCTAssertEqual(ref?.category, "餐饮/堂食")
        XCTAssertEqual(ref?.item, "午饭")
        XCTAssertEqual(ref?.amount, 28.5)
        XCTAssertEqual(ref?.amountText, "¥28.5")
        XCTAssertEqual(ref?.subtitle, "午饭 · ¥28.5")
    }

    func testMissingServerDataReturnsNil() {
        let ref = BillArtifactProducer.ref(
            function: "update_bill",
            args: ["id": "bill-2", "item": "打车", "amount": 42, "category1": "交通", "category2": ""],
            data: nil
        )
        XCTAssertNil(ref, "data 里没有 id 不能出卡")
    }

    func testCategoryFallsBackToSingleLevel() {
        let only1 = BillArtifactProducer.ref(
            function: "create_bill",
            args: [:],
            data: ["id": "b", "item": "房租", "amount": 3000, "category1": "居住", "category2": ""]
        )
        XCTAssertEqual(only1?.category, "居住")
        XCTAssertEqual(only1?.categoryTitle, "居住")

        let only2 = BillArtifactProducer.ref(
            function: "create_bill",
            args: [:],
            data: ["id": "b", "item": "咖啡", "amount": 18, "category1": "", "category2": "咖啡奶茶"]
        )
        XCTAssertEqual(only2?.category, "咖啡奶茶")

        let none = BillArtifactProducer.ref(
            function: "create_bill",
            args: [:],
            data: ["id": "b", "item": "其他", "amount": 1]
        )
        XCTAssertEqual(none?.categoryTitle, "未分类")
    }

    func testNonWriteAndMissingIDReturnNil() {
        XCTAssertNil(BillArtifactProducer.ref(function: "query_bills", args: [:], data: ["id": "b"]))
        XCTAssertNil(BillArtifactProducer.ref(function: "get_bill_by_id", args: [:], data: ["id": "b"]))
        XCTAssertNil(BillArtifactProducer.ref(function: "create_bill", args: ["item": "x"], data: [:]))
        XCTAssertNil(BillArtifactProducer.ref(function: "create_bill", args: [:], data: ["id": ""]))
    }

    func testPushCardUsesLightweightData() {
        let ref = BillArtifactProducer.ref(
            function: "push_card",
            args: ["id": "bill-arg"],
            data: [
                "id": "bill-1", "category1": "餐饮", "category2": "啤酒",
                "item": "精酿啤酒", "amount": 80.5,
            ]
        )
        XCTAssertEqual(ref?.id, "bill-1")
        XCTAssertEqual(ref?.category, "餐饮/啤酒")
        XCTAssertEqual(ref?.item, "精酿啤酒")
        XCTAssertEqual(ref?.amount, 80.5)
        XCTAssertEqual(ref?.subtitle, "精酿啤酒 · ¥80.5")
    }

    func testPushCardRequiresDataID() {
        XCTAssertNil(BillArtifactProducer.ref(
            function: "push_card",
            args: ["id": "bill-arg", "item": "入参", "amount": 1],
            data: nil
        ))
        XCTAssertNil(BillArtifactProducer.ref(
            function: "push_card",
            args: [:],
            data: ["id": ""]
        ))
    }

    func testAmountTextKeepsCentsAndTrimsZeros() {
        let cases: [(Double, String)] = [
            (28, "¥28"),
            (28.5, "¥28.5"),
            (28.50, "¥28.5"),
            (1234.56, "¥1,234.56"),
            (0.05, "¥0.05"),
        ]
        for (amount, expected) in cases {
            let ref = BillRef(id: "b", category: "", item: "x", amount: amount)
            XCTAssertEqual(ref.amountText, expected)
        }
        XCTAssertEqual(BillRef(id: "b", category: "", item: "x", amount: .nan).amountText, "—")
    }
}

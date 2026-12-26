import XCTest
@testable import ChatWireCore

final class ProactiveChatBodyTests: XCTestCase {
    func testApplySetsSupportsToolConfirmAndOmitsEmptyCatalog() {
        var body: [String: Any] = ["message": "hi"]
        ProactiveChatBody.apply(to: &body, mcpCatalog: nil)
        XCTAssertEqual(body["supports_tool_confirm"] as? Bool, true)
        XCTAssertNil(body["mcp_catalog"])
        var body2: [String: Any] = [:]
        ProactiveChatBody.apply(to: &body2, mcpCatalog: [])
        XCTAssertEqual(body2["supports_tool_confirm"] as? Bool, true)
        XCTAssertNil(body2["mcp_catalog"])
    }

    func testApplyAttachesCatalogPayload() {
        var body: [String: Any] = [:]
        let catalog: [[String: Any]] = [["server": "mi-fitness", "tools": [["name": "sync_recent", "description": "同步"]]]]
        ProactiveChatBody.apply(to: &body, mcpCatalog: catalog)
        let out = body["mcp_catalog"] as? [[String: Any]]
        XCTAssertEqual(out?.count, 1)
        XCTAssertEqual(out?.first?["server"] as? String, "mi-fitness")
        XCTAssertEqual(body["supports_tool_confirm"] as? Bool, true)
    }
}

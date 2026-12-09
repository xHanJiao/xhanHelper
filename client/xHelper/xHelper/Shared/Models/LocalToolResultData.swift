import Foundation

enum LocalToolResultType: String, Codable {
    case chart
    case docRefs
    case bill
    case memory
}

struct LocalToolResultData: Codable {
    let type: LocalToolResultType
    let payload: Data
}

import Foundation

enum LocalToolResultType: String, Codable {
    case chart
    case docRefs
    case bill
    case memory
    case person
}

struct LocalToolResultData: Codable {
    let type: LocalToolResultType
    let payload: Data
}

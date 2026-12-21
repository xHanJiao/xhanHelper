import Foundation

/// 桌面导入的纯逻辑：按扩展名分流、单批上限 30、并发 ≤2、部分失败/重试/取消。
/// 不依赖 SwiftUI/APIClient，SwiftPM 可直接测（Tests/ArtifactPolicyCoreTests）。

enum ImportKind: String, Equatable, Codable {
    case document
    case artifact
}

struct ImportJob: Identifiable, Equatable {
    let id: String
    let url: URL
    let kind: ImportKind
    let fileName: String
}

struct ImportRejection: Equatable {
    let fileName: String
    let reason: String
}

struct ImportPlan: Equatable {
    let jobs: [ImportJob]
    let rejections: [ImportRejection]
    var isEmpty: Bool { jobs.isEmpty }
}

enum ImportPlanner {
    static let maxFiles = 30

    static func kind(forExtension ext: String) -> ImportKind? {
        switch ext.lowercased() {
        case "md", "markdown": return .document
        case "html", "htm": return .artifact
        default: return nil
        }
    }

    static func kind(for url: URL) -> ImportKind? {
        kind(forExtension: url.pathExtension)
    }

    /// 按扩展名分流；`allowedKinds == nil` 时两者都收（通用入口），否则只收本面板允许的类型。
    /// 单批最多 `maxFiles` 个，超出部分进 rejections（不静默丢）。
    static func makePlan(urls: [URL], allowedKinds: Set<ImportKind>? = nil, maxFiles: Int = ImportPlanner.maxFiles) -> ImportPlan {
        var jobs: [ImportJob] = []
        var rejections: [ImportRejection] = []
        let limit = max(0, maxFiles)
        for url in urls {
            let name = url.lastPathComponent.isEmpty ? url.path : url.lastPathComponent
            guard let kind = kind(for: url) else {
                rejections.append(ImportRejection(fileName: name, reason: "不支持的文件类型（仅支持 .md / .markdown / .html / .htm）"))
                continue
            }
            if let allowedKinds, !allowedKinds.contains(kind) {
                let hint = allowedKinds == [.document] ? "此面板仅支持 .md / .markdown" : "此面板仅支持 .html / .htm"
                rejections.append(ImportRejection(fileName: name, reason: hint))
                continue
            }
            if jobs.count >= limit {
                rejections.append(ImportRejection(fileName: name, reason: "一次最多导入 \(limit) 个文件，已忽略超出部分"))
                continue
            }
            jobs.append(ImportJob(id: "\(url.standardizedFileURL.path)#\(jobs.count)", url: url, kind: kind, fileName: name))
        }
        return ImportPlan(jobs: jobs, rejections: rejections)
    }
}

enum ImportJobOutcome: Equatable {
    case success(warnings: [ImportWarning])
    case failure(String)
}

struct ImportRecord: Equatable {
    let job: ImportJob
    let outcome: ImportJobOutcome
}

struct ImportFailure: Equatable {
    let fileName: String
    let kind: ImportKind?
    let message: String
}

struct ImportBatchResult: Equatable {
    let records: [ImportRecord]
    let rejections: [ImportRejection]

    var succeeded: Int {
        records.filter { if case .success = $0.outcome { return true }; return false }.count
    }

    var failedJobs: [ImportJob] {
        records.filter { if case .failure = $0.outcome { return true }; return false }.map(\.job)
    }

    var failures: [ImportFailure] {
        var out: [ImportFailure] = rejections.map { ImportFailure(fileName: $0.fileName, kind: nil, message: $0.reason) }
        for r in records {
            if case .failure(let msg) = r.outcome {
                out.append(ImportFailure(fileName: r.job.fileName, kind: r.job.kind, message: msg))
            }
        }
        return out
    }

    var warnings: [ImportWarning] {
        var out: [ImportWarning] = []
        for r in records {
            if case .success(let ws) = r.outcome { out.append(contentsOf: ws) }
        }
        return out
    }

    /// 成功 N / 失败 M（失败含校验拒绝 + 请求失败）。
    var summaryText: String {
        "成功 \(succeeded) / 失败 \(failures.count)"
    }
}

extension ImportWarning {
    /// 展示文案：「被移除的外链图片（2）」。
    var displayText: String {
        count > 1 ? "\(message)（\(count)）" : message
    }
}

/// 导入执行器：按 maxConcurrency 分批并发；单个失败不影响其余；支持取消（停止调度后续批次）与重试失败项。
final class ImportBatchRunner {
    typealias Importer = (ImportJob) async -> ImportJobOutcome

    let maxConcurrency: Int
    private let importer: Importer
    /// 进度回调（done, total）；在 runner 执行上下文回调，UI 侧自行切回主线程。
    var onProgress: ((Int, Int) -> Void)?

    init(maxConcurrency: Int = 2, importer: @escaping Importer) {
        self.maxConcurrency = max(1, maxConcurrency)
        self.importer = importer
    }

    func run(plan: ImportPlan) async -> ImportBatchResult {
        await runJobs(plan.jobs, rejections: plan.rejections, priorRecords: [])
    }

    /// 重试失败项：保留已成功记录与拒绝项，只重跑 failed 的作业。
    func retry(result: ImportBatchResult) async -> ImportBatchResult {
        let kept = result.records.filter { if case .success = $0.outcome { return true }; return false }
        let retryJobs = result.failedJobs
        return await runJobs(retryJobs, rejections: result.rejections, priorRecords: kept)
    }

    private func runJobs(_ jobs: [ImportJob], rejections: [ImportRejection], priorRecords: [ImportRecord]) async -> ImportBatchResult {
        var records = priorRecords
        let total = jobs.count
        var done = 0
        var index = 0
        onProgress?(0, total)
        while index < total {
            if Task.isCancelled {
                for job in jobs[index...] {
                    records.append(ImportRecord(job: job, outcome: .failure("已取消")))
                    done += 1
                    onProgress?(done, total)
                }
                break
            }
            let end = min(index + maxConcurrency, total)
            let chunk = Array(jobs[index..<end])
            let outcomes = await withTaskGroup(of: (Int, ImportJobOutcome).self) { group -> [ImportJobOutcome] in
                for (offset, job) in chunk.enumerated() {
                    group.addTask { [importer] in
                        if Task.isCancelled { return (offset, .failure("已取消")) }
                        return (offset, await importer(job))
                    }
                }
                var out = Array(repeating: ImportJobOutcome.failure("已取消"), count: chunk.count)
                for await (offset, outcome) in group {
                    out[offset] = outcome
                }
                return out
            }
            for (offset, job) in chunk.enumerated() {
                records.append(ImportRecord(job: job, outcome: outcomes[offset]))
                done += 1
                onProgress?(done, total)
            }
            index = end
        }
        return ImportBatchResult(records: records, rejections: rejections)
    }
}

/// 读本地导入文件：限制 2MB、处理 security-scoped URL；错误文案给用户看。
enum ImportFileReader {
    static let maxBytes = 2 << 20

    static func read(url: URL, maxBytes: Int = ImportFileReader.maxBytes) throws -> Data {
        let scoped = url.startAccessingSecurityScopedResource()
        defer { if scoped { url.stopAccessingSecurityScopedResource() } }
        let values = try? url.resourceValues(forKeys: [.fileSizeKey, .isRegularFileKey])
        if let isRegular = values?.isRegularFile, !isRegular {
            throw NSError(domain: "ImportFileReader", code: 400, userInfo: [NSLocalizedDescriptionKey: "不是普通文件"])
        }
        if let size = values?.fileSize, size > maxBytes {
            throw NSError(domain: "ImportFileReader", code: 413, userInfo: [NSLocalizedDescriptionKey: "文件过大（上限 2MB）"])
        }
        let data: Data
        do {
            data = try Data(contentsOf: url)
        } catch {
            throw NSError(domain: "ImportFileReader", code: 400,
                          userInfo: [NSLocalizedDescriptionKey: "读取文件失败：\(error.localizedDescription)"])
        }
        if data.count > maxBytes {
            throw NSError(domain: "ImportFileReader", code: 413, userInfo: [NSLocalizedDescriptionKey: "文件过大（上限 2MB）"])
        }
        return data
    }
}

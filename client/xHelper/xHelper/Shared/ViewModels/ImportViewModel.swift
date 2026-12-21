import Combine
import Foundation
import SwiftUI

/// 桌面导入（macOS v1）：多选/拖拽 → 按扩展名分流 → 并发 ≤2 逐文件 POST → 进度/结果（成功 N / 失败 M）。
@MainActor
final class ImportViewModel: ObservableObject {
    @Published private(set) var isRunning = false
    @Published private(set) var completed = 0
    @Published private(set) var total = 0
    @Published private(set) var lastResult: ImportBatchResult?
    @Published var showResult = false

    var progressText: String {
        isRunning ? "导入中 \(completed)/\(total)" : ""
    }

    /// 开始一批导入。返回最终结果（空选择/正在导入返回 nil）。
    func start(urls: [URL], allowedKinds: Set<ImportKind>, baseURL: String, token: String) async -> ImportBatchResult? {
        guard !isRunning else { return nil }
        let plan = ImportPlanner.makePlan(urls: urls, allowedKinds: allowedKinds)
        guard !plan.jobs.isEmpty || !plan.rejections.isEmpty else { return nil }
        configure(baseURL: baseURL, token: token)
        return await execute { runner in
            await runner.run(plan: plan)
        }
    }

    /// 重试失败项（保留已成功项与拒绝列表）。
    func retry(baseURL: String, token: String) async -> ImportBatchResult? {
        guard !isRunning, let result = lastResult, !result.failedJobs.isEmpty else { return nil }
        configure(baseURL: baseURL, token: token)
        return await execute { runner in
            await runner.retry(result: result)
        }
    }

    private func execute(_ body: (ImportBatchRunner) async -> ImportBatchResult) async -> ImportBatchResult {
        let runner = makeRunner()
        isRunning = true
        completed = 0
        total = 0
        defer { isRunning = false }
        let result = await body(runner)
        completed = result.records.count + result.rejections.count
        total = completed
        lastResult = result
        showResult = true
        return result
    }

    private func makeRunner() -> ImportBatchRunner {
        // 凭据在构造闭包时从当前配置注入（调用方在 start 前设置）
        let api = APIClient(baseURL: pendingBaseURL, token: pendingToken)
        let runner = ImportBatchRunner(maxConcurrency: 2) { job in
            do {
                let data = try ImportFileReader.read(url: job.url)
                switch job.kind {
                case .document:
                    let resp = try await api.importDocument(fileName: job.fileName, data: data)
                    return .success(warnings: resp.warnings)
                case .artifact:
                    let resp = try await api.importArtifact(fileName: job.fileName, data: data)
                    return .success(warnings: resp.warnings)
                }
            } catch {
                return .failure(error.localizedDescription)
            }
        }
        runner.onProgress = { [weak self] done, total in
            Task { @MainActor [weak self] in
                self?.completed = done
                self?.total = total
            }
        }
        return runner
    }

    private var pendingBaseURL = ""
    private var pendingToken = ""

    private func configure(baseURL: String, token: String) {
        pendingBaseURL = baseURL
        pendingToken = token
    }
}

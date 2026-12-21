import SwiftUI

/// 导入结果面板：成功 N / 失败 M + 原因 + warnings（可重试失败项）。
struct ImportResultView: View {
    @ObservedObject var viewModel: ImportViewModel
    let onRetry: () -> Void
    let onClose: () -> Void

    private var result: ImportBatchResult? { viewModel.lastResult }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack {
                Text("导入结果").font(.headline)
                Spacer()
                if let result {
                    Text(result.summaryText).font(.subheadline).foregroundColor(.secondary)
                }
            }

            if viewModel.isRunning {
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    Text(viewModel.progressText).font(.caption).foregroundColor(.secondary)
                }
            }

            if let result {
                if !result.failures.isEmpty {
                    Text("失败项").font(.caption.weight(.semibold)).foregroundColor(.secondary)
                    ScrollView {
                        VStack(alignment: .leading, spacing: 6) {
                            ForEach(Array(result.failures.enumerated()), id: \.offset) { _, failure in
                                VStack(alignment: .leading, spacing: 2) {
                                    Text(failure.fileName).font(.system(size: 12, weight: .medium))
                                    Text(failure.message).font(.system(size: 11)).foregroundColor(.secondary)
                                        .fixedSize(horizontal: false, vertical: true)
                                }
                            }
                        }
                        .frame(maxWidth: .infinity, alignment: .leading)
                    }
                    .frame(maxHeight: 180)
                }
                let warnings = result.warnings
                if !warnings.isEmpty {
                    Text("提示（warnings）").font(.caption.weight(.semibold)).foregroundColor(.secondary)
                    ScrollView {
                        VStack(alignment: .leading, spacing: 4) {
                            ForEach(warnings) { w in
                                Text("· \(w.displayText)").font(.system(size: 11)).foregroundColor(.secondary)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                        }
                        .frame(maxWidth: .infinity, alignment: .leading)
                    }
                    .frame(maxHeight: 160)
                }
                if result.failures.isEmpty && warnings.isEmpty {
                    Text("全部导入成功。").font(.system(size: 12)).foregroundColor(.secondary)
                }
            }

            HStack {
                if let result, !result.failedJobs.isEmpty {
                    Button("重试失败项") { onRetry() }
                        .disabled(viewModel.isRunning)
                }
                Spacer()
                Button("关闭") { onClose() }
            }
        }
        .padding(16)
        .frame(minWidth: 360, minHeight: 240)
    }
}

import AppKit
import SnapFindCore
import SwiftUI

struct MenuBarView: View {
    @ObservedObject var viewModel: SearchViewModel
    @FocusState private var isSearchFocused: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            headerBar
            searchField
            contentArea
            Divider()
            footerBar
        }
        .padding(12)
        .frame(width: 440)
        .task {
            isSearchFocused = true
            await viewModel.refreshHealth()
        }
    }

    private var headerBar: some View {
        HStack(spacing: 8) {
            Circle()
                .fill(viewModel.health != nil ? Color.green : Color.red)
                .frame(width: 8, height: 8)

            if let health = viewModel.health {
                Text("\(health.documents) docs · \(health.chunks) chunks")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            } else {
                Text("Daemon offline")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }

            Spacer()

            Picker("", selection: $viewModel.mode) {
                ForEach(SearchMode.allCases) { mode in
                    Text(mode.label).tag(mode)
                }
            }
            .pickerStyle(.segmented)
            .labelsHidden()
            .frame(width: 170)

            Button {
                Task { await viewModel.triggerReindex() }
            } label: {
                if viewModel.isReindexing {
                    ProgressView()
                        .controlSize(.small)
                } else {
                    Image(systemName: "arrow.clockwise")
                }
            }
            .buttonStyle(.borderless)
            .help("Reindex local files")
            .disabled(viewModel.isReindexing)
        }
    }

    private var searchField: some View {
        HStack(spacing: 8) {
            Image(systemName: "magnifyingglass")
                .foregroundStyle(.secondary)

            TextField("Search local files offline…", text: $viewModel.query)
                .textFieldStyle(.plain)
                .font(.system(size: 14))
                .focused($isSearchFocused)

            if viewModel.isSearching {
                ProgressView()
                    .controlSize(.small)
            } else if !viewModel.query.isEmpty {
                Button {
                    viewModel.clearQuery()
                } label: {
                    Image(systemName: "xmark.circle.fill")
                        .foregroundStyle(.secondary)
                }
                .buttonStyle(.borderless)
            }
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 8)
        .background(Color(nsColor: .controlBackgroundColor))
        .clipShape(RoundedRectangle(cornerRadius: 8))
        .overlay(
            RoundedRectangle(cornerRadius: 8)
                .stroke(Color.primary.opacity(0.12), lineWidth: 1)
        )
    }

    @ViewBuilder
    private var contentArea: some View {
        if let err = viewModel.errorMessage, viewModel.health == nil {
            offlineState(message: err)
        } else if let err = viewModel.errorMessage {
            Text(err)
                .font(.caption)
                .foregroundStyle(.red)
                .padding(.vertical, 8)
        } else if viewModel.query.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            VStack(alignment: .leading, spacing: 4) {
                Text("Type a natural-language or keyword query.")
                    .font(.callout)
                    .foregroundStyle(.secondary)
                Text("Socket: \(viewModel.client.socketPath)")
                    .font(.caption2)
                    .foregroundStyle(.tertiary)
                    .lineLimit(1)
                    .truncationMode(.middle)
            }
            .padding(.vertical, 12)
        } else if viewModel.hits.isEmpty && !viewModel.isSearching {
            Text("No local matches found.")
                .font(.callout)
                .foregroundStyle(.secondary)
                .padding(.vertical, 12)
        } else {
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 6) {
                    ForEach(viewModel.hits) { hit in
                        hitRow(hit)
                    }
                }
            }
            .frame(maxHeight: 300)
        }
    }

    private func offlineState(message: String) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(message)
                .font(.caption)
                .foregroundStyle(.secondary)
            HStack {
                Text("go run ./cmd/snapfind -serve -dir ~/Documents -pdf")
                    .font(.system(size: 10, design: .monospaced))
                    .lineLimit(1)
                    .truncationMode(.middle)
                    .padding(6)
                    .background(Color(nsColor: .textBackgroundColor))
                    .clipShape(RoundedRectangle(cornerRadius: 6))

                Button("Copy") {
                    viewModel.copyDaemonCommand()
                }
                .controlSize(.small)

                Button("Retry") {
                    Task { await viewModel.refreshHealth() }
                }
                .controlSize(.small)
            }
        }
        .padding(.vertical, 6)
    }

    private func hitRow(_ hit: SearchHit) -> some View {
        HStack(alignment: .top, spacing: 8) {
            VStack(alignment: .leading, spacing: 3) {
                HStack(spacing: 6) {
                    Text(hit.fileName)
                        .font(.system(size: 13, weight: .semibold))
                        .lineLimit(1)

                    Spacer()

                    if let vRank = hit.vectorRank {
                        badge("vec #\(vRank)")
                    }
                    if let lRank = hit.lexicalRank {
                        badge("bm25 #\(lRank)")
                    }
                    Text(String(format: "%.3f", hit.score))
                        .font(.system(size: 10, design: .monospaced))
                        .foregroundStyle(.secondary)
                }

                Text("\(hit.parentDirectory)  [\(hit.startByte):\(hit.endByte)]")
                    .font(.system(size: 10))
                    .foregroundStyle(.tertiary)
                    .lineLimit(1)
                    .truncationMode(.middle)

                Text(hit.snippet)
                    .font(.system(size: 11))
                    .foregroundStyle(.secondary)
                    .lineLimit(2)
            }

            Button {
                viewModel.revealInFinder(hit)
            } label: {
                Image(systemName: "folder")
                    .foregroundStyle(.secondary)
            }
            .buttonStyle(.borderless)
            .help("Reveal in Finder")
        }
        .padding(8)
        .background(Color(nsColor: .controlBackgroundColor).opacity(0.65))
        .clipShape(RoundedRectangle(cornerRadius: 8))
        .contentShape(Rectangle())
        .onTapGesture {
            viewModel.openFile(hit)
        }
    }

    private func badge(_ text: String) -> some View {
        Text(text)
            .font(.system(size: 9, weight: .medium, design: .monospaced))
            .padding(.horizontal, 4)
            .padding(.vertical, 1)
            .background(Color.accentColor.opacity(0.14))
            .foregroundStyle(Color.accentColor)
            .clipShape(RoundedRectangle(cornerRadius: 4))
    }

    private var footerBar: some View {
        HStack {
            if let ms = viewModel.lastElapsedMS {
                Text(String(format: "%.2f ms", ms))
                    .font(.system(size: 10, design: .monospaced))
                    .foregroundStyle(.secondary)
            } else if let status = viewModel.statusMessage {
                Text(status)
                    .font(.caption2)
                    .foregroundStyle(.secondary)
            } else {
                Text("100% offline · Unix socket")
                    .font(.caption2)
                    .foregroundStyle(.tertiary)
            }

            Spacer()

            Button("Quit") {
                NSApplication.shared.terminate(nil)
            }
            .buttonStyle(.borderless)
            .font(.caption)
        }
    }
}

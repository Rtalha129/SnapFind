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
        .padding(14)
        .frame(width: 480)
        .onKeyPress(.downArrow) {
            viewModel.moveSelection(by: 1)
            return .handled
        }
        .onKeyPress(.upArrow) {
            viewModel.moveSelection(by: -1)
            return .handled
        }
        .onKeyPress(.return) {
            viewModel.openSelectedHit()
            return .handled
        }
        .onKeyPress(.escape) {
            if !viewModel.query.isEmpty {
                viewModel.clearQuery()
                return .handled
            }
            return .ignored
        }
        .task {
            isSearchFocused = true
            await viewModel.refreshHealth()
        }
    }

    private var headerBar: some View {
        HStack(spacing: 8) {
            Circle()
                .fill(statusColor)
                .frame(width: 8, height: 8)

            VStack(alignment: .leading, spacing: 1) {
                if let health = viewModel.health {
                    Text(health.documents == 0 ? "0 files indexed" : "\(health.documents) docs · \(health.chunks) passages")
                        .font(.system(size: 11, weight: .medium))
                        .foregroundStyle(.primary)
                    if !health.displayRoots.isEmpty {
                        Text(health.displayRoots)
                            .font(.system(size: 10))
                            .foregroundStyle(.tertiary)
                            .lineLimit(1)
                            .truncationMode(.middle)
                    }
                } else {
                    Text("Engine offline")
                        .font(.system(size: 11, weight: .medium))
                        .foregroundStyle(.secondary)
                }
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
            .help("Scan folders for new or updated files")
            .disabled(viewModel.isReindexing)
        }
    }

    private var statusColor: Color {
        guard let health = viewModel.health else { return .red }
        return health.documents > 0 ? .green : .orange
    }

    private var searchField: some View {
        HStack(spacing: 8) {
            Image(systemName: "magnifyingglass")
                .foregroundStyle(.secondary)
                .font(.system(size: 14, weight: .medium))

            TextField("Search inside your PDFs, Word docs, and notes…", text: $viewModel.query)
                .textFieldStyle(.plain)
                .font(.system(size: 14))
                .focused($isSearchFocused)

            if viewModel.isSearching {
                ProgressView()
                    .controlSize(.small)
            } else if !viewModel.query.isEmpty {
                Button {
                    viewModel.clearQuery()
                    isSearchFocused = true
                } label: {
                    Image(systemName: "xmark.circle.fill")
                        .foregroundStyle(.secondary)
                }
                .buttonStyle(.borderless)
            }
        }
        .padding(.horizontal, 11)
        .padding(.vertical, 9)
        .background(Color(nsColor: .controlBackgroundColor))
        .clipShape(RoundedRectangle(cornerRadius: 10))
        .overlay(
            RoundedRectangle(cornerRadius: 10)
                .stroke(isSearchFocused ? Color.accentColor.opacity(0.6) : Color.primary.opacity(0.12), lineWidth: 1.2)
        )
    }

    @ViewBuilder
    private var contentArea: some View {
        if let err = viewModel.errorMessage, viewModel.health == nil {
            offlineState(message: err)
        } else if let health = viewModel.health, health.documents == 0 {
            emptyIndexState(roots: health.displayRoots)
        } else if let err = viewModel.errorMessage {
            Text(err)
                .font(.caption)
                .foregroundStyle(.red)
                .padding(.vertical, 8)
        } else if viewModel.query.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            idleState
        } else if viewModel.hits.isEmpty && !viewModel.isSearching {
            VStack(alignment: .leading, spacing: 4) {
                Text("No matches found for \"\(viewModel.query)\"")
                    .font(.callout.weight(.medium))
                Text("Try fewer words or switch to Exact / Hybrid mode.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            .padding(.vertical, 14)
        } else {
            ScrollViewReader { proxy in
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 5) {
                        ForEach(Array(viewModel.hits.enumerated()), id: \.element.id) { idx, hit in
                            hitRow(hit, isSelected: viewModel.selectedIndex == idx, isHovered: viewModel.hoveredHitID == hit.id)
                                .id(idx)
                                .onHover { hovering in
                                    viewModel.hoveredHitID = hovering ? hit.id : (viewModel.hoveredHitID == hit.id ? nil : viewModel.hoveredHitID)
                                    if hovering {
                                        viewModel.selectedIndex = idx
                                    }
                                }
                        }
                    }
                    .padding(.vertical, 2)
                }
                .frame(maxHeight: 340)
                .onChange(of: viewModel.selectedIndex) { _, newIdx in
                    if let newIdx {
                        withAnimation(.easeOut(duration: 0.1)) {
                            proxy.scrollTo(newIdx, anchor: .center)
                        }
                    }
                }
            }
        }
    }

    private var idleState: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text("Type what you remember — SnapFind searches inside your files offline.")
                .font(.callout)
                .foregroundStyle(.secondary)

            HStack(spacing: 12) {
                Label("↑↓ navigate", systemImage: "arrow.up.arrow.down")
                Label("Return open", systemImage: "return")
                Label("Esc clear", systemImage: "escape")
            }
            .font(.caption2)
            .foregroundStyle(.tertiary)
        }
        .padding(.vertical, 12)
    }

    private func emptyIndexState(roots: String) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Label("Nothing indexed yet", systemImage: "folder.badge.questionmark")
                .font(.callout.weight(.semibold))
                .foregroundStyle(.orange)
            Text("Checked \(roots.isEmpty ? "the configured folder" : roots) for .md, .txt, .pdf, and .docx files. Make sure the folder isn't empty and macOS allows Terminal access under Privacy & Security → Files and Folders.")
                .font(.caption)
                .foregroundStyle(.secondary)
            HStack {
                Button("Copy ~/Downloads command") {
                    viewModel.copyDaemonCommand()
                }
                .controlSize(.small)

                Button("Rescan") {
                    Task { await viewModel.triggerReindex() }
                }
                .controlSize(.small)
            }
        }
        .padding(10)
        .background(Color.orange.opacity(0.08))
        .clipShape(RoundedRectangle(cornerRadius: 8))
    }

    private func offlineState(message: String) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text(message)
                .font(.caption)
                .foregroundStyle(.secondary)
            HStack(spacing: 6) {
                Text("go run ./cmd/snapfind -serve -dir ~/Documents,~/Downloads -pdf")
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

    private func hitRow(_ hit: SearchHit, isSelected: Bool, isHovered: Bool) -> some View {
        HStack(alignment: .top, spacing: 10) {
            Image(systemName: hit.iconName)
                .font(.system(size: 16))
                .foregroundStyle(isSelected ? Color.accentColor : Color.secondary)
                .frame(width: 20, height: 22)
                .padding(.top, 2)

            VStack(alignment: .leading, spacing: 3) {
                HStack(spacing: 6) {
                    Text(hit.fileName)
                        .font(.system(size: 13, weight: .semibold))
                        .lineLimit(1)

                    Spacer()

                    if hit.lexicalRank != nil {
                        badge("keyword", tint: .blue)
                    }
                    if hit.vectorRank != nil {
                        badge("meaning", tint: .purple)
                    }
                }

                Text(hit.snippet)
                    .font(.system(size: 11.5))
                    .foregroundStyle(.secondary)
                    .lineLimit(2)

                Text(hit.parentDirectory)
                    .font(.system(size: 10))
                    .foregroundStyle(.tertiary)
                    .lineLimit(1)
                    .truncationMode(.middle)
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
        .padding(9)
        .background(rowBackground(isSelected: isSelected, isHovered: isHovered))
        .clipShape(RoundedRectangle(cornerRadius: 8))
        .overlay(
            RoundedRectangle(cornerRadius: 8)
                .stroke(isSelected ? Color.accentColor.opacity(0.45) : Color.clear, lineWidth: 1)
        )
        .contentShape(Rectangle())
        .onTapGesture {
            viewModel.openFile(hit)
        }
        .help("\(hit.filePath) [bytes \(hit.startByte):\(hit.endByte)] score=\(String(format: "%.4f", hit.score))")
    }

    private func rowBackground(isSelected: Bool, isHovered: Bool) -> Color {
        if isSelected {
            return Color.accentColor.opacity(0.14)
        }
        if isHovered {
            return Color(nsColor: .controlBackgroundColor).opacity(0.9)
        }
        return Color(nsColor: .controlBackgroundColor).opacity(0.55)
    }

    private func badge(_ text: String, tint: Color) -> some View {
        Text(text)
            .font(.system(size: 9, weight: .medium))
            .padding(.horizontal, 5)
            .padding(.vertical, 1.5)
            .background(tint.opacity(0.14))
            .foregroundStyle(tint)
            .clipShape(Capsule())
    }

    private var footerBar: some View {
        HStack {
            if let ms = viewModel.lastElapsedMS {
                Text(String(format: "Found in %.2f ms", ms))
                    .font(.system(size: 10, design: .monospaced))
                    .foregroundStyle(.secondary)
            } else if let status = viewModel.statusMessage {
                Text(status)
                    .font(.caption2)
                    .foregroundStyle(.secondary)
            } else {
                Label("Private · stays on your Mac", systemImage: "lock.fill")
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

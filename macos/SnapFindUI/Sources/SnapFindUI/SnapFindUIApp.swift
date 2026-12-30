import AppKit
import SwiftUI

@main
struct SnapFindUIApp: App {
    @StateObject private var viewModel = SearchViewModel()

    init() {
        // Keep SnapFind strictly in the macOS menu bar with no Dock icon.
        NSApplication.shared.setActivationPolicy(.accessory)
    }

    var body: some Scene {
        MenuBarExtra("SnapFind", systemImage: "magnifyingglass") {
            MenuBarView(viewModel: viewModel)
        }
        .menuBarExtraStyle(.window)
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import AppKit
import SwiftTerm
import SwiftUI

struct TerminalPanel: View {
    var server: String

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: Metrics.panel, style: .continuous)
        TerminalSurface(server: server)
            .padding(.leading, 14).padding(.vertical, 12).padding(.trailing, 4)
            .background(SwiftUI.Color(hex: 0x161714), in: shape)
            .overlay { shape.strokeBorder(.white.opacity(0.10)) }
            .clipShape(shape)
            .environment(\.colorScheme, .dark)
            .accessibilityLabel("Terminal on \(server)")
    }
}

/// The terminal emulator. What the user types goes to the session, what the
/// session prints comes back in.
private struct TerminalSurface: NSViewRepresentable {
    var server: String

    func makeCoordinator() -> Session { Session() }

    func makeNSView(context: Context) -> TerminalView {
        let view = TerminalView(frame: .init(x: 0, y: 0, width: 560, height: 400))
        view.font = .monospacedSystemFont(ofSize: 13, weight: .regular)
        view.nativeBackgroundColor = NSColor(SwiftUI.Color(hex: 0x161714))
        view.nativeForegroundColor = NSColor(Glow.text)
        view.caretColor = NSColor(Glow.accent)
        view.selectedTextBackgroundColor = NSColor(Glow.accent.opacity(0.35))
        view.terminalDelegate = context.coordinator
        view.feed(text: Demo.terminal(server))
        return view
    }

    func updateNSView(_ view: TerminalView, context: Context) {}

    final class Session: NSObject, @preconcurrency TerminalViewDelegate {
        func send(source: TerminalView, data: ArraySlice<UInt8>) { source.feed(byteArray: data) }
        func sizeChanged(source: TerminalView, newCols: Int, newRows: Int) {}
        func setTerminalTitle(source: TerminalView, title: String) {}
        func hostCurrentDirectoryUpdate(source: TerminalView, directory: String?) {}
        func scrolled(source: TerminalView, position: Double) {}
        func requestOpenLink(source: TerminalView, link: String, params: [String: String]) {
            if let url = URL(string: link), ["http", "https"].contains(url.scheme) { NSWorkspace.shared.open(url) }
        }
        func bell(source: TerminalView) { NSSound.beep() }
        func clipboardCopy(source: TerminalView, content: Data) {
            guard let text = String(data: content, encoding: .utf8) else { return }
            NSPasteboard.general.clearContents()
            NSPasteboard.general.setString(text, forType: .string)
        }
        /// A server may not read what is on the clipboard.
        func clipboardRead(source: TerminalView) -> Data? { nil }
        func iTermContent(source: TerminalView, content: ArraySlice<UInt8>) {}
        func rangeChanged(source: TerminalView, startY: Int, endY: Int) {}
    }
}

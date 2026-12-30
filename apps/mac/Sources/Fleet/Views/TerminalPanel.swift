// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import AppKit
import FleetKit
import SwiftTerm
import SwiftUI

/// The terminal on one server, in a window that is opened on purpose.
struct TerminalWindow: View {
    @Environment(AppModel.self) private var model
    var server: String

    var body: some View {
        let inFront = model.terminals.inFront.contains(server)
        TerminalPanel(server: server).id(server).padding(8).background(SwiftUI.Color(hex: 0x121213)).background(InFront(on: inFront))
            // Whoever types has to know where.
            .navigationTitle(server).navigationSubtitle([model.server(server)?.group, model.server(server)?.system].compactMap(\.self).filter { !$0.isEmpty }.joined(separator: ", "))
            .toolbar {
                ToolbarItem(placement: .primaryAction) {
                    Toggle(isOn: Binding(get: { inFront }, set: { if $0 { model.terminals.inFront.insert(server) } else { model.terminals.inFront.remove(server) } })) { Label("Keep in front", systemImage: inFront ? "pin.fill" : "pin").labelStyle(.titleAndIcon) }
                        .help(inFront ? "It stays above all other windows. Click to let it go behind them" : "Stays above all other windows, also those of other apps")
                }
            }
            .preferredColorScheme(.dark).frame(minWidth: 420, minHeight: 240)
    }
}

/// Holds its window above all others, or lets it go again.
private struct InFront: NSViewRepresentable {
    var on: Bool
    func makeNSView(context: Context) -> Holder { Holder() }
    func updateNSView(_ view: Holder, context: Context) { view.on = on }

    final class Holder: NSView {
        var on = false { didSet { apply() } }
        override func viewDidMoveToWindow() { super.viewDidMoveToWindow(); apply() }
        private func apply() { window?.level = on ? .floating : .normal }
    }
}

struct TerminalPanel: View {
    @Environment(AppModel.self) private var model
    var server: String
    @State private var session = TerminalSession()

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: 14, style: .continuous)
        TerminalSurface(session: session)
            .padding(.leading, 14).padding(.vertical, 12).padding(.trailing, 4)
            .background(SwiftUI.Color(hex: 0x121213), in: shape)
            .overlay { if let ended = session.ended { over(ended) } }
            .clipShape(shape)
            .environment(\.colorScheme, .dark)
            .accessibilityLabel("Terminal on \(server)")
            // A window can be there before the connection is.
            .task(id: "\(server) \(model.client != nil)") { if model.client != nil || model.isDemo { await session.run(on: server, client: model.client) } }
    }

    private func over(_ text: String) -> some View {
        VStack(spacing: 14) {
            Text(text).font(.reading).foregroundStyle(Ink.text2).multilineTextAlignment(.center).frame(maxWidth: 320)
            Button("Open again") { Task { await session.run(on: server, client: model.client) } }.buttonStyle(.normal)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(SwiftUI.Color(hex: 0x121213).opacity(0.9))
    }
}

/// The shells this app has open on servers, often with all rights. None may stay
/// there when the app quits: the controller alone notices only after 15 minutes.
final class OpenShells {
    static let shared = OpenShells()
    private var open: [String: FleetClient] = [:]
    func add(_ id: String, _ client: FleetClient) { open[id] = client }
    /// Reports whether it was still open.
    func remove(_ id: String) -> Bool { open.removeValue(forKey: id) != nil }
    /// Closes all of them and waits for that, but not longer than this. It waits on
    /// the main thread on purpose: when the app quits by itself, as after an update,
    /// nothing else that belongs there gets its turn any more.
    func closeAll(within seconds: Double = 1.5) {
        let all = open, done = DispatchSemaphore(value: 0)
        guard !all.isEmpty else { return }
        open = [:]
        Task.detached(priority: .userInitiated) {
            await withTaskGroup(of: Void.self) { group in for (id, client) in all { group.addTask { try? await client.closeTerminal(id) } } }
            done.signal()
        }
        _ = done.wait(timeout: .now() + seconds)
    }
}

/// Ends the open shells before the app quits.
final class Quitting: NSObject, NSApplicationDelegate {
    func applicationShouldTerminate(_ app: NSApplication) -> NSApplication.TerminateReply { OpenShells.shared.closeAll(); return .terminateNow }
}

/// A shell on a server: what is typed goes out in order, what it prints comes in.
@Observable
final class TerminalSession: NSObject {
    /// Why it is over; nil while it runs.
    private(set) var ended: String?
    /// Changes when something was printed, at most once a second.
    private var printed = 0
    @ObservationIgnored private var telling = false
    @ObservationIgnored let view = TerminalView(frame: .init(x: 0, y: 0, width: 560, height: 400))
    @ObservationIgnored private var client: FleetClient?
    @ObservationIgnored private var id: String?
    @ObservationIgnored private var typed = Data()
    @ObservationIgnored private var sending = false
    @ObservationIgnored private var resizing: Task<Void, Never>?

    override init() {
        super.init()
        view.font = .monospacedSystemFont(ofSize: 13, weight: .regular)
        view.nativeBackgroundColor = NSColor(SwiftUI.Color(hex: 0x121213))
        view.nativeForegroundColor = NSColor(SwiftUI.Color(hex: 0xD6D6DA))
        view.caretColor = NSColor(SwiftUI.Color(hex: 0xEDEDEF))
        view.selectedTextBackgroundColor = NSColor(SwiftUI.Color(hex: 0xFFFFFF, opacity: 0.22))
        view.terminalDelegate = self
    }

    func run(on server: String, client: FleetClient?) async {
        guard let client else { view.feed(text: Demo.terminal(server)); printed += 1; return }
        self.client = client
        ended = nil
        // The first layout decides how many columns the shell gets.
        try? await Task.sleep(for: .milliseconds(120))
        do {
            let size = view.getTerminal().getDims()
            let terminal = try await client.openTerminal(server, columns: max(20, size.cols), rows: max(5, size.rows))
            id = terminal.id
            OpenShells.shared.add(terminal.id, client)
            defer { close(terminal.id, client) }
            var after = "0", failures = 0
            while !Task.isCancelled {
                do {
                    for try await event in try await client.stream("/api/term/stream", [("id", terminal.id), ("after", after)]) {
                        failures = 0
                        if event.event == "data", let bytes = Data(base64Encoded: event.data) {
                            after = event.id ?? after
                            view.feed(byteArray: ArraySlice(bytes))
                            tell()
                        } else if event.event == "exit" {
                            ended = "The session on \(server) has ended"
                            return
                        }
                    }
                } catch let error as FleetError where error.status == 0 && failures < 5 {
                    failures += 1 // the connection broke, the session is still there
                    try await Task.sleep(for: .seconds(failures))
                }
            }
        } catch is CancellationError {
        } catch let error as FleetError where error.code == "blocked" { ended = Self.ruled
        } catch { ended = error.localizedDescription }
    }
    static let ruled = "Fleet opens no shell while there are rules for commands, because what is typed into it cannot be checked"

    private func tell() {
        guard !telling else { return }
        telling = true
        Task { try? await Task.sleep(for: .seconds(1)); telling = false; printed += 1 }
    }
    /// The last lines with something on them, for a small picture of it.
    func lastLines(_ count: Int) -> String {
        _ = printed
        return String(decoding: view.getTerminal().getBufferAsData().suffix(16 << 10), as: UTF8.self).split(separator: "\n").filter { !$0.allSatisfy(\.isWhitespace) }.suffix(count).joined(separator: "\n")
    }

    private func close(_ terminal: String, _ client: FleetClient) {
        id = nil
        guard OpenShells.shared.remove(terminal) else { return }
        Task { try? await client.closeTerminal(terminal) }
    }

    /// One request at a time, or letters could overtake each other.
    private func flush() {
        guard !sending, !typed.isEmpty, let id, let client else { return }
        sending = true
        let part = typed.prefix(32 << 10)
        typed.removeFirst(part.count)
        Task {
            do { try await client.type(Data(part), into: id) } catch { ended = ended ?? error.localizedDescription }
            sending = false
            flush()
        }
    }
}

extension TerminalSession: @preconcurrency TerminalViewDelegate {
    func send(source: TerminalView, data: ArraySlice<UInt8>) {
        guard client != nil else { return source.feed(byteArray: data) }
        typed.append(contentsOf: data)
        flush()
    }
    func sizeChanged(source: TerminalView, newCols: Int, newRows: Int) {
        guard let id, let client else { return }
        resizing?.cancel()
        resizing = Task {
            try? await Task.sleep(for: .milliseconds(80)) // while the window is dragged only the last size counts
            if !Task.isCancelled { try? await client.resize(id, columns: newCols, rows: newRows) }
        }
    }
    func setTerminalTitle(source: TerminalView, title: String) {}
    func hostCurrentDirectoryUpdate(source: TerminalView, directory: String?) {}
    func scrolled(source: TerminalView, position: Double) {}
    func requestOpenLink(source: TerminalView, link: String, params: [String: String]) {
        guard let url = URL(string: link), ["http", "https"].contains(url.scheme) else { return }
        // A program on the server can give a link any text. When the address can't be read
        // where one clicks, it is shown first.
        let terminal = source.getTerminal()
        let seen = (0..<terminal.rows).compactMap { terminal.getLine(row: $0)?.translateToString(trimRight: true) }.joined()
        if !seen.contains(link) {
            let ask = NSAlert()
            (ask.messageText, ask.informativeText) = ("Open this page in your browser?", FileNames.shown(link))
            ask.addButton(withTitle: "Open")
            ask.addButton(withTitle: "Cancel")
            guard ask.runModal() == .alertFirstButtonReturn else { return }
        }
        NSWorkspace.shared.open(url)
    }
    func bell(source: TerminalView) { NSSound.beep() }
    /// This is a program on the server asking, not somebody pressing Copy. It
    /// could put a command there that is pasted somewhere else later.
    func clipboardCopy(source: TerminalView, content: Data) {}
    /// Nor may a server read what is on the clipboard.
    func clipboardRead(source: TerminalView) -> Data? { nil }
    func iTermContent(source: TerminalView, content: ArraySlice<UInt8>) {}
    func rangeChanged(source: TerminalView, startY: Int, endY: Int) {}
}

struct TerminalSurface: NSViewRepresentable {
    var session: TerminalSession
    func makeNSView(context: Context) -> TerminalView { session.view }
    func updateNSView(_ view: TerminalView, context: Context) {}
}

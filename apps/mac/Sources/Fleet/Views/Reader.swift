// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// A text file: its beginning to read, and all of it to change.
struct Reader: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var server: String
    var entry: FileEntry
    @State private var file: API.Preview?
    @State private var problem: String?
    /// The file as it was read to change it, and what became of it.
    @State private var original: API.TextFile?
    @State private var text = ""
    @State private var busy = false
    @State private var trouble: String?
    @State private var leaving = false
    @State private var replacing = false

    private var changed: Bool { original.map { $0.lines != text } ?? false }

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 8) {
                VStack(alignment: .leading, spacing: 3) {
                    Text(entry.shown).font(.heading).lineLimit(1)
                    Text(original != nil ? "On \(server.isEmpty ? "this Mac" : server)\(changed ? ", not saved yet" : "")" : "\(server.isEmpty ? "This Mac" : server), \(entry.size.size)" + (file?.truncated == true ? ", the first 256 KB" : "")).font(.quiet).foregroundStyle(Ink.text3)
                }
                Spacer()
                if busy { ProgressView().controlSize(.small) }
                if original != nil {
                    Button("Cancel") { if changed { leaving = true } else { original = nil } }.buttonStyle(.quiet).keyboardShortcut(.cancelAction)
                    Button("Save") { save() }.buttonStyle(.strong).keyboardShortcut("s").disabled(!changed || busy)
                } else {
                    if let file, !file.binary { Button("Change") { edit() }.buttonStyle(.normal).disabled(busy || model.client == nil).help(entry.size > 2 << 20 ? "Files up to 2 MB can be changed here" : "Change this file") }
                    Button("Done") { dismiss() }.keyboardShortcut(.defaultAction).buttonStyle(.normal)
                }
            }
            .padding(16)
            if let trouble { Text(trouble).font(.reading).foregroundStyle(Ink.red).padding(.horizontal, 16).padding(.bottom, 12).frame(maxWidth: .infinity, alignment: .leading).textSelection(.enabled) }
            Group {
                if let problem { ContentUnavailableView("This file can’t be shown", systemImage: "doc.questionmark", description: Text(problem)) }
                else if file?.binary == true { ContentUnavailableView("Not a text file", systemImage: "doc", description: Text("Download it to open it on this Mac.")) }
                else if original != nil {
                    TextEditor(text: $text).font(.code(13)).lineSpacing(3).scrollContentBackground(.hidden).autocorrectionDisabled().padding(12)
                }
                else if let file {
                    ScrollView([.vertical, .horizontal]) { Text(file.content).font(.code(13)).lineSpacing(3).textSelection(.enabled).padding(18).frame(maxWidth: .infinity, alignment: .topLeading) }
                } else { ProgressView() }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity).foregroundStyle(Ink.text).background(Ink.terminal).environment(\.colorScheme, .dark)
        }
        .frame(minWidth: 520, idealWidth: 900, maxWidth: .infinity, minHeight: 380, idealHeight: 660, maxHeight: .infinity).background(Ink.raised).interactiveDismissDisabled(changed || busy)
        .task { await read() }
        .confirmationDialog("Leave without saving?", isPresented: $leaving) { Button("Leave", role: .destructive) { original = nil } } message: { Text("What you changed will be lost") }
        .confirmationDialog("Write over the file itself?", isPresented: $replacing) { Button("Write over it") { save(inPlace: true) } } message: { Text("The server cannot swap this file in one go. If the connection breaks meanwhile, the file can be incomplete") }
    }

    private func read() async {
        guard let client = model.client else { if model.isDemo { file = Demo.logText }; return }
        do { file = try await client.preview(entry.path, server: server) } catch { problem = error.localizedDescription }
    }

    private func edit() {
        guard let client = model.client else { return }
        Task {
            (busy, trouble) = (true, nil)
            defer { busy = false }
            do { let now = try await client.text(of: entry.path, server: server); (text, original) = (now.lines, now) } catch { trouble = error.localizedDescription }
        }
    }

    private func save(inPlace: Bool = false) {
        guard let client = model.client, let original else { return }
        Task {
            (busy, trouble) = (true, nil)
            defer { busy = false }
            do {
                try await client.write(original.written(text), to: entry.path, server: server, read: original.sha256, inPlace: inPlace)
                self.original = nil
                await read()
                model.say("Saved on \(server.isEmpty ? "this Mac" : server)")
            } catch let error as FleetError where error.code == "cannot_replace" { replacing = true
            } catch let error as FleetError where error.code == "conflict" { trouble = "Somebody else has changed this file since you opened it, so nothing was saved. Copy what you need, and open it again"
            } catch { trouble = error.localizedDescription }
        }
    }
}

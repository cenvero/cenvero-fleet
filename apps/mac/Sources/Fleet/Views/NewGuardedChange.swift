// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct NewGuardedChange: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var server: String
    @State private var command = ""
    @State private var undo = ""
    @State private var minutes = 5
    @State private var request = WorkRequest()

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            VStack(alignment: .leading, spacing: 4) {
                Text("Try something risky on \(server)").font(.title)
                Text("The server runs your command. If you do not say in time that all is well, it runs the second one by itself, even if you can no longer reach it").foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true)
            }
            .padding(.bottom, 4)
            Field(title: "What you want to try") { TextField("What you want to try", text: $command, prompt: Text(verbatim: "ufw --force enable")).font(.code()).typed() }
            Field(title: "What takes it back") { TextField("What takes it back", text: $undo, prompt: Text(verbatim: "ufw disable")).font(.code()).typed() }
            Stepper("Back by itself after \(minutes) \(minutes == 1 ? "minute" : "minutes")", value: $minutes, in: 1...60)
            WorkStatus(request: request)
            HStack {
                Spacer()
                Button("Cancel") { dismiss() }.buttonStyle(.normal).keyboardShortcut(.cancelAction)
                Button("Try it") {
                    let change = command, back = undo, delay = minutes
                    request.send(model, about: "\(model.target(server))\n\(change)\nUndo with \(back)") { client, confirmed in
                        try await client.startGuard(on: server, command: change, undo: back, minutes: delay, confirmed: confirmed)
                        try await model.features.refresh(["guards"])
                        dismiss()
                    }
                }.buttonStyle(.strong).disabled([command, undo].contains { $0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty })
            }
        }
        .disabled(request.busy).font(.reading).monospacedDigit().padding(Metrics.edge).frame(width: 480 * Metrics.zoom).background(Ink.ground)
    }
}

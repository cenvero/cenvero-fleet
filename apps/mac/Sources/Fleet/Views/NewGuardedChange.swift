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
            Text("New guarded change").font(.title)
            Text(model.target(server)).foregroundStyle(Ink.text2)
            Field(title: "Command") { TextField("Command", text: $command).font(.code()).typed() }
            Field(title: "Command that takes it back") { TextField("Undo command", text: $undo).font(.code()).typed() }
            Stepper("Take back after \(minutes) min", value: $minutes, in: 1...60)
            WorkStatus(request: request)
            HStack {
                Spacer()
                Button("Cancel") { dismiss() }.buttonStyle(.normal).keyboardShortcut(.cancelAction)
                Button("Run on \(server)") {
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

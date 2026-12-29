// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Adds a server Fleet cannot reach: it gets a code and then connects to Fleet
/// by itself, out through its firewall.
struct EnrollServer: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @Binding var joining: Joining
    @State private var name = ""
    @State private var address = ""
    @State private var enrollment: Feature.Enrollment?
    @State private var request = WorkRequest()
    @State private var script = false

    private var arrived: Bool { enrollment.map { e in model.features.enrolling?.servers.contains { $0.server == e.server && $0.state == "arrived" } == true } ?? false }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            if let enrollment { given(enrollment) } else { form }
            WorkStatus(request: request)
            HStack {
                Spacer()
                if let enrollment {
                    if arrived { Button("Open \(enrollment.server)") { dismiss(); model.open(enrollment.server) }.buttonStyle(.strong).keyboardShortcut(.defaultAction) } else { Button("Close") { dismiss() }.buttonStyle(.normal).keyboardShortcut(.cancelAction).help("The code stays good until it ends") }
                } else {
                    Button("Cancel") { dismiss() }.buttonStyle(.normal).keyboardShortcut(.cancelAction)
                    Button("Make the code", action: make).buttonStyle(.strong).keyboardShortcut(.defaultAction).disabled(name.isEmpty || address.isEmpty || request.busy || joining.pick == .new && joining.typed.isEmpty || model.problem(with: joining) != nil)
                }
            }
            .padding(.top, 4)
        }
        .task { if address.isEmpty { address = model.features.enrolling?.addresses?.first ?? "" } }
    }

    private var form: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("The server connects to this Mac by itself. So nothing has to be opened in its firewall, but it has to find this Mac").foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true)
            HStack(alignment: .top, spacing: 18) {
                Field(title: "Name") { TextField("Name", text: $name, prompt: Text("shop-pc")).typed() }.frame(width: 170 * Metrics.zoom)
                Field(title: "Where it finds this Mac") { TextField("Where it finds this Mac", text: $address, prompt: Text(verbatim: "fleet.example.com")).font(.code()).typed() }
            }
            if let others = model.features.enrolling?.addresses, others.count > 1 {
                Flow(spacing: 6) { ForEach(others.prefix(5), id: \.self) { one in Button { address = one } label: { Text(verbatim: one) }.buttonStyle(.quiet) } }
            }
            Field(title: "Group") { GroupChoice(joining: $joining, tells: true) }
            if model.features.enrolling?.listening == false {
                HStack(alignment: .firstTextBaseline, spacing: 8) {
                    Sign(kind: .warning)
                    Text("Fleet does not accept such connections yet. Allow it under Settings, Fleet, “Where servers that call home reach Fleet”").fixedSize(horizontal: false, vertical: true)
                }
            }
        }
    }

    /// "tomorrow, 2:41 PM"
    private static func when(_ date: Date) -> String {
        let time = date.formatted(date: .omitted, time: .shortened)
        return Calendar.current.isDateInToday(date) ? time : Calendar.current.isDateInTomorrow(date) ? "tomorrow, \(time)" : date.formatted(.dateTime.weekday(.wide).hour().minute())
    }

    @ViewBuilder private func given(_ enrollment: Feature.Enrollment) -> some View {
        if arrived {
            HStack(spacing: 10) { Sign(kind: .done); Text("\(enrollment.server) has connected").font(.heading) }
        } else {
            Text(enrollment.line != nil ? "Paste this into a terminal on \(enrollment.server). It asks for the code" : "This works when Fleet’s agent is on \(enrollment.server) already: put the code into the file that is named here, then run it there").foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true)
            HStack(alignment: .top, spacing: 10) {
                Text(verbatim: enrollment.line ?? enrollment.byHand).font(.code(12)).lineLimit(4).truncationMode(.middle).textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading)
                CopyValue(text: enrollment.line ?? enrollment.byHand, label: "Copy the line", style: .strong)
            }
            .padding(11).background(Ink.hover, in: RoundedRectangle(cornerRadius: Metrics.radius))
            HStack(spacing: 12) {
                Text("Code").foregroundStyle(Ink.text2)
                Text(verbatim: enrollment.code).font(.code(15)).textSelection(.enabled).privacySensitive().lineLimit(1).truncationMode(.middle)
                CopyValue(text: enrollment.code, label: "Copy the code")
                Spacer()
            }
            HStack(spacing: 9) { ProgressView().controlSize(.small); Text("Waits for \(enrollment.server) until \(Self.when(enrollment.until)). Fleet shows the code only this once").foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true) }
            if let note = enrollment.note, !note.isEmpty { Text(note).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true) }
            if let text = enrollment.script { DisclosureGroup("What the line does", isExpanded: $script) { ScrollView { Text(verbatim: text).font(.code(11.5)).textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading) }.frame(height: 150) } }
        }
    }

    private func make() {
        let title = name.trimmingCharacters(in: .whitespaces), place = address.trimmingCharacters(in: .whitespaces)
        if model.isDemo { return enrollment = DemoFeatures().enrollment(title, place) }
        request.send(model) { client, confirmed in
            enrollment = try await client.enroll(title, address: place, confirmed: confirmed)
            await model.put(title, into: joining, client)
            try await model.features.refresh(["enroll"])
        }
    }
}

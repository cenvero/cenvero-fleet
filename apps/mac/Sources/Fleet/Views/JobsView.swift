// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct JobsView: View {
    @Environment(AppModel.self) private var model
    @Binding var creating: Bool

    @State private var selected: Int?

    var body: some View {
        let jobs = model.features.jobs.sorted { (!$0.isOver && $1.isOver) || ($0.isOver == $1.isOver && $0.started > $1.started) }
        WorkSplit {
            Rows(items: jobs, selection: $selected, width: 650) {
                Columns {
                    Text("Name").column()
                    Text("Server").column(140)
                    Text("State").column(120)
                    Text("Started").column(160, end: true)
                }
                if jobs.isEmpty { Beginning(title: "No jobs", text: "Start work on a server and come back to the results") {
                    Button("New job") { model.details = true; creating = true }.buttonStyle(.normal)
                } }
            } cells: { job in
                Sign(kind: !job.isOver ? .running : job.failed ? .failed : job.status == "stopped" ? .fine : .done).padding(.trailing, 9)
                Text(job.title).fontWeight(.medium).column()
                Text(job.server).foregroundStyle(Ink.text2).column(140)
                Text(job.words).foregroundStyle(job.failed ? Ink.red : Ink.text2).column(120)
                Text(model.ago(job.started)).foregroundStyle(Ink.text3).column(160, end: true)
            }
        } details: {
            if creating { NewJob { creating = false } }
            else if let job = jobs.first(where: { $0.id == selected }) { JobDetails(job: job).id(job.id) }
        }
        .onAppear { selected = jobs.first?.id }
        .onChange(of: creating) { if creating { selected = nil } }
        .onChange(of: selected) { if selected != nil { creating = false } }
    }
}

private struct NewJob: View {
    @Environment(AppModel.self) private var model
    var close: () -> Void
    @State private var server = ""
    @State private var name = ""
    @State private var command = ""
    @State private var request = WorkRequest()

    var body: some View {
        VStack(alignment: .leading, spacing: 18) {
            Text("New background job").font(.title)
            VStack(alignment: .leading, spacing: 12) {
                Field(title: "Name") { TextField("Optional", text: $name).typed().accessibilityLabel("Name") }
                ServerField(title: "Run on", name: $server)
            }
            Field(title: "Command") { TextField("Command", text: $command).font(.code()).typed() }
            WorkStatus(request: request)
            HStack {
                Spacer()
                Button("Cancel", action: close).buttonStyle(.quiet).keyboardShortcut(.cancelAction)
                Button("Start job") {
                    let target = server, title = name, text = command
                    request.send(model, about: "\(model.target(target))\n\(text)") { client, confirmed in
                        try await client.startBackgroundJob(title, text, on: target, confirmed: confirmed)
                        close()
                    }
                }.buttonStyle(model.primary).disabled(model.server(server) == nil || command.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
            }
        }.disabled(request.busy)
    }
}

private struct JobDetails: View {
    @Environment(AppModel.self) private var model
    var job: Feature.BackgroundJob
    @State private var ended: Feature.BackgroundJob?
    @State private var expanded = false
    @State private var output = ""
    @State private var after: Int64 = 0
    @State private var trouble = ""
    @State private var retry = 0

    private var current: Feature.BackgroundJob { ended ?? job }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(job.title).font(.title)
            Text(model.target(job.server)).foregroundStyle(Ink.text2)
            Fact(name: current.words, value: model.ago(job.started))
            if !current.isOver {
                Button("Stop") { model.attempt { try await model.client?.stopBackgroundJob(job.id) } }.buttonStyle(.normal)
            } else {
                Flow {
                    Button(expanded ? "Hide output" : "Show output") { expanded.toggle() }.buttonStyle(.normal)
                    Button("Remove from the list") { model.attempt { try await model.client?.forgetBackgroundJob(job.id) } }.buttonStyle(.quiet).help("Its output on the server is deleted, too")
                }
            }
            if let reason = current.lostReason { Text(reason).foregroundStyle(Ink.red) }
            if let by = current.stoppedBy, !by.isEmpty { Text("Stopped by \(Wording.who(by))").foregroundStyle(Ink.text2) }
            if !current.isOver || expanded { console }
        }
        .onAppear { if !job.isOver || job.failed { expanded = true } }
    }

    private var console: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text(job.command).font(.code()).foregroundStyle(Ink.text2).textSelection(.enabled)
            ScrollView {
                Text(verbatim: output.isEmpty ? "No output yet" : output)
                    .font(.code()).lineSpacing(5).foregroundStyle(Ink.text).textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading).padding(18)
            }
            .defaultScrollAnchor(.bottom).defaultScrollAnchor(.top, for: .alignment)
            .frame(height: 190)
            if !trouble.isEmpty {
                HStack {
                    Text(trouble).foregroundStyle(Ink.amber)
                    Button("Reconnect") { retry += 1 }.buttonStyle(.normal)
                }
            }
        }.task(id: retry) { await follow() }
    }

    private func follow() async {
        struct Chunk: Decodable { var text: String; var after: Int64 }
        struct Done: Decodable { var job: Feature.BackgroundJob }
        guard let client = model.client, ended == nil else { return }
        trouble = ""
        do {
            let query = [("id", String(job.id)), ("after", String(after))]
            for try await event in try await client.stream("/api/app/jobs/stream", query) {
                try Task.checkCancellation()
                let data = Data(event.data.utf8)
                if event.event == "chunk" {
                    let chunk = try API.decoder().decode(Chunk.self, from: data)
                    guard chunk.after > after else { continue }
                    after = chunk.after
                    output += chunk.text
                    if output.utf8.count > 160000 { output = String(output.suffix(100000)) }
                } else if event.event == "done" {
                    ended = try API.decoder().decode(Done.self, from: data).job
                    try await model.features.refresh(["jobs"])
                    return
                }
            }
            if !Task.isCancelled { trouble = "The output stream ended early" }
        } catch { if !Task.isCancelled { trouble = error.localizedDescription } }
    }
}

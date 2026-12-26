// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct SchedulesView: View {
    @Environment(AppModel.self) private var model
    @Binding var creating: Bool
    @State private var selected: Feature.Schedule?
    private var list: Feature.Schedules { model.features.schedules }
    private var selection: Binding<String?> {
        Binding(get: { selected?.id }, set: { id in
            creating = false
            selected = list.schedules.first { $0.id == id }
        })
    }

    var body: some View {
        WorkSplit {
            Rows(items: list.schedules, selection: selection, width: 800) {
                if list.refreshing == true { Head("Refreshing schedules") }
                ForEach(list.servers ?? [], id: \.server) { result in
                    if let error = result.error {
                        Line { Sign(kind: .failed).padding(.trailing, 9); Text(result.server).column(160); Text(error).foregroundStyle(Ink.red) }
                    }
                }
                Columns {
                    Text("Name").column(190)
                    Text("Server").column()
                    Text("When").column(190)
                    Text("").column(112)
                    Text("Next").column(78, end: true)
                    Text("Last run").column(120, end: true)
                }
                if list.schedules.isEmpty { Beginning(title: "No schedules", text: "Schedule work on a server so it runs even when this Mac is off") {
                    Button("New schedule") { model.details = true; creating = true }.buttonStyle(.normal)
                } }
            } cells: { item in row(item) }
        } details: {
            if creating || selected != nil {
                ScheduleEditor(item: creating ? nil : selected) { selection.wrappedValue = nil }.id(creating ? nil : selected?.id)
            }
        }
        .onChange(of: creating) { if creating { selected = nil } }
        .onAppear {
            if !creating && selected == nil { selected = list.schedules.first { $0.managed == true && (!model.isDemo || $0.server == "db-01") } ?? list.schedules.first }
        }
    }

    @ViewBuilder private func row(_ item: Feature.Schedule) -> some View {
        let last = model.runs(for: item).first
        let now = model.isDemo ? Demo.now : Date.now
        Sign(kind: item.error != nil || last?.status == "failed" ? .failed : .fine).padding(.trailing, 9)
        Text(item.name).fontWeight(.medium).column(190 - 21 / Metrics.zoom)
        Text(item.server).foregroundStyle(Ink.text2).column()
        Text(item.error ?? item.words ?? Timing(item.schedule).words).foregroundStyle(item.error == nil ? Ink.text : Ink.red).column(190)
        Text(item.schedule).font(.code()).foregroundStyle(Ink.text3).column(112)
        Text(item.next?.first.map { "in " + span($0.timeIntervalSince(now)) } ?? "–").column(78, end: true)
        Text(last?.outcome ?? "–").foregroundStyle(Ink.text3).column(120, end: true)
    }
}

private extension AppModel {
    func runs(for item: Feature.Schedule) -> [Feature.BackgroundJob] {
        features.jobs.filter { $0.server == item.server && $0.name == item.name && $0.command == item.command }.sorted { $0.started > $1.started }
    }
}

private extension Feature.BackgroundJob {
    var duration: String { finished.map { span($0.timeIntervalSince(started).rounded()) } ?? "" }
    var outcome: String {
        if status == "done", finished != nil { return "OK, " + duration }
        if status == "failed", let exitCode { return "Failed, exit \(exitCode)" }
        return status.capitalized
    }
}

private struct Timing {
    enum Frequency: String, CaseIterable {
        case daily = "Every day", weekly = "Every week", monthly = "Every month", hourly = "Every hour", custom = "Custom · cron"
    }
    var frequency = Frequency.daily
    var hour = 2, minute = 0, weekday = 1, day = 1
    var custom = ""

    init(_ expression: String?) {
        guard let expression else { return }
        custom = expression
        frequency = .custom
        let parts = expression.split(separator: " ").map(String.init)
        guard parts.count == 5, parts[3] == "*", let m = Int(parts[0]), (0...59).contains(m) else { return }
        minute = m
        if parts[1] == "*" && parts[2] == "*" && parts[4] == "*" { frequency = .hourly; return }
        guard let h = Int(parts[1]), (0...23).contains(h) else { return }
        hour = h
        if parts[2] == "*" && parts[4] == "*" { frequency = .daily }
        else if parts[2] == "*", let w = Int(parts[4]), (0...6).contains(w) { frequency = .weekly; weekday = w }
        else if parts[4] == "*", let d = Int(parts[2]), (1...31).contains(d) { frequency = .monthly; day = d }
    }
    var expression: String {
        switch frequency {
        case .daily: "\(minute) \(hour) * * *"
        case .weekly: "\(minute) \(hour) * * \(weekday)"
        case .monthly: "\(minute) \(hour) \(day) * *"
        case .hourly: "\(minute) * * * *"
        case .custom: custom
        }
    }
    var words: String {
        let time = String(format: "%02d:%02d", hour, minute)
        switch frequency {
        case .daily: return "Every day at \(time)"
        case .weekly: return "Every \(Calendar.current.weekdaySymbols[weekday]) at \(time)"
        case .monthly: return "Day \(day) of each month at \(time)"
        case .hourly: return minute == 0 ? "Every hour" : "Every hour at minute \(minute)"
        case .custom: return custom
        }
    }
}

private struct ScheduleEditor: View {
    @Environment(AppModel.self) private var model
    var item: Feature.Schedule?
    var close: () -> Void
    @State private var timing = Timing(nil)
    @State private var name = ""
    @State private var command = ""
    @State private var servers: Set<String> = []
    @State private var script = ""
    @State private var preview = ""
    @State private var problem = ""
    @State private var removing = false
    @State private var request = WorkRequest()

    private var editable: Bool { item == nil || item?.managed == true }
    private var canSave: Bool {
        !name.isEmpty && !servers.isEmpty && !command.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty &&
        !command.contains(where: { $0.isNewline }) && !timing.expression.isEmpty && (timing.frequency != .custom || !preview.isEmpty)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            if let item {
                VStack(alignment: .leading, spacing: 2) {
                    Text(item.name).font(.title)
                    Text("\(item.server) runs it, also when this Mac is off").foregroundStyle(Ink.text2)
                    if let error = item.error { Text(error).foregroundStyle(Ink.red) }
                }
            } else {
                Text("New schedule").font(.title)
                TextField("Schedule name", text: $name).typed()
                ServerPicker(chosen: $servers)
                Text(model.targets(servers.sorted())).foregroundStyle(Ink.text2)
            }
            when.disabled(!editable)
            what.disabled(!editable)
            if let item, let dates = item.next, !dates.isEmpty {
                Field(title: "Next runs") {
                    Text(dates.map { date($0, item.zone) }.joined(separator: ", ")).foregroundStyle(Ink.text2)
                }
            }
            actions
            WorkStatus(request: request)
            if let item {
                Ink.line.frame(height: 1)
                Part(title: "Last runs") {
                    let runs = model.runs(for: item)
                    if runs.isEmpty { Text("No runs recorded").foregroundStyle(Ink.text3) }
                    ForEach(runs.prefix(5)) { job in Fact(name: date(job.started, item.zone), about: job.duration, value: job.status == "done" ? "OK" : job.status.capitalized) }
                }
            }
        }
        .disabled(request.busy)
        .onAppear {
            if let item {
                name = item.name
                command = item.command
                servers = [item.server]
                timing = Timing(item.schedule)
            }
        }
        .task(id: timing.expression) { await explain() }
        .task(id: script) { await readScript() }
    }

    private func date(_ value: Date, _ zone: String?) -> String {
        var calendar = Calendar.current
        if let zone, let timeZone = TimeZone(identifier: zone) { calendar.timeZone = timeZone }
        let now = model.isDemo ? Demo.now : Date.now
        let days = calendar.dateComponents([.day], from: calendar.startOfDay(for: now), to: calendar.startOfDay(for: value)).day
        let time = String(format: "%02d:%02d", calendar.component(.hour, from: value), calendar.component(.minute, from: value))
        switch days {
        case 0: return "Today \(time)"
        case 1: return "Tomorrow \(time)"
        case -1: return "Yesterday \(time)"
        default:
            var style = Date.FormatStyle.dateTime.day().month()
            style.timeZone = calendar.timeZone
            return "\(value.formatted(style)) \(time)"
        }
    }

    private var when: some View {
        Field(title: item?.zone.map { "When · \($0)" } ?? "When") {
            HStack(spacing: 6) {
                Picker("When", selection: $timing.frequency) {
                    ForEach(Timing.Frequency.allCases, id: \.self) { Text($0.rawValue).tag($0) }
                }.labelsHidden()
                if timing.frequency != .custom { time }
            }
            extra
            if timing.frequency == .custom { Text(preview).foregroundStyle(Ink.text2) }
        }
    }

    private var time: some View {
        HStack(spacing: 4) {
            if timing.frequency != .hourly {
                Picker("Hour", selection: $timing.hour) { ForEach(0..<24, id: \.self) { Text(String(format: "%02d", $0)).tag($0) } }
                Text(":")
            }
            Picker("Minute", selection: $timing.minute) { ForEach(0..<60, id: \.self) { Text(String(format: "%02d", $0)).tag($0) } }
        }.labelsHidden().controlSize(.small).monospacedDigit()
    }

    @ViewBuilder private var extra: some View {
        switch timing.frequency {
        case .weekly:
            Picker("Day", selection: $timing.weekday) {
                ForEach(0..<7, id: \.self) { Text(Calendar.current.weekdaySymbols[$0]).tag($0) }
            }
        case .monthly:
            Stepper("Day \(timing.day)", value: $timing.day, in: 1...31)
            if timing.day > 28 { Text("Months without this day are skipped").font(.quiet).foregroundStyle(Ink.amber) }
        case .custom:
            TextField("Minute  hour  day  month  weekday", text: $timing.custom).typed()
            if !problem.isEmpty { Text(problem).font(.quiet).foregroundStyle(Ink.red) }
        default: EmptyView()
        }
    }

    private var what: some View {
        Field(title: "Command") {
            TextField("Command", text: $command, axis: .vertical).font(.code()).textFieldStyle(.plain).lineLimit(2...5)
                .padding(9).background(Ink.hover, in: RoundedRectangle(cornerRadius: Metrics.radius))
                .overlay { RoundedRectangle(cornerRadius: Metrics.radius).strokeBorder(Ink.edge) }.disabled(!script.isEmpty)
            if !model.features.scripts.isEmpty {
                Menu(script.isEmpty ? "Use script" : script) {
                    Button("Command") { script = "" }
                    ForEach(model.features.scripts) { item in Button(item.title ?? item.name) { script = item.name } }
                }.fixedSize()
            }
            if command.contains(where: { $0.isNewline }) { Text("Choose a one-line script or enter its path on the server").foregroundStyle(Ink.amber) }
            else if !script.isEmpty { Text("Saves a copy of the script as the command").foregroundStyle(Ink.text2) }
        }
    }

    private var actions: some View {
        Flow {
            if editable { Button("Save") { save() }.buttonStyle(model.primary).disabled(!canSave) }
            if let item, editable {
                Button("Run now") { run(item) }.buttonStyle(.normal).help("Run the saved schedule")
                Button("Remove") { removing = true }.buttonStyle(.quiet)
                    .alert("Remove \(item.name) from \(model.target(item.server))?", isPresented: $removing) {
                        Button("Remove", role: .destructive) {
                            request.send(model) { client, _ in try await client.removeSchedule(item); close() }
                        }
                        Button("Cancel", role: .cancel) {}
                    }
            } else if !editable { Text("Fleet doesn’t manage this schedule").foregroundStyle(Ink.text2) }
            Button(editable ? "Cancel" : "Close", action: close).buttonStyle(.quiet).keyboardShortcut(.cancelAction)
        }
    }

    private func explain() async {
        preview = ""
        problem = ""
        guard timing.frequency == .custom, !timing.custom.isEmpty else { return }
        do {
            try await Task.sleep(for: .milliseconds(280))
            if let client = model.client {
                let words = try await client.scheduleWords(timing.custom)
                try Task.checkCancellation()
                preview = words
            } else {
                let parsed = Timing(timing.custom)
                if parsed.frequency != .custom { preview = parsed.words }
                else { problem = "Connect to Fleet to check this schedule" }
            }
        } catch { if !Task.isCancelled { problem = error.localizedDescription } }
    }

    private func readScript() async {
        guard !script.isEmpty else { return }
        command = ""
        do {
            let value = try await model.client?.script(script).text ?? model.features.scripts.first { $0.name == script }?.text
            try Task.checkCancellation()
            guard let value else { request.errorText = "No script text available"; return }
            command = value.trimmingCharacters(in: .newlines)
        } catch { if !Task.isCancelled { request.errorText = error.localizedDescription } }
    }

    private func run(_ item: Feature.Schedule) {
        request.send(model, about: "\(model.target(item.server))\n\(item.command)") { client, confirmed in
            try await client.runSchedule(item, confirmed: confirmed)
            model.say("Started \(item.name) on \(item.server)")
        }
    }

    private func save() {
        let expression = timing.expression, targets = servers.sorted(), title = name, text = command
        request.send(model, about: "\(model.targets(targets))\n\(text)") { client, confirmed in
            if let item { try await client.updateSchedule(item, schedule: expression, command: text, confirmed: confirmed) }
            else { try await client.saveSchedule(title, expression, text, on: targets, confirmed: confirmed) }
            close()
            model.say("Schedule saved")
        }
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Whom Fleet tells when something happens, also while this app is closed.
struct NoticeSettings: View {
    @Environment(AppModel.self) private var model
    @State private var editing: Edit?
    @State private var results: [String: String] = [:]

    struct Edit: Identifiable { var target: Feature.Notices.Target?; var id: String { target?.id ?? "new" } }

    var body: some View {
        let notices = model.features.notices
        Form {
            Section {
                ForEach(notices?.targets ?? []) { target in
                    LabeledContent {
                        HStack(spacing: 6) {
                            if let result = results[target.id] { Text(result.isEmpty ? "It arrived" : "Did not arrive").foregroundStyle(result.isEmpty ? Ink.text2 : Ink.red).help(result) }
                            Button("Try it") { test(target) }
                            Button("Change") { editing = Edit(target: target) }
                        }
                    } label: {
                        Text(target.shown)
                        Text(target.events.compactMap { id in notices?.events.first { $0.id == id }?.title }.joined(separator: ", "))
                    }
                }
                if notices?.targets.isEmpty != false { Text("Nobody yet").foregroundStyle(.secondary) }
                Button("Add a place") { editing = Edit(target: nil) }.disabled(model.client == nil && !model.isDemo)
            } header: { Text("Also tell") } footer: { Text("A chat channel or your own program gets a message, also while this app is closed. Notifications on this Mac are under General").foregroundStyle(.secondary) }
        }
        .sheet(item: $editing) { NoticeEditor(target: $0.target, events: notices?.events ?? []).environment(model) }
    }

    private func test(_ target: Feature.Notices.Target) {
        results[target.id] = nil
        model.attempt { if let client = model.client { results[target.id] = try await client.tryNotice(target.id) ?? "" } }
    }
}

private struct NoticeEditor: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var target: Feature.Notices.Target?
    var events: [Feature.Notices.Kind]
    @State private var kind: String
    @State private var address = ""
    @State private var chosen: Set<String>
    @State private var inside: Bool
    @State private var removing = false
    @State private var request = WorkRequest()

    init(target: Feature.Notices.Target?, events: [Feature.Notices.Kind]) {
        self.target = target; self.events = events
        _kind = State(initialValue: target?.kind ?? "slack"); _chosen = State(initialValue: Set(target?.events ?? ["offline", "job-failed", "alert"])); _inside = State(initialValue: target?.internal == true)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 15) {
            Text(target.map { "Change \($0.shown)" } ?? "Add a place").font(.title)
            if target == nil { Field(title: "What it is") { Switcher(options: [("slack", "A chat channel"), ("webhook", "My own program")], chosen: $kind) } }
            Field(title: target == nil ? "Its address" : "Another address, if it has changed") { TextField("Address", text: $address, prompt: Text(verbatim: "https://…")).font(.code()).typed().privacySensitive() }
            Text(kind == "slack" ? "The chat calls it an incoming webhook. Whoever has this address can write there, so Fleet never shows it again" : "Fleet sends what happened to this address").font(.quiet).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true)
            VStack(alignment: .leading, spacing: 3) {
                Toggle("It is in my own network", isOn: $inside).toggleStyle(.checkbox)
                Text("Otherwise Fleet sends nothing to such an address").font(.quiet).foregroundStyle(Ink.text3).padding(.leading, 20)
            }
            Field(title: "Tell it when") {
                VStack(alignment: .leading, spacing: 6) {
                    ForEach(events) { event in Toggle(event.title, isOn: Binding(get: { chosen.contains(event.id) }, set: { if $0 { chosen.insert(event.id) } else { chosen.remove(event.id) } })).toggleStyle(.checkbox) }
                }
            }
            WorkStatus(request: request)
            HStack {
                if let target {
                    Button("Remove") { removing = true }.buttonStyle(.danger)
                        .alert("Tell \(target.shown) nothing more?", isPresented: $removing) {
                            Button("Remove", role: .destructive) { request.send(model) { client, _ in try await client.removeNotice(target.id); try await model.features.refresh(["notify"]); dismiss() } }
                            Button("Cancel", role: .cancel) {}
                        }
                }
                Spacer()
                Button("Cancel") { dismiss() }.buttonStyle(.normal).keyboardShortcut(.cancelAction)
                Button("Save") {
                    let words = address.trimmingCharacters(in: .whitespaces), picked = events.map(\.id).filter(chosen.contains)
                    request.send(model) { client, _ in
                        try await client.saveNotice(target?.id, kind: kind, address: words, events: picked, inside: inside)
                        try await model.features.refresh(["notify"])
                        dismiss()
                    }
                }.buttonStyle(.strong).keyboardShortcut(.defaultAction).disabled(chosen.isEmpty || target == nil && !address.hasPrefix("http") || request.busy)
            }
        }
        .font(.reading).tint(Ink.text2).padding(Metrics.edge).frame(width: 470 * Metrics.zoom).background(Ink.ground)
    }
}

/// From where on a reading is worth a warning.
struct LimitSettings: View {
    @Environment(AppModel.self) private var model
    @State private var before: Feature.Limits?
    @State private var now: Feature.Limits?
    @State private var problem: String?

    var body: some View {
        Form {
            if let limits = Binding($now) {
                Section {
                    row("Processor", "Short peaks do not count", limits.cpu)
                    row("Memory", "Close to full makes a server slow", limits.memory)
                    row("Disk", "A full disk stops programs", limits.disk)
                } header: { Text("Fleet warns from") } footer: { Text("The first number turns a server yellow, the second one red").foregroundStyle(.secondary) }
                Section {
                    Explained("Say it again", "While the same problem goes on") {
                        Picker("Say it again", selection: limits.repeatHours) {
                            Text("Never").tag(0.0); Text("Every hour").tag(1.0); Text("Every 6 hours").tag(6.0); Text("Once a day").tag(24.0)
                            if ![0, 1, 6, 24].contains(limits.wrappedValue.repeatHours) { Text("Every \(limits.wrappedValue.repeatHours.formatted()) hours").tag(limits.wrappedValue.repeatHours) }
                        }.labelsHidden().fixedSize()
                    }
                }
                HStack {
                    if let problem { Text(problem).foregroundStyle(Ink.red) }
                    Spacer()
                    Button("Save", action: save).buttonStyle(.strong).disabled(now == before)
                }
            } else if let problem { Text(problem).foregroundStyle(Ink.red) } else { ProgressView().controlSize(.small) }
        }
        .task { await load() }
    }

    private func row(_ title: String, _ about: String, _ limit: Binding<Feature.Limits.Limit>) -> some View {
        Explained(title, about) {
            HStack(spacing: 14) { number(limit.warning, "Warning for \(title)"); number(limit.critical, "Alarm for \(title)") }
        }
    }
    private func number(_ value: Binding<Double>, _ name: String) -> some View {
        Stepper(value: value, in: 1...100, step: 1) { Text("\(Int(value.wrappedValue))%").monospacedDigit().frame(width: 40, alignment: .trailing) }.accessibilityLabel(name)
    }

    private func load() async {
        if model.isDemo { now = DemoFeatures().limits; before = now; return }
        do { now = try await model.client?.limits(); before = now; problem = nil } catch { problem = error.localizedDescription }
    }
    private func save() {
        guard let client = model.client, let now, let before else { return }
        Task { do { try await client.saveLimits(now, before: before); await load() } catch { problem = error.localizedDescription } }
    }
}

/// Copies of everything Fleet knows, so that a lost Mac is no lost fleet.
struct BackupSettings: View {
    @Environment(AppModel.self) private var model
    @State private var contents: [String: Feature.BackupContents] = [:]
    @State private var removing: Feature.Backups.Backup?
    @State private var request = WorkRequest()
    @State private var picking = false

    var body: some View {
        Form {
            if let backups = model.features.backups {
                let plan = backups.schedule
                Section {
                    Explained("Make them by themselves", plan?.next.map { "The next one comes \($0.formatted(.dateTime.weekday(.wide).hour().minute()))" } ?? "Servers, settings, keys and secrets, in one file") {
                        Picker("Make them by themselves", selection: Binding(get: { plan?.every ?? "" }, set: { change(every: $0, plan) })) { Text("Never").tag(""); Text("Every day").tag("day"); Text("Every week").tag("week") }.labelsHidden().fixedSize()
                    }
                    if plan?.every?.isEmpty == false {
                        Explained("Keep the newest", "Older ones that Fleet made are deleted") {
                            Stepper(value: Binding(get: { plan?.keep ?? 7 }, set: { change(keep: $0, plan) }), in: 1...100) { Text("\(plan?.keep ?? 7)").monospacedDigit() }
                        }
                    }
                    Explained("Where", plan?.folder ?? "In Fleet’s own folder") { Button("Choose") { picking = true } }
                    if let error = plan?.error { Text(error).foregroundStyle(Ink.red) }
                } header: { Text("Backups of Fleet") } footer: { Text("Whoever has such a file can sign in to your servers. Keep it as safe as a key").foregroundStyle(.secondary) }
                Section {
                    ForEach(backups.backups) { file in
                        LabeledContent {
                            HStack(spacing: 6) {
                                Text(file.bytes.size).foregroundStyle(.secondary)
                                Menu {
                                    Button("What is in it") { look(file) }
                                    Button("Show in Finder") { NSWorkspace.shared.activateFileViewerSelecting([URL(filePath: file.file)]) }
                                    Divider()
                                    Button("Delete…", role: .destructive) { removing = file }
                                } label: { Image(systemName: "ellipsis") }.menuStyle(.button).menuIndicator(.hidden).fixedSize()
                            }
                        } label: {
                            Text(file.created.formatted(date: .long, time: .shortened))
                            Text(contents[file.file].map(Self.words) ?? URL(filePath: file.file).lastPathComponent)
                        }
                    }
                    HStack {
                        WorkStatus(request: request)
                        Spacer()
                        Button(backups.making == true || request.busy ? "Making one" : "Back up now") { request.send(model) { client, _ in try await client.makeBackup(); try await model.features.refresh(["backups"]) } }.buttonStyle(.strong).disabled(model.client == nil || backups.making == true || request.busy)
                    }
                } header: { Text("What there is") } footer: { Text("To restore one, quit this app. Then run \(Text("fleet stop").font(.code(12))) and \(Text("fleet config restore").font(.code(12))) with the file in a terminal").foregroundStyle(.secondary) }
            } else { Text("This Fleet cannot tell about its backups yet").foregroundStyle(.secondary) }
        }
        .fileImporter(isPresented: $picking, allowedContentTypes: [.folder]) { if case .success(let folder) = $0 { change(folder: folder.path(percentEncoded: false), model.features.backups?.schedule) } }
        .alert("Delete this backup?", isPresented: Binding(get: { removing != nil }, set: { if !$0 { removing = nil } }), presenting: removing) { file in
            Button("Delete", role: .destructive) { model.attempt { try await model.client?.removeBackup(file.file); try await model.features.refresh(["backups"]) } }
            Button("Cancel", role: .cancel) {}
        } message: { file in Text("The one from \(file.created.formatted(date: .long, time: .shortened)). There is no way back") }
    }

    private static func words(_ contents: Feature.BackupContents) -> String {
        if let problem = contents.problem { return problem }
        let inside = ["\(contents.servers) servers", contents.keys ? "keys" : "", contents.secrets ? "secrets" : ""].filter { !$0.isEmpty }
        return "Can be restored: \(inside.joined(separator: ", "))\(contents.version.map { ", made with Fleet \($0)" } ?? "")"
    }
    private func look(_ file: Feature.Backups.Backup) { model.attempt { if let client = model.client { contents[file.file] = try await client.checkBackup(file.file) } } }
    private func change(every: String? = nil, keep: Int? = nil, folder: String? = nil, _ plan: Feature.Backups.Plan?) {
        model.attempt {
            try await model.client?.scheduleBackups(every: every ?? plan?.every ?? "", keep: keep ?? plan?.keep ?? 7, folder: folder ?? plan?.folder ?? "")
            try await model.features.refresh(["backups"])
        }
    }
}

/// Programs that write code or do chores, and whether they know how to use Fleet.
struct HelperSettings: View {
    @Environment(AppModel.self) private var model
    @State private var request = WorkRequest()

    var body: some View {
        let all = model.features.helpers, here = all.filter { $0.found || $0.state != "none" }, others = all.filter { !$0.found && $0.state == "none" }
        Form {
            Section {
                ForEach(here) { row($0) }
                if here.isEmpty { Text("None of the programs Fleet knows was found on this Mac").foregroundStyle(.secondary) }
                if request.speaks { WorkStatus(request: request) }
            } header: { Text("On this Mac") } footer: { Text("They get instructions for Fleet and then use it like you do on the command line, within the same rules. To limit one, give it an access of its own under Security").foregroundStyle(.secondary) }
            if !others.isEmpty { Section("Not found here") { ForEach(others) { row($0) } } }
        }
    }

    private func row(_ helper: Feature.Helper) -> some View {
        LabeledContent {
            switch helper.state {
            case "none": Button("Teach it Fleet") { teach(helper, true) }.disabled(!helper.found)
            case "old": Button("Teach it anew") { teach(helper, true) }
            default: Button("Forget it") { teach(helper, false) }
            }
        } label: {
            Text(helper.name)
            Text(helper.error ?? (helper.state == "current" ? "Knows Fleet" : helper.state == "old" ? "Knows an older Fleet" : helper.state == "changed" ? "Somebody has changed its instructions" : "Does not know Fleet"))
        }
    }

    private func teach(_ helper: Feature.Helper, _ on: Bool) {
        request.send(model) { client, confirmed in
            try await client.teach(helper.id, on, confirmed: confirmed)
            try await model.features.refresh(["helpers"])
        }
    }
}

/// What the controller itself can be told, with a sentence on each.
struct FleetSettings: View {
    @Environment(AppModel.self) private var model
    @State private var request = WorkRequest()
    @State private var restart = false

    var body: some View {
        let settings = model.features.settings, sections = settings.reduce(into: [String]()) { if !$0.contains($1.section) { $0.append($1.section) } }
        Form {
            if settings.isEmpty { Section("Fleet controller") { LabeledContent("Version", value: model.hello?.version ?? "Not connected") } }
            if restart { HStack { Sign(kind: .warning); Text("One change counts once Fleet has started again. It does so by itself after the next update or restart of this Mac").fixedSize(horizontal: false, vertical: true) } }
            if request.speaks { WorkStatus(request: request) }
            ForEach(sections, id: \.self) { section in
                Section(section) { ForEach(settings.filter { $0.section == section }) { SettingRow(setting: $0) { change($0, $1) } } }
            }
        }
    }

    private func change(_ setting: Feature.Setting, _ value: SettingValue) {
        guard value != setting.value else { return }
        request.send(model) { client, confirmed in
            try await client.save(setting, to: value, confirmed: confirmed)
            try await model.features.refresh(["settings"])
            if setting.restart == true { restart = true }
        }
    }
}

private struct SettingRow: View {
    var setting: Feature.Setting
    var change: (Feature.Setting, SettingValue) -> Void
    @State private var text = ""

    var body: some View {
        Explained(setting.title, setting.help) {
            switch setting.value {
            case .flag(let on): Toggle(setting.title, isOn: Binding(get: { on }, set: { change(setting, .flag($0)) })).labelsHidden()
            case .number(let number):
                Stepper(value: Binding(get: { Int(number) }, set: { change(setting, .number(Double($0))) }), in: (setting.min ?? 0)...(setting.max ?? 65535)) { Text(verbatim: "\(Int(number))").monospacedDigit() }
            case .text(let now):
                if setting.kind == "choice" {
                    Picker(setting.title, selection: Binding(get: { now }, set: { change(setting, .text($0)) })) { ForEach(setting.choices ?? [], id: \.value) { Text($0.title).tag($0.value) } }.labelsHidden().fixedSize()
                } else {
                    TextField(setting.title, text: $text).labelsHidden().frame(width: 170).multilineTextAlignment(.trailing).onSubmit { change(setting, .text(text)) }.onChange(of: now, initial: true) { text = now }
                }
            }
        }
    }
}

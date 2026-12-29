// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Everything about one server that can be set: where it is, its group, how Fleet
/// signs in to set it up, and how files are copied.
struct ServerConfiguration: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var server: Server
    @State private var before: Feature.Connection?
    @State private var now: Feature.Connection?
    @State private var joined = Joining()
    @State private var joining = Joining()
    @State private var request = WorkRequest()
    /// The agent is being set up again.
    @State private var renewing = false

    private var problem: String? { now?.tidy.problem ?? model.problem(with: joining) }
    private var changed: Bool { now?.tidy != before || joining != joined }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            if renewing, let now { SetUpAgain(connection: now) { renewing = false } } else {
                VStack(alignment: .leading, spacing: 4) {
                    Text("Configuration of \(server.name)").font(.title).accessibilityAddTraits(.isHeader)
                    Text("Changes here are for this server only").foregroundStyle(Ink.text2)
                }
                .padding([.horizontal, .top], Metrics.edge)
                if let shown = Binding($now) { form(shown) } else { WorkStatus(request: request).padding(Metrics.edge).frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading) }
                VStack(alignment: .leading, spacing: 10) {
                    if let problem { Text(problem).foregroundStyle(Ink.amber) } else if now != nil { WorkStatus(request: request) }
                    HStack(spacing: 10) {
                        Button("Settings of Fleet itself") { dismiss(); model.settingsTab = 4; model.settings() }.buttonStyle(.quiet).help("What counts for all servers, such as how often they are measured")
                        Spacer()
                        Button("Cancel") { dismiss() }.buttonStyle(.quiet).keyboardShortcut(.cancelAction)
                        Button("Save", action: save).buttonStyle(.strong).keyboardShortcut(.defaultAction).disabled(!changed || problem != nil || request.busy || joining.pick == .new && joining.typed.isEmpty)
                    }
                }
                .padding(.horizontal, Metrics.edge).padding(.vertical, 16)
            }
        }
        .font(.reading).monospacedDigit().tint(Ink.text2).foregroundStyle(Ink.text).background(Ink.ground)
        .frame(width: 580 * Metrics.zoom).frame(minHeight: renewing ? 0 : 420, idealHeight: renewing ? nil : 640 * Metrics.zoom, maxHeight: renewing ? nil : 720 * Metrics.zoom)
        .onAppear {
            if let group = model.grouped.first(where: { $0.name == server.group }) { joined = Joining(pick: .known(group.name)) }
            joining = joined
        }
        .task { load() }
    }

    private func form(_ now: Binding<Feature.Connection>) -> some View {
        let it = now.wrappedValue
        return Form {
            Section {
                if it.callsHome {
                    Text("It connects to Fleet by itself, so there is no address to set here").foregroundStyle(Ink.text2)
                } else {
                    line("Address", now.address, "Host name or IP address")
                    number("Port of the agent", now.port)
                    line("Key for the agent", now.key, "Fleet’s own key")
                }
            } header: { Text("Where Fleet finds it") } footer: { if !it.callsHome { about("Before it saves this, Fleet connects there and makes sure that it is the same server") } }
            Section { LabeledContent("Group") { GroupChoice(joining: $joining) } }
            if !it.callsHome {
                Section {
                    line("User", now.login.user, "root")
                    number("SSH port", now.login.port)
                    line("SSH key file", now.login.key, "Fleet’s own key")
                    Toggle("Use sudo", isOn: now.login.sudo)
                    LabeledContent("Agent") { Button("Set it up again…") { renewing = true }.disabled(changed).help(changed ? "Save the changes first" : "Installs the agent anew, also on another port") }
                } header: { Text("Signing in over SSH") } footer: { about("Fleet needs this only to install its agent or to set it up again. It never keeps a password") }
            }
            Section {
                line("Folder", now.transfer.folder, "Fleet’s own choice")
                if !it.callsHome {
                    LabeledContent("Connections for one file") {
                        Stepper(value: now.transfer.streams, in: 0...32) { Text(it.transfer.streams == 0 ? "Fleet’s own choice" : "\(it.transfer.streams)").foregroundStyle(Ink.text2) }
                    }
                }
            } header: { Text("Copying files") } footer: { about("Where a file goes when no folder is named") }
            if !it.identity.isEmpty {
                Section("Identity") {
                    HStack { Text(verbatim: it.identity).font(.code(12)).foregroundStyle(Ink.text2).textSelection(.enabled).lineLimit(1).truncationMode(.middle); Spacer(); CopyValue(text: it.identity, label: "Copy the identity") }
                }
            }
        }
        .formStyle(.grouped).toggleStyle(.switch).scrollContentBackground(.hidden)
    }

    private func about(_ words: String) -> some View { Text(words).font(.quiet).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true) }
    private func line(_ title: String, _ text: Binding<String>, _ prompt: String) -> some View { TextField(title, text: text, prompt: Text(prompt)).lineLimit(1) }
    /// What is no number counts as 0, which no port is.
    private func number(_ title: String, _ value: Binding<Int>) -> some View {
        TextField(title, text: Binding(get: { value.wrappedValue == 0 ? "" : String(value.wrappedValue) }, set: { value.wrappedValue = Int($0) ?? 0 }))
    }

    private func load() {
        func show(_ place: Feature.Connection) { (before, now) = (place, place) }
        if model.isDemo { return show(model.demoPlace(server)) }
        request.send(model) { client, _ in show(try await client.connection(server.name)) }
    }

    private func save() {
        guard let before, let now = now?.tidy, problem == nil else { return }
        let change = now.change(from: before)
        if model.isDemo { model.demoPlaces[server.name] = now; return finish(change != nil) }
        guard let change else { return finish(false) }
        request.send(model) { client, confirmed in
            _ = try await client.save(change, confirmed: confirmed)
            finish(true)
        }
    }

    /// The group is a tag, which is kept elsewhere.
    private func finish(_ saved: Bool) {
        dismiss()
        guard joining != joined else { if saved { model.say("Saved") }; return }
        if joining.pick == .new, let tag = model.tag(for: joining) { model.retag(tag.changes(in: model.servers, was: nil, members: [server.name]), "\(server.name) in \(tag.name)") } else {
            model.move([server.name], to: model.tag(for: joining)?.name)
        }
    }
}

/// Installs the agent anew, if one likes on another port.
private struct SetUpAgain: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var connection: Feature.Connection
    var back: () -> Void
    @State private var port: String
    @State private var way = SignInWith.Way.key
    @State private var key: String
    @State private var password = ""
    @State private var run = SetupRun()

    init(connection: Feature.Connection, back: @escaping () -> Void) {
        (self.connection, self.back) = (connection, back)
        _port = State(initialValue: String(connection.port))
        _key = State(initialValue: connection.login.key)
    }

    private var ready: Bool { Int(port).map { (1...65535).contains($0) && $0 != connection.login.port } == true && (way == .key || !password.isEmpty) }

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            VStack(alignment: .leading, spacing: 4) {
                Text("Set up the agent on \(connection.server) again").font(.title).accessibilityAddTraits(.isHeader)
                Text(run.shown ? "This takes about a minute" : "Fleet signs in as \(connection.login.user) and installs its agent anew. The server itself, its group and its history stay as they are").foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true)
            }
            if run.shown { SetupSteps(run: run) } else {
                HStack(alignment: .bottom, spacing: 14) {
                    Field(title: "Port of the agent") { TextField("Port of the agent", text: $port).font(.code()).typed() }.frame(width: 120 * Metrics.zoom)
                    Text("With another port the agent moves there. The firewall of the server has to allow it").font(.quiet).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true).padding(.bottom, 4)
                }
                SignInWith(way: $way, key: $key, password: $password)
            }
            HStack(spacing: 10) {
                Button("Back") { back() }.buttonStyle(.quiet).disabled(run.working)
                Spacer()
                Button("Cancel") { dismiss() }.buttonStyle(.quiet).keyboardShortcut(.cancelAction)
                if run.problem != nil { Button("Change the details") { run.again() }.buttonStyle(.normal) }
                Button(run.working ? "Setting up" : "Set up again", action: start).buttonStyle(.strong).keyboardShortcut(.defaultAction).disabled(!ready || run.working)
            }
        }
        .padding(Metrics.edge)
    }

    private func start() {
        let order = FleetClient.NewServer(name: connection.server, address: connection.address, port: connection.login.port, user: connection.login.user, key: way == .key ? NSString(string: key).expandingTildeInPath : nil,
                                          password: way == .password ? password : nil, sudo: connection.login.sudo, agentPort: Int(port))
        run.start(model) { try await $0.setUp(order) } done: {
            password = ""
            if model.isDemo { var place = connection; place.port = order.agentPort ?? place.port; model.demoPlaces[connection.server] = place }
            model.say("The agent on \(connection.server) is set up")
            dismiss()
        }
    }
}

// MARK: With the made-up servers

extension AppModel {
    func demoPlace(_ server: Server) -> Feature.Connection {
        demoPlaces[server.name] ?? Feature.Connection(server: server.name, address: "\(server.name).example.com", identity: "SHA256:uGgBGiGYYd0xg0FSIkaXqG7pZ2n3Wf0cVtRkq4mYb1E", login: .init(key: "/Users/you/.ssh/id_ed25519"))
    }

    func addDemo(_ order: FleetClient.NewServer, _ tag: GroupTag?) {
        var server = Server(name: order.name, group: Server.withoutGroup, system: "Debian 13", doing: "Idle", cpu: 0.04, memory: 0.18, disk: 0.12, uptime: "1 day", cpuHistory: Demo.wave(seed: 31, base: 0.05, swing: 0.02))
        server.retag(tag.map { [$0.key: $0.value] } ?? [:])
        servers.removeAll { $0.name == order.name }
        servers.append(server)
        demoPlaces[order.name] = Feature.Connection(server: order.name, address: order.address, port: order.agentPort ?? 2222, identity: demoPlace(server).identity, login: .init(user: order.user, port: order.port, key: order.key ?? "", sudo: order.sudo))
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct AddServer: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var name = ""
    @State private var address = ""
    @State private var user = "root"
    @State private var port = "22"
    @State private var way = SignInWith.Way.key
    /// The server connects to Fleet instead of the other way round.
    @State private var callsHome = false
    @State private var key = "~/.ssh/id_ed25519"
    @State private var password = ""
    @State private var sudo = false
    @State private var joining = Joining()
    @State private var agentPort = ""
    @State private var more = false
    @State private var run = SetupRun()
    /// For the pictures. Nobody else chooses a group beforehand.
    private let first: Joining?

    init(joining: Joining? = nil, more: Bool = false) { (first, _more) = (joining, State(initialValue: more)) }

    /// The port that new agents get, which is a setting.
    private var usual: String { if case .number(let port) = model.features.settings.first(where: { $0.key == "agent-port" })?.value { String(Int(port)) } else { "2222" } }

    private var ready: Bool {
        func isPort(_ text: String) -> Bool { Int(text).map { (1...65535).contains($0) } == true }
        return !address.isEmpty && !name.isEmpty && !name.hasPrefix("-") && !address.hasPrefix("-") && !user.isEmpty && isPort(port) && (agentPort.isEmpty || isPort(agentPort) && agentPort != port)
            && (way == .key || !password.isEmpty) && (joining.pick != .new || !joining.typed.isEmpty) && model.problem(with: joining) == nil
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text(run.shown ? name : "New server").font(.title).accessibilityAddTraits(.isHeader)
            Text(run.shown ? "This takes about a minute" : "Fleet signs in and puts a small agent on the server. After that they talk to each other directly").font(.reading).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true).padding(.top, 4).padding(.bottom, 18)
            if !run.shown, model.features.has("enroll") { Switcher(options: [(false, "Fleet can reach it"), (true, "It is behind a firewall")], chosen: $callsHome).padding(.bottom, 16) }
            if callsHome { EnrollServer(joining: $joining) } else {
                if run.shown { SetupSteps(run: run) } else { form }
                HStack(spacing: 12) {
                    Spacer()
                    Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction).buttonStyle(.quiet)
                    if run.problem != nil { Button("Change the details") { run.again() }.buttonStyle(.normal) }
                    Button(run.working ? "Adding" : "Add server") { add() }.buttonStyle(.strong).keyboardShortcut(.defaultAction).disabled(!ready || run.working)
                }
                .padding(.top, 18)
            }
        }
        .font(.reading).monospacedDigit().tint(Ink.text2).padding(Metrics.edge).frame(width: 520 * Metrics.zoom).background(Ink.ground)
        .onAppear { if let first { joining = first }; if model.isDemo, address.isEmpty { example() } }
    }

    private var form: some View {
        VStack(alignment: .leading, spacing: 12) {
            Field(title: "Address") {
                TextField("Address", text: $address, prompt: Text("Host name or IP address")).typed()
                    .onChange(of: address) { old, new in if name == Self.suggested(old) { name = Self.suggested(new) } }
            }
            Text("Your provider shows it beside the server, for example 203.0.113.10").font(.quiet).foregroundStyle(Ink.text3).padding(.top, -6)
            HStack(alignment: .top, spacing: 18) {
                Field(title: "Name") { TextField("Name", text: $name, prompt: Text("web-01")).typed() }
                Field(title: "Sign in as") { TextField("Sign in as", text: $user).typed() }.frame(width: 130 * Metrics.zoom)
                Field(title: "Port") { TextField("SSH port", text: $port).font(.code()).typed() }.frame(width: 82 * Metrics.zoom)
            }
            SignInWith(way: $way, key: $key, password: $password)
            Field(title: "Group") { GroupChoice(joining: $joining, tells: true) }
            DisclosureGroup("More options", isExpanded: $more) {
                VStack(alignment: .leading, spacing: 12) {
                    if model.features.has("connection") {
                        HStack(alignment: .bottom, spacing: 14) {
                            Field(title: "Port of the agent") { TextField("Port of the agent", text: $agentPort, prompt: Text(verbatim: usual)).font(.code()).typed() }.frame(width: 120 * Metrics.zoom)
                            Text("Where Fleet reaches it from then on. Its firewall has to allow it").font(.quiet).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true).padding(.bottom, 7)
                        }
                    }
                    Toggle("Use sudo to install the agent", isOn: $sudo).toggleStyle(.switch).disabled(user == "root")
                }
                .padding(.top, 10).frame(maxWidth: .infinity, alignment: .leading)
            }
            .foregroundStyle(Ink.text2)
        }
    }

    /// The first part of a host name; an address of numbers suggests nothing.
    private static func suggested(_ address: String) -> String {
        let first = address.split(separator: ".").first.map(String.init) ?? ""
        return first.contains { $0.isLetter } && !address.contains(":") ? first : ""
    }

    /// So that one can try it with the made-up servers at once.
    private func example() { (address, name) = ("shop-02.example.com", "shop-02") }

    private func add() {
        let server = FleetClient.NewServer(name: name, address: address, port: Int(port) ?? 22, user: user, key: way == .key && !key.isEmpty ? NSString(string: key).expandingTildeInPath : nil,
                                           password: way == .password ? password : nil, sudo: sudo && user != "root", agentPort: Int(agentPort))
        run.start(model) { client in
            let id = try await client.add(server)
            // It is on the list from now on, so it can have its group.
            await model.put(server.name, into: joining, client)
            return id
        } done: {
            password = ""
            if model.isDemo { model.addDemo(server, model.tag(for: joining)) }
            model.say("\(server.name) is part of the fleet")
            dismiss()
            model.open(server.name)
        }
    }
}

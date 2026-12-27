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
    @State private var way = Way.key
    /// The server connects to Fleet instead of the other way round.
    @State private var callsHome = false
    @State private var key = "~/.ssh/id_ed25519"
    @State private var password = ""
    @State private var sudo = false
    @State private var working = false
    @State private var steps: [Step] = []
    @State private var details: String?
    @State private var problem: String?

    private enum Way: String, CaseIterable { case key = "SSH key", password = "Password" }

    private var ready: Bool {
        !address.isEmpty && !name.isEmpty && !name.hasPrefix("-") && !address.hasPrefix("-") && !user.isEmpty && Int(port).map { (1...65535).contains($0) } == true && (way == .key ? !key.isEmpty : !password.isEmpty)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text(working || !steps.isEmpty ? name : "Add a server").font(.title).accessibilityAddTraits(.isHeader)
            Text(working || !steps.isEmpty ? "This takes about a minute" : "Fleet signs in and puts a small agent on the server. After that they talk to each other directly").font(.reading).foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true).padding(.top, 4).padding(.bottom, 18)
            if !working, steps.isEmpty, model.features.has("enroll") { Switcher(options: [(false, "Fleet can reach it"), (true, "It is behind a firewall")], chosen: $callsHome).padding(.bottom, 16) }
            if callsHome { EnrollServer() } else {
            if working || !steps.isEmpty { progress } else { form }
            if let problem { Text(problem).font(.reading).foregroundStyle(Ink.red).lineLimit(3).fixedSize(horizontal: false, vertical: true).textSelection(.enabled).padding(.top, 22) }
            HStack(spacing: 12) {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction).buttonStyle(.quiet)
                if problem != nil && !steps.isEmpty { Button("Change the details") { steps = []; problem = nil; details = nil }.buttonStyle(.normal) }
                Button(working ? "Adding" : "Add server") { add() }.buttonStyle(.strong).keyboardShortcut(.defaultAction).disabled(!ready || working)
            }
            .padding(.top, 18)
            }
        }
        .font(.reading).monospacedDigit().tint(Ink.text2).padding(Metrics.edge).frame(width: 520 * Metrics.zoom).background(Ink.ground)
    }

    private var form: some View {
        VStack(alignment: .leading, spacing: 12) {
            Field(title: "Address") {
                TextField("Address", text: $address, prompt: Text("Host name or IP address")).typed()
                    .onChange(of: address) { old, new in if name == Self.suggested(old) { name = Self.suggested(new) } }
            }
            Text("Your provider shows it beside the server, for example 203.0.113.10").font(.quiet).foregroundStyle(Ink.text3).padding(.top, -6)
            HStack(spacing: 18) {
                Field(title: "Name") { TextField("Name", text: $name, prompt: Text("web-01")).typed() }
                Field(title: "Sign in as") { TextField("Sign in as", text: $user).typed() }.frame(width: 130 * Metrics.zoom)
                Field(title: "Port") { TextField("SSH port", text: $port).font(.code()).typed() }.frame(width: 82 * Metrics.zoom)
            }
            Field(title: "With") {
                HStack(spacing: 14) {
                    Switcher(options: Way.allCases.map { ($0, $0.rawValue) }, chosen: $way)
                    if way == .key { TextField("Key file", text: $key).font(.code()).typed() } else { SecureField("Password", text: $password).typed() }
                }
            }
            if user != "root" { Toggle("Use sudo to install the agent", isOn: $sudo).toggleStyle(.switch).font(.reading) }
        }
    }

    private static let stages = [("connect", "Signing in"), ("install", "Installing the agent"), ("start", "Starting the agent"), ("answer", "Waiting for its first answer")]

    private var progress: some View {
        VStack(alignment: .leading, spacing: 20) {
            ForEach(Self.stages, id: \.0) { stage, title in
                let step = steps.first { $0.stage == stage }
                HStack(alignment: .top, spacing: 18) {
                    Sign(kind: step?.state == .failed ? .failed : step?.state == .done ? .done : step?.state == .running ? .running : .waiting)
                    VStack(alignment: .leading, spacing: 2) {
                        Text(title).font(.reading).foregroundStyle(step == nil ? Ink.text3 : Ink.text)
                        if let summary = step?.summary, !summary.isEmpty { Text(summary).font(.reading).foregroundStyle(step?.state == .failed ? Ink.red : Ink.text2).fixedSize(horizontal: false, vertical: true) }
                    }
                }
            }
            if let details { DisclosureGroup("Details") { Text(verbatim: details).font(.code()).textSelection(.enabled).padding(.top, 8) }.font(.reading) }
        }
        .frame(maxWidth: .infinity, minHeight: 236, alignment: .topLeading)
    }

    /// The first part of a host name; an address of numbers suggests nothing.
    private static func suggested(_ address: String) -> String {
        let first = address.split(separator: ".").first.map(String.init) ?? ""
        return first.contains { $0.isLetter } && !address.contains(":") ? first : ""
    }

    private func add() {
        guard let client = model.client else { return dismiss() }
        let server = FleetClient.NewServer(name: name, address: address, port: Int(port) ?? 22, user: user, key: way == .key ? NSString(string: key).expandingTildeInPath : nil,
                                           password: way == .password ? password : nil, sudo: sudo && user != "root")
        (working, problem, details, steps) = (true, nil, nil, [Step(stage: "connect", state: .running)])
        Task {
            defer { working = false }
            do {
                let id = try await client.add(server)
                try await client.stages("/api/app/servers/add/stream", id) { step in
                    if let i = steps.firstIndex(where: { $0.stage == step.stage }) { steps[i] = step } else { steps.append(step) }
                }
                password = ""
                model.say("\(name) is part of the fleet")
                dismiss()
                model.open(name)
            } catch {
                (problem, details) = (error.localizedDescription, (error as? FleetError)?.hint)
                if let i = steps.lastIndex(where: { $0.state == .running }) { steps[i] = Step(stage: steps[i].stage, state: .failed, summary: steps[i].summary) }
            }
        }
    }
}

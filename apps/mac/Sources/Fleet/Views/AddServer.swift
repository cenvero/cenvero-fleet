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
        VStack(spacing: 0) {
            Text("Add a server").font(.title).frame(maxWidth: .infinity, alignment: .leading).padding([.horizontal, .top], 20).accessibilityAddTraits(.isHeader)
            Stage {
                HStack(spacing: 0) {
                    Computer().frame(width: 104)
                    Rectangle().fill(working ? Glow.accent : Glow.cable).frame(width: 110, height: 1.4)
                    HStack {
                        Light(health: problem != nil ? .offline : .pending)
                        Text(name.isEmpty ? "new server" : name).font(.unit(13.5, .medium)).foregroundStyle(name.isEmpty ? Glow.text3 : Glow.text).lineLimit(1)
                        Spacer()
                        Slats(value: 0, count: 14).frame(width: 74, height: 14)
                    }
                    .padding(.horizontal, 16).frame(width: 268, height: 46).modifier(Plate(alarm: problem != nil))
                }
                .frame(maxWidth: .infinity).padding(.vertical, 26)
            }
            .padding(20)
            if working || !steps.isEmpty { progress } else { form }
            HStack {
                if let problem { Text(problem).font(.system(size: 13)).foregroundStyle(Ink.red).lineLimit(3).textSelection(.enabled) }
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction)
                if problem != nil && !steps.isEmpty { Button("Change the details") { steps = []; problem = nil; details = nil } }
                Button(working ? "Adding" : "Add server") { add() }.buttonStyle(.glassProminent).keyboardShortcut(.defaultAction).disabled(!ready || working)
            }
            .controlSize(.large).padding(20)
        }
        .frame(width: 600)
    }

    private var form: some View {
        Form {
            TextField("Address", text: $address, prompt: Text("203.0.113.20 or server.example.com"))
                .onChange(of: address) { old, new in if name == Self.suggested(old) { name = Self.suggested(new) } }
            TextField("Name", text: $name, prompt: Text("web-01"))
            TextField("Sign in as", text: $user)
            TextField("SSH port", text: $port)
            Picker("With", selection: $way) { ForEach(Way.allCases, id: \.self) { Text($0.rawValue).tag($0) } }.pickerStyle(.segmented)
            if way == .key { TextField("Key file", text: $key) } else { SecureField("Password", text: $password) }
            if user != "root" { Toggle("Use sudo to install the agent", isOn: $sudo) }
        }
        .formStyle(.grouped).scrollDisabled(true).frame(height: user == "root" ? 268 : 306)
    }

    private static let stages = [("connect", "Signing in"), ("install", "Putting the agent there"), ("start", "Starting it"), ("answer", "Waiting for its first answer")]

    private var progress: some View {
        VStack(alignment: .leading, spacing: 18) {
            ForEach(Self.stages, id: \.0) { stage, title in
                let step = steps.first { $0.stage == stage }
                HStack(alignment: .top, spacing: 14) {
                    StateSign(state: step?.state ?? .pending)
                    VStack(alignment: .leading, spacing: 2) {
                        Text(title).font(.system(size: 15, weight: .medium)).foregroundStyle(step == nil ? Ink.text3 : Ink.text)
                        if let summary = step?.summary, !summary.isEmpty { Text(summary).font(.system(size: 13)).foregroundStyle(step?.state == .failed ? Ink.red : Ink.text2).fixedSize(horizontal: false, vertical: true) }
                    }
                }
            }
            if let details { DisclosureGroup("Details") { Details(text: details).padding(.top, 8) }.font(.system(size: 13)) }
        }
        .frame(maxWidth: .infinity, minHeight: 236, alignment: .topLeading).padding(.horizontal, 32).padding(.top, 14)
        .animation(.smooth(duration: 0.25), value: steps)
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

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
    @State private var output = ""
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
            if working || !output.isEmpty { progress } else { form }
            HStack {
                if let problem { Text(problem).font(.system(size: 13)).foregroundStyle(Ink.red).lineLimit(3).textSelection(.enabled) }
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction)
                if problem != nil && !output.isEmpty { Button("Change the details") { output = ""; problem = nil } }
                Button(working ? "Connecting" : "Add server") { add() }.buttonStyle(.glassProminent).keyboardShortcut(.defaultAction).disabled(!ready || working)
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

    private var progress: some View {
        ScrollView {
            Text(output.isEmpty ? "Connecting to \(address)" : output).font(.unit(12)).lineSpacing(4).textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading).padding(14)
        }
        .defaultScrollAnchor(.bottom)
        .frame(height: 300).background(Color(hex: 0x161714), in: RoundedRectangle(cornerRadius: 12, style: .continuous)).foregroundStyle(Glow.text).environment(\.colorScheme, .dark)
        .padding(.horizontal, 20)
    }

    /// The first part of a host name; an address of numbers suggests nothing.
    private static func suggested(_ address: String) -> String {
        let first = address.split(separator: ".").first.map(String.init) ?? ""
        return first.contains { $0.isLetter } && !address.contains(":") ? first : ""
    }

    private func add() {
        guard let client = model.client else { return dismiss() }
        var arguments = [name, address, "--mode=direct", "--login-user=" + user]
        if port != "22" { arguments.append("--login-port=" + port) }
        if way == .key { arguments.append("--login-key=" + NSString(string: key).expandingTildeInPath) } else { arguments.append("--login-password-stdin") }
        arguments.append("--yes")
        if sudo && user != "root" { arguments.append("--sudo") }
        (working, problem, output) = (true, nil, "")
        Task {
            defer { working = false }
            do {
                // The password goes in through the input, never into the command line.
                let run = try await client.command(["server", "add"], arguments, input: way == .password ? password + "\n" : "")
                try await model.finish(run) { output += $0 }
                password = ""
                model.say("\(name) is part of the fleet")
                dismiss()
                model.open(name)
            } catch { problem = error.localizedDescription }
        }
    }
}

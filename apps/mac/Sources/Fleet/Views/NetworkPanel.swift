// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// What others can reach on a server, and what only the server itself can.
struct NetworkPanel: View {
    @Environment(AppModel.self) private var model
    var server: String
    var record: API.ServerDetail.Record?

    var body: some View {
        if model.features.has("ports") { PortList(server: server) } else { KnownPorts(server: server, record: record) }
    }
}

private struct PortList: View {
    @Environment(AppModel.self) private var model
    var server: String
    @State private var answer: Feature.Ports?
    @State private var problem: String?
    @State private var rules: [String] = []
    @State private var rulesShown = false
    @State private var opening = false
    @State private var request = WorkRequest()

    var body: some View {
        let ports = answer?.ports ?? [], reachable = ports.filter { $0.open == true && $0.local != true }, closed = ports.filter { $0.open == false || $0.local == true }, unknown = ports.filter { $0.open == nil && $0.local != true }
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                firewall
                if request.speaks { WorkStatus(request: request).padding(.horizontal, Metrics.edge).padding(.bottom, 10) }
                if let problem { Text(problem).font(.reading).foregroundStyle(Ink.red).padding(.horizontal, Metrics.edge).padding(.bottom, 10) }
                if answer == nil && problem == nil { ProgressView().controlSize(.small).padding(Metrics.edge) }
                part("Reachable from outside", reachable) { port in
                    if port.yours == true { Text("Fleet comes in here").font(.reading).foregroundStyle(Ink.text3).padding(.trailing, 8) } else { Button("Close") { set(port, open: false) }.buttonStyle(.quiet) }
                }
                part("Listening", unknown) { _ in EmptyView() }
                part("Only for the server itself", closed) { port in
                    if port.local != true { Button("Open") { set(port, open: true) }.buttonStyle(.quiet) }
                }
                if !rules.isEmpty { ruleList }
            }
        }
        .disabled(request.busy)
        .task(id: model.features.portsStamp) { await read(false) }
        .sheet(isPresented: $opening) { OpenPort(server: server, canAddRules: answer?.firewall?.kind == "ufw") { Task { await read(true) } }.environment(model) }
    }

    /// Whether anything keeps strangers out, in a sentence.
    private var firewall: some View {
        let wall = answer?.firewall, on = wall?.enabled == true, known = wall?.kind?.isEmpty == false
        return HStack(spacing: 9) {
            if answer != nil {
                Sign(kind: on ? .fine : known ? .warning : .waiting)
                Text(on ? "The firewall is on" : known ? "The firewall is off" : "No firewall that Fleet knows").font(.heading)
                Text(wall?.error ?? (on ? "It lets in only what is listed first" : known ? "Everything that listens can be reached" : "")).font(.reading).foregroundStyle(Ink.text2).lineLimit(1)
            }
            Spacer(minLength: 12)
            if known, !on { Button("Switch it on") { change { try await $0.switchFirewall(true, server: server, confirmed: $1) } }.buttonStyle(.normal) }
            if on { Button("Open a port") { opening = true }.buttonStyle(.normal) }
            Menu("More", systemImage: "ellipsis") {
                Button("Look again") { Task { await read(true) } }
                if on { Button("Switch the Firewall Off…") { change { try await $0.switchFirewall(false, server: server, confirmed: $1) } } }
            }
            .labelStyle(.iconOnly).menuStyle(.button).buttonStyle(.quiet).menuIndicator(.hidden).fixedSize()
        }
        .padding(.horizontal, Metrics.edge).frame(height: 48).overlay(alignment: .bottom) { Ink.line.frame(height: 1) }
    }

    @ViewBuilder private func part(_ title: String, _ ports: [Feature.Port], @ViewBuilder _ action: @escaping (Feature.Port) -> some View) -> some View {
        if !ports.isEmpty {
            Head(title, more: "\(ports.count)", height: Metrics.tall)
            Ink.line.frame(height: 1)
            ForEach(ports) { port in
                Line {
                    Text(verbatim: port.shown).font(.code()).frame(width: 90 * Metrics.zoom, alignment: .leading)
                    Text(port.what.isEmpty ? KnownPort.name(port.port) : port.what).frame(width: 190 * Metrics.zoom, alignment: .leading)
                    Text(about(port)).foregroundStyle(Ink.text2)
                    Spacer(minLength: 12)
                    if model.features.has("tunnels"), model.server(server)?.hasTunnels != false, port.listening, port.protocol == "tcp" { Button("Tunnel") { model.tunnelTo = server; model.show(.tunnels) }.buttonStyle(.quiet).help("Reach it from this Mac without opening it to others") }
                    action(port)
                }
            }
        }
    }

    private func about(_ port: Feature.Port) -> String {
        if !port.listening { return "Open, but nothing answers here" }
        guard port.open == true, let from = port.from, !from.isEmpty else { return "" }
        return from == "anywhere" ? "For everybody" : "Only from \(from)"
    }

    private var ruleList: some View {
        DisclosureGroup("The rules as the firewall writes them", isExpanded: $rulesShown) {
            VStack(alignment: .leading, spacing: 5) { ForEach(Array(rules.enumerated()), id: \.offset) { Text(verbatim: $0.element).font(.code()).textSelection(.enabled) } }.frame(maxWidth: .infinity, alignment: .leading).padding(.top, 8)
        }
        .font(.reading).foregroundStyle(Ink.text2).padding(Metrics.edge).moves(.slide, rulesShown)
    }

    private func set(_ port: Feature.Port, open: Bool) {
        change { try await $0.setPort(port.port, port.protocol, open: open, on: server, confirmed: $1) }
    }

    /// Every change goes back by itself; the bar on top asks whether to keep it.
    private func change(_ work: @escaping @MainActor (FleetClient, Bool) async throws -> Bool) {
        request.send(model) { client, confirmed in
            _ = try await work(client, confirmed)
            try await model.features.refresh(["guards"])
            await read(true)
        }
    }

    private func read(_ again: Bool) async {
        guard let client = model.client else {
            if model.isDemo { let demo = DemoFeatures().ports(of: server); (answer, rules) = (demo, demo.rules ?? []) }
            return
        }
        do {
            answer = try await client.ports(of: server, refresh: again)
            problem = answer?.error
            if answer?.firewall?.kind?.isEmpty == false { rules = (try? await client.firewallRules(of: server)) ?? [] }
        } catch is CancellationError {} catch { problem = error.localizedDescription }
    }
}

/// Opens a port to everybody, or to some addresses.
private struct OpenPort: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var server: String
    var canAddRules: Bool
    var done: () -> Void
    @State private var port = ""
    @State private var name = "tcp"
    @State private var from = ""
    @State private var request = WorkRequest()

    var body: some View {
        let number = Int(port).flatMap { (1...65535).contains($0) ? $0 : nil }, source = from.trimmingCharacters(in: .whitespaces)
        VStack(alignment: .leading, spacing: 14) {
            Text("Open a port on \(server)").font(.title)
            Text("It closes again by itself after three minutes unless you keep it. So a mistake cannot lock you out").font(.reading).foregroundStyle(Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true)
            HStack(alignment: .bottom, spacing: 14) {
                Field(title: "Port") { TextField("Port", text: $port, prompt: Text("443")).font(.code()).typed() }.frame(width: 110 * Metrics.zoom)
                Switcher(options: [("tcp", "TCP"), ("udp", "UDP")], chosen: $name)
                if let number { Text(KnownPort.name(number)).font(.reading).foregroundStyle(Ink.text2).padding(.bottom, 6) }
            }
            if canAddRules {
                Field(title: "For whom") { TextField("For whom", text: $from, prompt: Text("Everybody, or a network such as 10.0.0.0/8")).typed() }
            }
            WorkStatus(request: request)
            HStack {
                Spacer()
                Button("Cancel") { dismiss() }.buttonStyle(.normal).keyboardShortcut(.cancelAction)
                Button("Open") {
                    guard let number else { return }
                    let name = name, server = server
                    request.send(model) { client, confirmed in
                        if source.isEmpty { try await client.setPort(number, name, open: true, on: server, confirmed: confirmed) }
                        else { try await client.addFirewallRule("allow from \(source) to any port \(number)/\(name)", server: server, confirmed: confirmed) }
                        try await model.features.refresh(["guards"])
                        done(); dismiss()
                    }
                }
                .buttonStyle(.strong).keyboardShortcut(.defaultAction).disabled(number == nil)
            }
        }
        .disabled(request.busy).font(.reading).padding(Metrics.edge).frame(width: 440 * Metrics.zoom).background(Ink.ground)
    }
}

/// The same from a daemon that only knows what Fleet itself has opened.
private struct KnownPorts: View {
    @Environment(AppModel.self) private var model
    var server: String
    var record: API.ServerDetail.Record?
    @State private var listeners: [Feature.Listener] = []

    var body: some View {
        let ports = (record?.openPorts ?? []).sorted(), possible = model.jobs.can("open-port", [model.server(server)].compactMap(\.self)), on = record?.firewall?.enabled == true
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                Head(text: "Open ports", more: "\(ports.count), \(on ? "firewall on" : "no firewall that Fleet knows of")", height: 48) { if possible { Button("Open a port") { model.jobs.ask("open-port", on: [server], in: model) }.buttonStyle(.normal) } }
                Ink.line.frame(height: 1)
                if ports.isEmpty { Text(possible ? "Fleet has opened no ports here" : "Fleet manages the firewall of Linux servers only").font(.reading).foregroundStyle(Ink.text2).padding(Metrics.edge) }
                ForEach(ports, id: \.self) { port in line(port, KnownPort.name(port), possible ? ("Close", { model.jobs.ask("close-port", on: [server], with: ["port": "\(port)"], in: model) }) : nil) }
                let closed = listeners.filter { !ports.contains($0.port) }
                if !closed.isEmpty {
                    Head("Listening, but closed", more: "\(closed.count)", height: Metrics.tall)
                    Ink.line.frame(height: 1)
                    ForEach(closed) { item in line(item.port, item.name ?? item.program ?? "", possible ? ("Open", { model.jobs.ask("open-port", on: [server], with: ["port": "\(item.port)"], in: model) }) : nil) }
                }
            }
        }
        .task { listeners = model.isDemo ? DemoFeatures().listeners : model.features.has("tunnels") ? (try? await model.client?.listeners(on: server)) ?? [] : [] }
    }

    private func line(_ port: Int, _ name: String, _ action: (title: String, run: () -> Void)?) -> some View {
        Line {
            Text(verbatim: "\(port)").font(.code()).frame(width: 90, alignment: .leading)
            Text(name)
            Spacer(minLength: 12)
            if model.features.has("tunnels") && model.server(server)?.hasTunnels != false { Button("Tunnel") { model.tunnelTo = server; model.show(.tunnels) }.buttonStyle(.quiet) }
            if let action { Button(action.title, action: action.run).buttonStyle(.quiet) }
        }
    }
}

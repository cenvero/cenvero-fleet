// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct TunnelsView: View {
    @Environment(AppModel.self) private var model
    @State private var selected: String?
    @State private var server = ""
    @State private var services: [String: [Feature.Listener]] = [:]
    @State private var errors: [String: String] = [:]
    @State private var reload = 0
    @State private var making = false

    private var tunnels: [Feature.Tunnel] { model.features.tunnels }
    private var names: [String] { Set(tunnels.filter(\.isOpen).map(\.server) + [server]).subtracting([""]).sorted() }

    var body: some View {
        WorkSplit {
            VStack(spacing: 0) {
                Head(text: "Tunnels", more: "\(tunnels.count)") { Button("New tunnel") { model.details = true; making = true }.buttonStyle(.normal).disabled(model.servers.isEmpty) }
                Rows(items: tunnels, selection: Binding(get: { selected }, set: { selected = $0; making = false }), width: 750) {
                    Columns {
                        Text("Name").column(150)
                        Text("On this Mac").column(156)
                        Text("Leads to").column(150)
                        Text("Open for").column()
                        Text("Traffic").column(100, end: true)
                        Color.clear.column(84)
                    }
                    if tunnels.isEmpty {
                        Beginning(title: "No tunnels", text: "Reach something that only a server can reach, such as its database, from this Mac. Only this Mac can use it") {
                            if model.servers.isEmpty { Button("Add a server") { model.addingServer = true }.buttonStyle(model.primary) }
                        }
                    }
                } cells: { item in
                    HStack(spacing: 0) { row(item) }.contentShape(Rectangle())
                        .contextMenu { actions(item, "127.0.0.1:\(item.localPort)") }
                }
            }
        } details: {
            if !making, let item = tunnels.first(where: { $0.id == selected }) { about(item) }
            else if !model.servers.isEmpty {
                TunnelForm(server: $server, services: services[server], problem: errors[server], refresh: {
                    services[server] = nil
                    errors[server] = nil
                    reload += 1
                }, close: tunnels.isEmpty ? nil : { making = false }, opened: { selected = $0; making = false }).id(server)
            }
        }
        .onChange(of: model.tunnelTo, initial: true) { _, name in
            if let name { server = name; model.tunnelTo = nil; model.details = true; making = true }
            else if server.isEmpty { server = (model.servers.first(where: \.hasTunnels) ?? model.servers.first)?.name ?? "" }
        }
        .onAppear { selected = tunnels.first?.id }
        .task(id: names + [String(reload)]) { await load() }
    }

    @ViewBuilder private func row(_ item: Feature.Tunnel) -> some View {
        let address = "127.0.0.1:\(item.localPort)", failed = item.state == "failed"
        let active = item.isOpen || item.state == "connecting"
        HStack(spacing: 9) {
            Sign(kind: failed ? .failed : item.isOpen ? .fine : .waiting)
            Text(item.name).fontWeight(.medium)
        }.column(150).accessibilityLabel("\(item.name), \(item.state)")
        Text(address).font(.code()).column(156)
        Text(verbatim: "\(item.server):\(item.port)").font(.code()).foregroundStyle(Ink.text2).column(150)
        if item.isOpen {
            Text(item.since.map { span((model.isDemo ? Demo.now : Date.now).timeIntervalSince($0)) } ?? "–").foregroundStyle(Ink.text3).column()
            Text(((item.sent ?? 0) + (item.received ?? 0)).size).foregroundStyle(Ink.text2).column(100, end: true)
        } else {
            let state = item.error ?? (item.keep == true && item.state == "closed" ? "Closed, opens after restart" : item.state.capitalized)
            Text(state).foregroundStyle(failed ? Ink.red : Ink.text3).column(end: true).help(state)
        }
        Button(active ? "Stop" : "Remove") {
            model.attempt {
                if active { try await model.client?.closeTunnel(item.id) }
                else { try await model.client?.forgetTunnel(item.id) }
            }
        }.buttonStyle(.quiet).column(84, end: true).accessibilityLabel("\(active ? "Stop" : "Remove") \(item.name)")
    }

    @ViewBuilder private func about(_ item: Feature.Tunnel) -> some View {
        let address = "127.0.0.1:\(item.localPort)", active = item.isOpen || item.state == "connecting"
        VStack(alignment: .leading, spacing: 4) {
            Text(item.name).font(.title)
            Text(item.isOpen ? "Whatever connects to \(address) on this Mac arrives at \(item.server)" : item.error ?? (item.state == "connecting" ? "Fleet tries to reach \(item.server)" : "It is closed")).foregroundStyle(item.state == "failed" ? Ink.red : Ink.text2).lineSpacing(2).fixedSize(horizontal: false, vertical: true)
            Flow {
                if active { CopyValue(text: address, label: "Copy the address", title: "Copy the address", style: .normal) }
                actions(item, address, copy: false)
            }
            .buttonStyle(.normal).padding(.top, 9)
        }
        Part(title: "The way") {
            Facts(rows: [("On this Mac", address, true), ("Through", item.server, false), ("Leads to", "\(item.host):\(item.port)", true)])
        }
        Part(title: "Use") {
            Facts(rows: [("Connections", item.connections.map { "\($0) now" } ?? "", false), ("Sent", item.sent?.size ?? "", false), ("Received", item.received?.size ?? "", false), ("Restart", item.keep == true ? "Opens again after it" : "Stays closed after it", false)])
        }
    }

    @ViewBuilder private func actions(_ item: Feature.Tunnel, _ address: String, copy: Bool = true) -> some View {
        if item.isOpen {
            if copy { Button("Copy address") { NSPasteboard.general.clearContents(); NSPasteboard.general.setString(address, forType: .string) } }
            if services[item.server]?.contains(where: { $0.port == item.port && $0.web == true }) == true,
               let url = URL(string: (item.port == 443 ? "https://" : "http://") + address) {
                Link("Open in browser", destination: url)
            }
        } else if item.state != "connecting" {
            Button("Open again") {
                model.attempt { _ = try await model.client?.openTunnel(item.name, to: item.host, item.port, on: item.server, localPort: item.localPort, keep: item.keep == true) }
            }
        }
    }

    private func load() async {
        for name in names where services[name] == nil {
            do {
                let items: [Feature.Listener]
                if model.isDemo { items = name == Demo.servers.first?.name ? DemoFeatures().listeners : [] }
                else if let client = model.client { items = try await client.listeners(on: name) }
                else { return }
                try Task.checkCancellation()
                services[name] = items
                errors[name] = nil
            } catch { if !Task.isCancelled { errors[name] = error.localizedDescription } }
        }
    }

}

private struct TunnelForm: View {
    @Environment(AppModel.self) private var model
    @Binding var server: String
    var services: [Feature.Listener]?
    var problem: String?
    var refresh: () -> Void
    var close: (() -> Void)?
    var opened: (String) -> Void
    @State private var port = ""
    @State private var local = ""
    @State private var name = ""
    @State private var keep = false
    @State private var manual = false
    @State private var busy = false

    private var service: Feature.Listener? { services?.first { String($0.port) == port } }
    private var suggested: String { service?.name ?? service?.program ?? "Port \(port)" }
    private var valid: Bool { (1...65535).contains(Int(port) ?? -1) && (local.isEmpty || (0...65535).contains(Int(local) ?? -1)) }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            VStack(alignment: .leading, spacing: 3) {
                Text("New tunnel").font(.title)
                Text("A port on this Mac that leads to something only the server can reach").foregroundStyle(Ink.text2)
            }
            ServerField(title: "Server", name: $server)
            if model.server(server)?.hasTunnels == false { Text("\(server) connects to Fleet by itself. A tunnel needs a server that Fleet can connect to").foregroundStyle(Ink.amber).fixedSize(horizontal: false, vertical: true) } else { listeners }
            Field(title: "Port on this Mac") { TextField("Automatic", text: $local).font(.code()).typed().accessibilityLabel("Port on this Mac") }
            if !valid && !port.isEmpty { Text("Choose a port from 1 to 65535").foregroundStyle(Ink.amber) }
            Toggle("Open again after a restart", isOn: $keep)
            HStack {
                Button("Open tunnel") { open() }.buttonStyle(model.primary).disabled(!valid || model.server(server)?.hasTunnels != true)
                if let close { Button("Cancel", action: close).buttonStyle(.quiet).keyboardShortcut(.cancelAction) }
            }
        }
        .disabled(busy)
        .onChange(of: services, initial: true) { _, items in
            if !manual, port.isEmpty, let first = items?.first { choose(first) }
        }
    }

    private var listeners: some View {
        Field(title: "Listening on \(server)") {
            if let problem { Text(problem).foregroundStyle(Ink.red) }
            else if let services {
                VStack(spacing: 0) {
                    ForEach(services) { listener in
                        let selected = !manual && String(listener.port) == port
                        Button { choose(listener) } label: {
                            HStack(spacing: 9) {
                                Text(verbatim: String(listener.port)).font(.code()).column(42)
                                Text(listener.name ?? listener.program ?? "Service").foregroundStyle(selected ? Ink.text : Ink.text2)
                                Spacer()
                            }
                            .padding(.horizontal, 9).frame(height: Metrics.compact)
                            .background(selected ? Ink.picked : .clear, in: RoundedRectangle(cornerRadius: Metrics.radius)).contentShape(Rectangle())
                        }.buttonStyle(.plain).accessibilityAddTraits(selected ? .isSelected : [])
                    }
                }
            } else { Text("Looking for services").foregroundStyle(Ink.text2) }
            if manual || services?.isEmpty == true || problem != nil {
                TextField("Port on the server", text: $port).font(.code()).typed()
            }
            DisclosureGroup("Options") {
                TextField("Name", text: $name, prompt: Text(suggested)).typed()
                Button("Use another port") { manual = true; port = ""; local = "" }.buttonStyle(.quiet)
                Button("Refresh services", action: refresh).buttonStyle(.quiet)
            }.font(.quiet)
        }
    }

    private func choose(_ listener: Feature.Listener) {
        manual = false
        port = String(listener.port)
        local = listener.port < 55536 ? String(listener.port + 10000) : ""
    }

    private func open() {
        guard let client = model.client, let remote = Int(port) else { model.say("Connect to Fleet to open a tunnel"); return }
        busy = true
        model.attempt {
            defer { busy = false }
            let tunnel = try await client.openTunnel(name.isEmpty ? suggested : name, to: "127.0.0.1", remote, on: server, localPort: Int(local) ?? 0, keep: keep)
            if tunnel.isOpen { model.say("Open on 127.0.0.1:\(tunnel.localPort)") }
            try await model.features.refresh(["tunnels"])
            opened(tunnel.id)
        }
    }
}

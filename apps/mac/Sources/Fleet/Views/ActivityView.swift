// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// The last hours of every server on one time line.
struct ActivityView: View {
    @Environment(AppModel.self) private var model
    /// The moment that is looked at, as a share of the time line.
    @State private var focus: Double?

    @State private var server = ""
    @State private var kind = ""
    @State private var selected: String?

    var body: some View {
        let history = model.history, events = told(history)
        WorkSplit {
            VStack(spacing: 0) {
                filters
                Rows(items: events, selection: $selected, width: 690, open: { item in
                    if let name = item.servers.first, item.servers.count == 1 { model.open(name) }
                }) {
                    Timeline(history: history, hours: model.hours, focus: $focus).padding(.horizontal, Metrics.edge)
                    legend
                    Columns {
                        Text("Time").column(148)
                        Text("Event").column()
                        Text("Kind").column(106)
                        Text("Server").column(170)
                    }
                    if events.isEmpty {
                        Beginning(title: "No events", text: "Nothing was recorded for this selection") {
                            Button("Show all") { focus = nil; server = ""; kind = "" }.buttonStyle(.normal)
                        }
                    }
                } cells: { item in row(item) }
            }
        } details: {
            if let item = events.first(where: { $0.id == selected }) ?? events.first { details(item) }
        }
    }

    private var filters: some View {
        let kinds = Set(model.history.events.map { $0.kind.rawValue }).union([kind]).subtracting([""]).sorted()
        let names = Set(model.history.rows.map(\.server) + model.history.events.compactMap(\.server)).union([server]).subtracting([""]).sorted()
        return ScrollView(.horizontal) {
            HStack(spacing: 10) {
                Switcher(options: [(1, "Hour"), (24, "Day"), (168, "Week"), (720, "Month")],
                         chosen: Binding(get: { model.hours }, set: { focus = nil; model.showHours($0) }))
                Picker("Kind", selection: $kind) {
                    Text("All kinds").tag("")
                    ForEach(kinds, id: \.self) { Text(Self.words($0)).tag($0) }
                }.labelsHidden().fixedSize()
                Picker("Server", selection: $server) {
                    Text("All servers").tag("")
                    ForEach(names, id: \.self) { Text($0).tag($0) }
                }.labelsHidden().fixedSize()
            }.padding(.horizontal, Metrics.edge)
        }.frame(height: 48 * Metrics.zoom)
    }

    private var legend: some View {
        HStack(spacing: 4) {
            Text("Idle")
            ForEach(Array(Ink.heat.enumerated()), id: \.offset) { Rectangle().fill($0.element).frame(width: 12, height: 10) }
            Text("Busy")
            Spacer()
            if let focus {
                let history = model.history
                let date = history.from.addingTimeInterval(focus * history.to.timeIntervalSince(history.from))
                Text("Near \(date.formatted(.dateTime.day().month().hour().minute()))")
                Button("All times") { self.focus = nil }.buttonStyle(.quiet)
            }
        }.font(.quiet).foregroundStyle(Ink.text3).padding(.horizontal, Metrics.edge).frame(height: Metrics.row)
    }

    @ViewBuilder private func row(_ item: Told) -> some View {
        let event = item.event
        Text(event.at.formatted(.dateTime.day().month().hour().minute())).foregroundStyle(Ink.text3).column(148)
        Sign(kind: event.kind == .offline ? .failed : event.kind == .alert ? .warning : .fine).padding(.trailing, 9)
        Text("\(Text(event.title).fontWeight(.medium)) \(Text(event.detail.replacing("\n", with: " ")).foregroundStyle(Ink.text2))").column()
        Text(Self.words(event.kind.rawValue)).foregroundStyle(Ink.text2).column(106)
        Text(item.servers.joined(separator: ", ")).foregroundStyle(Ink.text2).column(170)
    }

    @ViewBuilder private func details(_ item: Told) -> some View {
        let event = item.event
        Text(event.title).font(.title)
        Text(event.at.formatted(date: .abbreviated, time: .standard)).foregroundStyle(Ink.text3).padding(.bottom, 12)
        if !event.detail.isEmpty {
            Part(title: event.kind == .exec ? "What ran" : "What happened") { Text(verbatim: event.detail).font(event.kind == .exec ? .code() : .reading).textSelection(.enabled).fixedSize(horizontal: false, vertical: true) }
        }
        if !item.servers.isEmpty {
            Part(title: item.servers.count == 1 ? "Server" : "Servers") {
                ForEach(item.servers, id: \.self) { name in
                    Button { model.open(name) } label: { Fact(name: name, value: model.server(name)?.group ?? "").contentShape(Rectangle()) }.buttonStyle(.plain)
                    if event.kind == .offline { Button("Reconnect") { model.reconnect(name) }.buttonStyle(.normal).padding(.top, 6) }
                }
            }
        }
    }

    private static func words(_ kind: String) -> String {
        switch kind {
        case "exec": "Command"
        case "offline": "Lost"
        case "online": "Back"
        case "reboot": "Restart"
        case "config": "Setting"
        default: kind.capitalized
        }
    }

    /// An event with all the servers it touched.
    private struct Told: Identifiable { var id: String { event.id }; var event: ActivityEvent; var servers: [String] }

    /// The events in the window, each once.
    private func told(_ history: History) -> [Told] {
        var out: [Told] = [], known: [String: Int] = [:]
        for event in history.events.sorted(by: { $0.at > $1.at }) {
            if !kind.isEmpty && event.kind.rawValue != kind { continue }
            if !server.isEmpty && event.server != server { continue }
            if let focus, abs(history.position(of: event.at) - focus) >= 0.03 { continue }
            let key = "\(event.kind.rawValue)/\(event.at.timeIntervalSince1970)\(event.title)\(event.detail)", servers = event.server.map { [$0] } ?? []
            if let i = known[key] { if let server = event.server, !out[i].servers.contains(server) { out[i].servers.append(server) } } else { known[key] = out.count; out.append(Told(event: event, servers: servers)) }
        }
        return out
    }

}

private struct Timeline: View {
    private static var label: CGFloat { 128 * Metrics.zoom }
    private static var row: CGFloat { 18 * Metrics.zoom }
    private static let gap: CGFloat = 4, edge: CGFloat = 10, axis: CGFloat = 30
    var history: History
    var hours: Int
    @Binding var focus: Double?

    /// Round times along the top, as many as fit.
    private var marks: [(Date, String)] {
        let calendar = Calendar.current
        let unit: Calendar.Component = hours <= 1 ? .minute : hours <= 24 ? .hour : .day
        let every = hours <= 1 ? 10 : hours <= 24 ? 3 : hours <= 168 ? 1 : 4
        var out: [(Date, String)] = []
        var date = calendar.dateInterval(of: unit, for: history.from)?.end ?? history.from
        let end = history.to.addingTimeInterval(-history.to.timeIntervalSince(history.from) * 0.05)
        while date < end {
            let number = unit == .day ? calendar.dateComponents([.day], from: .distantPast, to: date).day ?? 0 : calendar.component(unit, from: date)
            if number % every == 0 {
                out.append((date, unit == .day ? date.formatted(.dateTime.day().month(.abbreviated)) : date.formatted(unit == .hour ? .dateTime.hour() : .dateTime.hour().minute())))
            }
            date = calendar.date(byAdding: unit, value: 1, to: date) ?? end
        }
        return out
    }

    var body: some View {
        let height = Self.axis + CGFloat(history.rows.count) * (Self.row + Self.gap) + 6
        GeometryReader { proxy in
            let width = proxy.size.width - Self.label - Self.edge
            Canvas { context, _ in draw(in: &context, width: width) }
                .contentShape(Rectangle())
                .gesture(DragGesture(minimumDistance: 0).onChanged { value in
                    focus = min(1, max(0, Double((value.location.x - Self.label) / width)))
                })
        }
        .frame(height: height)
        .focusable()
        .onKeyPress(.leftArrow) { adjust(-1); return .handled }
        .onKeyPress(.rightArrow) { adjust(1); return .handled }
        .onKeyPress(.escape) { focus = nil; return .handled }
        .accessibilityElement()
        .accessibilityLabel("Load of \(history.rows.count) servers over the time shown, with \(history.events.count) events")
        .accessibilityAdjustableAction { direction in adjust(direction == .increment ? 1 : -1) }
    }

    private func adjust(_ direction: Double) {
        focus = min(1, max(0, (focus ?? 1) + direction / Double(max(1, history.steps))))
    }

    private func draw(in context: inout GraphicsContext, width: CGFloat) {
        let steps = max(1, history.steps), step = width / CGFloat(steps)
        for (date, text) in marks {
            context.draw(Text(text).font(.label).foregroundStyle(Ink.text3), at: CGPoint(x: Self.label + width * history.position(of: date), y: 2), anchor: .topLeading)
        }
        context.draw(Text("now").font(.label).foregroundStyle(Ink.text), at: CGPoint(x: Self.label + width, y: 2), anchor: .topTrailing)
        for (index, row) in history.rows.enumerated() {
            let y = Self.axis + CGFloat(index) * (Self.row + Self.gap)
            let silent = row.load.last.flatMap(\.self) == nil
            context.draw(Text(row.server).font(.quiet).foregroundStyle(silent ? Ink.text3 : Ink.text), at: CGPoint(x: 0, y: y + Self.row / 2), anchor: .leading)
            for (i, value) in row.load.enumerated() {
                guard let value else { continue }
                let rect = CGRect(x: Self.label + CGFloat(i) * step, y: y, width: step - min(5, step * 0.22), height: Self.row)
                context.fill(Path(roundedRect: rect, cornerRadius: 1, style: .continuous), with: .color(Ink.heat[max(0, min(4, Int(value * 5)))]))
            }
            if silent, let last = row.load.lastIndex(where: { $0 != nil }) {
                let from = Self.label + CGFloat(last + 1) * step
                context.stroke(Path { $0.move(to: CGPoint(x: from, y: y + Self.row / 2)); $0.addLine(to: CGPoint(x: Self.label + width, y: y + Self.row / 2)) }, with: .color(Ink.text3), style: StrokeStyle(lineWidth: 2, lineCap: .round, dash: [1, 6]))
            }
        }
        guard let focus else { return }
        let frame = step * 2 + 6, left = min(Self.label + width * focus - step - 4, Self.label + width + Self.edge - frame - 1)
        let window = CGRect(x: left, y: Self.axis - 6, width: frame, height: CGFloat(history.rows.count) * (Self.row + Self.gap) + 7)
        context.stroke(Path(roundedRect: window, cornerRadius: 1, style: .continuous), with: .color(Ink.text.opacity(0.85)), lineWidth: 1)
    }
}

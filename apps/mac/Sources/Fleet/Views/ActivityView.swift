// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// The last hours of every server on one time line.
struct ActivityView: View {
    @Environment(AppModel.self) private var model
    /// The moment that is looked at, as a share of the time line.
    @State private var focus: Double?

    /// Where to look first: at the last trouble, else at now.
    private func start(_ history: History) -> Double {
        history.events.last { $0.kind == .offline || $0.kind == .alert }.map { history.position(of: $0.at) } ?? 1
    }

    var body: some View {
        let history = model.history, focus = focus ?? start(history)
        Page {
            PageHeader(title: history.story.title, subtitle: history.story.more) {
                Picker("Time shown", selection: Binding(get: { model.hours }, set: { self.focus = nil; model.showHours($0) })) {
                    Text("1 hour").tag(1); Text("24 hours").tag(24); Text("7 days").tag(168); Text("30 days").tag(720)
                }
                .pickerStyle(.segmented).labelsHidden().controlSize(.large).fixedSize()
            }
            Stage {
                VStack(alignment: .leading, spacing: 16) {
                    Timeline(history: history, hours: model.hours, focus: Binding(get: { focus }, set: { self.focus = $0 }))
                    legend
                }
                .padding(26)
            }
            detail(history, focus)
        }
    }

    private var legend: some View {
        HStack(spacing: 22) {
            HStack(spacing: 8) {
                Text("Idle")
                HStack(spacing: 2) { ForEach(Array(Glow.heat.enumerated()), id: \.offset) { RoundedRectangle(cornerRadius: 2.5).fill($0.element).frame(width: 14, height: 14) } }
                Text("Busy")
            }
            Label("Deploy", systemImage: "diamond.fill")
            Label("Playbook", systemImage: "square.fill")
            Label { Text("Alert") } icon: { Image(systemName: "triangle.fill").foregroundStyle(Glow.red) }
        }
        .font(.system(size: 12.5)).foregroundStyle(Glow.text3).padding(.leading, Timeline.label)
    }

    /// An event with all the servers it touched.
    private struct Told: Identifiable { var id: String { event.id }; var event: ActivityEvent; var servers: [String] }

    /// The events in the window, each once.
    private func told(_ history: History, _ focus: Double) -> [Told] {
        var out: [Told] = [], known: [String: Int] = [:]
        for event in history.events where abs(history.position(of: event.at) - focus) < 0.03 {
            let key = "\(event.at.timeIntervalSince1970)\(event.title)\(event.detail)", servers = event.server.map { [$0] } ?? []
            if let i = known[key] { out[i].servers += servers } else { known[key] = out.count; out.append(Told(event: event, servers: servers)) }
        }
        return out
    }

    private func detail(_ history: History, _ focus: Double) -> some View {
        let events = told(history, focus), span = history.to.timeIntervalSince(history.from)
        let from = history.from.addingTimeInterval(span * max(0, focus - 0.03)), to = history.from.addingTimeInterval(span * min(1, focus + 0.03))
        let style: Date.FormatStyle = model.hours > 24 ? .dateTime.day().month(.abbreviated).hour().minute() : .dateTime.hour().minute()
        return HStack(alignment: .top, spacing: 28) {
            VStack(alignment: .leading, spacing: 14) {
                Text("Between \(from.formatted(style)) and \(to.formatted(style))").font(.heading)
                if events.isEmpty { Text("Nothing was recorded. Drag the frame on the time line to look elsewhere.").font(.reading).foregroundStyle(Ink.text2) }
                VStack(alignment: .leading, spacing: 10) {
                    ForEach(events.suffix(40)) { told in
                        let event = told.event
                        HStack(alignment: .firstTextBaseline, spacing: 14) {
                            Text(event.at.formatted(style)).font(.unit(12.5)).foregroundStyle(Ink.text3).frame(minWidth: 58, alignment: .leading)
                            Text("\(Text(event.title).fontWeight(.semibold).foregroundStyle(event.kind == .offline || event.kind == .alert ? Ink.red : Ink.text)) \(event.kind == .exec && !model.isDemo ? "" : event.detail)").font(.reading).textSelection(.enabled).lineLimit(1).truncationMode(.middle).help(event.kind == .exec ? "" : event.detail)
                            if event.kind == .exec, !event.detail.isEmpty, !model.isDemo { More(text: event.detail) }
                            if !model.isDemo {
                                ForEach(told.servers.prefix(4).filter { !event.title.contains($0) }, id: \.self) { server in
                                    Button(server) { model.open(server) }.buttonStyle(.plain).font(.unit(12.5, .medium)).foregroundStyle(Ink.accent)
                                }
                                if told.servers.count > 4 { Text("and \(told.servers.count - 4) more").font(.system(size: 12.5)).foregroundStyle(Ink.text3).help(told.servers.joined(separator: ", ")) }
                            }
                        }
                    }
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            if let quiet = events.last(where: { $0.event.kind == .offline })?.event.server {
                VStack(spacing: 8) {
                    Button { model.reconnect(quiet) } label: { Text("Try to reconnect").frame(maxWidth: .infinity) }.buttonStyle(.glassProminent)
                    Button { model.open(quiet) } label: { Text("Open \(quiet)").frame(maxWidth: .infinity) }.buttonStyle(.glass)
                }
                .controlSize(.large).frame(width: 190)
            }
        }
        .panel(padding: 22)
    }
}

/// The technical side of an event, for those who ask for it.
private struct More: View {
    var text: String
    @State private var open = false
    var body: some View {
        Button { open = true } label: { Image(systemName: "info.circle").font(.system(size: 12.5)) }.buttonStyle(.plain).foregroundStyle(Ink.text3).help("What exactly")
            .popover(isPresented: $open) { Text(text).font(.code(12)).textSelection(.enabled).padding(16).frame(maxWidth: 460) }
    }
}

/// One row of steps per server; the darker the calmer.
struct Timeline: View {
    static let label: CGFloat = 104
    /// edge is room for a sign that sits exactly at now.
    private static let row: CGFloat = 30, gap: CGFloat = 5, axis: CGFloat = 26, edge: CGFloat = 10
    var history: History
    var hours: Int
    @Binding var focus: Double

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
        let height = Self.axis + CGFloat(history.rows.count) * (Self.row + Self.gap) + 4
        GeometryReader { proxy in
            let width = proxy.size.width - Self.label - Self.edge
            Canvas { context, _ in draw(in: &context, width: width) }
                .contentShape(Rectangle())
                .gesture(DragGesture(minimumDistance: 0).onChanged { value in
                    focus = min(1, max(0, Double((value.location.x - Self.label) / width)))
                })
        }
        .frame(height: height)
        .accessibilityElement()
        .accessibilityLabel("Load of \(history.rows.count) servers over the time shown, with \(history.events.count) events")
    }

    private func draw(in context: inout GraphicsContext, width: CGFloat) {
        let steps = max(1, history.steps), step = width / CGFloat(steps)
        for (date, text) in marks {
            context.draw(Text(text).font(.unit(11.5)).foregroundStyle(Glow.text3), at: CGPoint(x: Self.label + width * history.position(of: date), y: 6), anchor: .topLeading)
        }
        context.draw(Text("now").font(.unit(11.5)).foregroundStyle(Glow.text), at: CGPoint(x: Self.label + width, y: 6), anchor: .topTrailing)
        for (index, row) in history.rows.enumerated() {
            let y = Self.axis + CGFloat(index) * (Self.row + Self.gap)
            let silent = row.load.last.flatMap(\.self) == nil
            context.draw(Text(row.server).font(.unit(13, .medium)).foregroundStyle(silent ? Glow.red : Glow.text), at: CGPoint(x: 0, y: y + Self.row / 2), anchor: .leading)
            for (i, value) in row.load.enumerated() {
                guard let value else { continue }
                let rect = CGRect(x: Self.label + CGFloat(i) * step, y: y, width: step - 2.5, height: Self.row)
                context.fill(Path(roundedRect: rect, cornerRadius: 3), with: .color(Glow.heat[min(4, Int(value * 5))]))
            }
            if silent, let last = row.load.lastIndex(where: { $0 != nil }) {
                let from = Self.label + CGFloat(last + 1) * step
                context.stroke(Path { $0.move(to: CGPoint(x: from, y: y + Self.row / 2)); $0.addLine(to: CGPoint(x: Self.label + width, y: y + Self.row / 2)) }, with: .color(Glow.red), style: StrokeStyle(lineWidth: 1.6, dash: [2, 5]))
            }
        }
        for event in history.events {
            guard let server = event.server, let index = history.rows.firstIndex(where: { $0.server == server }) else { continue }
            let symbol: String, color: Color
            switch event.kind {
            case .deploy: (symbol, color) = ("diamond.fill", Glow.text)
            case .playbook: (symbol, color) = ("square.fill", Glow.text)
            case .alert, .offline: (symbol, color) = ("triangle.fill", Glow.red)
            default: continue
            }
            let center = CGPoint(x: Self.label + width * history.position(of: event.at), y: Self.axis + CGFloat(index) * (Self.row + Self.gap) + Self.row / 2)
            context.draw(Text(Image(systemName: symbol)).font(.system(size: 17)).foregroundStyle(Color(hex: 0x1A1B18)), at: center)
            context.draw(Text(Image(systemName: symbol)).font(.system(size: 11.5)).foregroundStyle(color), at: center)
        }
        let frame = step * 2 + 6, left = min(Self.label + width * focus - step - 4, Self.label + width + Self.edge - frame - 1)
        let window = CGRect(x: left, y: Self.axis - 6, width: frame, height: CGFloat(history.rows.count) * (Self.row + Self.gap) + 7)
        context.stroke(Path(roundedRect: window, cornerRadius: 8), with: .color(Glow.text), lineWidth: 1.6)
    }
}

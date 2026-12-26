// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// The last day of every server on one time line.
struct ActivityView: View {
    @Environment(AppModel.self) private var model
    @State private var hours = 24
    /// The hour that is looked at, as a share of the time line.
    @State private var focus = 0.875

    var body: some View {
        let history = model.history
        Page {
            PageHeader(title: "backup-01 went quiet at 11:52", subtitle: "It had just been restarted by a playbook. The other servers carried on.") {
                Picker("Time shown", selection: $hours) {
                    Text("1 hour").tag(1); Text("24 hours").tag(24); Text("7 days").tag(168); Text("30 days").tag(720)
                }
                .pickerStyle(.segmented).labelsHidden().controlSize(.large).fixedSize()
            }
            Stage {
                VStack(alignment: .leading, spacing: 16) {
                    Timeline(history: history, focus: $focus)
                    legend
                }
                .padding(26)
            }
            detail(history)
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

    /// The events in the window, each once, however many servers it touched.
    private func told(_ history: History) -> [ActivityEvent] {
        var seen: Set<String> = []
        return history.events.filter { abs(history.position(of: $0.at) - focus) < 0.03 && seen.insert("\($0.at)\($0.title)\($0.detail)").inserted }
    }

    private func detail(_ history: History) -> some View {
        HStack(alignment: .top, spacing: 16) {
            VStack(alignment: .leading, spacing: 14) {
                Text("Between 11:30 and 12:30").font(.heading)
                VStack(alignment: .leading, spacing: 10) {
                    ForEach(told(history)) { event in
                        HStack(alignment: .firstTextBaseline, spacing: 14) {
                            Text(event.at, format: .dateTime.hour(.twoDigits(amPM: .omitted)).minute()).font(.unit(12.5)).foregroundStyle(Ink.text3)
                            Text("\(Text(event.title).fontWeight(.semibold).foregroundStyle(event.kind == .offline ? Ink.red : Ink.text)) \(event.detail)").font(.reading)
                        }
                    }
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            VStack(alignment: .leading, spacing: 14) {
                Text("The last lines from backup-01").font(.heading)
                Text(Demo.lastLines).font(.unit(12.5)).lineSpacing(6).textSelection(.enabled)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            VStack(spacing: 8) {
                Button { } label: { Text("Try to reconnect").frame(maxWidth: .infinity) }.buttonStyle(.glassProminent)
                Button { model.page = .playbooks } label: { Text("Open the playbook").frame(maxWidth: .infinity) }.buttonStyle(.glass)
            }
            .controlSize(.large).frame(width: 190)
        }
        .panel(padding: 22)
    }
}

/// One row of steps per server; the darker the calmer.
struct Timeline: View {
    static let label: CGFloat = 104
    private static let row: CGFloat = 30, gap: CGFloat = 5, axis: CGFloat = 26
    var history: History
    @Binding var focus: Double

    var body: some View {
        let height = Self.axis + CGFloat(history.rows.count) * (Self.row + Self.gap) + 4
        GeometryReader { proxy in
            let width = proxy.size.width - Self.label
            Canvas { context, _ in draw(in: &context, width: width) }
                .contentShape(Rectangle())
                .gesture(DragGesture(minimumDistance: 0).onChanged { value in
                    focus = min(1, max(0, Double((value.location.x - Self.label) / width)))
                })
        }
        .frame(height: height)
        .accessibilityElement()
        .accessibilityLabel("Load of \(history.rows.count) servers in the last 24 hours, with \(history.events.count) events")
    }

    private func draw(in context: inout GraphicsContext, width: CGFloat) {
        let steps = max(1, history.steps), step = width / CGFloat(steps)
        let calendar = Calendar.current
        var hour = calendar.dateInterval(of: .hour, for: history.from)?.end ?? history.from
        while hour < history.to.addingTimeInterval(-3600) {
            if calendar.component(.hour, from: hour) % 3 == 0 {
                let x = Self.label + width * history.position(of: hour)
                context.draw(Text(hour, format: .dateTime.hour(.twoDigits(amPM: .omitted)).minute()).font(.unit(11.5)).foregroundStyle(Glow.text3), at: CGPoint(x: x, y: 6), anchor: .topLeading)
            }
            hour += 3600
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
        let window = CGRect(x: Self.label + width * focus - step - 4, y: Self.axis - 6, width: step * 2 + 6, height: CGFloat(history.rows.count) * (Self.row + Self.gap) + 7)
        context.stroke(Path(roundedRect: window, cornerRadius: 8), with: .color(Glow.text), lineWidth: 1.6)
    }
}

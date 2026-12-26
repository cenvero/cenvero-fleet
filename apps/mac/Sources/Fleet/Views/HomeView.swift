// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// The first page: how many servers there are and how they are, what needs a
/// person, and the servers one looks at most.
struct HomeView: View {
    @Environment(AppModel.self) private var model
    @State private var width: CGFloat = 1000

    var body: some View {
        let insights = model.visibleInsights
        Page(spacing: 34) {
            hero.onGeometryChange(for: CGFloat.self) { $0.size.width } action: { width = $0 }
            if model.servers.isEmpty { empty }
            if !insights.isEmpty || !model.generalInsights.isEmpty {
                VStack(alignment: .leading, spacing: 0) {
                    SectionTitle("Needs attention")
                    VStack(spacing: 16) {
                        LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: 18), count: width > 760 && insights.count > 1 ? 2 : 1), spacing: 18) {
                            ForEach(insights.prefix(4)) { NeedCard(insight: $0) }
                        }
                        ForEach(model.generalInsights) { GeneralInsight(insight: $0) }
                    }
                }
            }
            if !model.servers.isEmpty { favorites }
        }
    }

    private var favorites: some View {
        let chosen = model.servers.filter { model.starred.contains($0.name) }
        let columns = max(1, Int((width + 16) / (244 + 16))), shown = chosen.isEmpty ? Array(model.servers.prefix(columns * 2)) : chosen
        return VStack(alignment: .leading, spacing: 0) {
            SectionTitle(text: chosen.isEmpty ? "Servers" : "Favorites") {
                if shown.count < model.servers.count { Button("All \(model.servers.count)") { model.show(.servers) }.buttonStyle(.leads) }
            }
            LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: 16), count: columns), spacing: 16) { ForEach(shown) { ServerCard(server: $0) } }
        }
    }

    private var hero: some View {
        let counts = model.counts
        return HStack(alignment: .top, spacing: 0) {
            VStack(alignment: .leading, spacing: 0) {
                Text(model.servers.count == 1 ? "1 server" : "\(model.servers.count) servers").font(.system(size: 54, weight: .bold)).tracking(-2.2).contentTransition(.numericText()).accessibilityAddTraits(.isHeader)
                HStack(spacing: 18) {
                    ForEach(counts, id: \.words) { part in
                        HStack(spacing: 8) { Light(health: part.health, size: 8); Text("\(part.count) \(part.words)").font(.system(size: 15, weight: .medium)).foregroundStyle(Ink.text2).contentTransition(.numericText()) }
                    }
                }
                .padding(.top, 4)
                HStack(spacing: 10) {
                    Button { model.show(.servers) } label: { Label("View servers", systemImage: "server.rack") }.buttonStyle(.soft)
                    if model.jobs.offer("check-updates") != nil { Button { model.show(.updates) } label: { Label("Look for updates", systemImage: "arrow.down.circle") }.buttonStyle(.bare) }
                }
                .padding(.top, 24)
            }
            .fixedSize()
            Spacer(minLength: 0)
        }
        .frame(height: 176, alignment: .top)
        .background(alignment: .topTrailing) { if width > 820 { Sculpture().frame(width: 560, height: 236).offset(x: 14, y: -34) } }
    }

    private var empty: some View {
        VStack(alignment: .leading, spacing: 22) {
            Text("Give Fleet the address of a server you can sign in to. It installs a small agent there, and from then on you can see and use the server from here.")
                .font(.system(size: 15)).foregroundStyle(Ink.text2).lineSpacing(4).frame(maxWidth: 480, alignment: .leading)
            Button { model.addingServer = true } label: { Label("Add a server", systemImage: "plus") }.buttonStyle(.main)
        }
    }
}

/// Three machines on the lines between them. An ornament; it says nothing about
/// the real servers.
struct Sculpture: View {
    @Environment(\.colorScheme) private var scheme
    private static let wires: [(Path, Tone)] = [
        (Path(svg: "M20 226 190 144Q210 134 241 146L348 188Q366 195 394 180L609 66"), .blue), (Path(svg: "M109 0 255 54Q282 64 302 54L419 -5"), .purple),
        (Path(svg: "M102 104 226 43Q247 32 274 42L494 125Q528 139 547 130L610 98"), .purple), (Path(svg: "M298 118 396 154Q417 162 441 149L550 92"), .orange),
        (Path(svg: "M110 128 235 178Q254 186 241 193L153 240"), .blue), (Path(svg: "M490 150 400 199Q386 207 407 215L504 250"), .orange)]

    var body: some View {
        let dark = scheme == .dark
        ZStack(alignment: .topLeading) {
            glow(.orange, .init(x: 0.54, y: 0.60), dark ? 0.32 : 0.24); glow(.blue, .init(x: 0.30, y: 0.64), dark ? 0.30 : 0.24); glow(.purple, .init(x: 0.77, y: 0.42), dark ? 0.30 : 0.24)
            Canvas { context, _ in
                for (path, tone) in Self.wires {
                    context.drawLayer { $0.addFilter(.blur(radius: 5)); $0.stroke(path, with: .color(tone.glow.opacity(0.74)), lineWidth: 6) }
                    context.stroke(path, with: .color(tone.glow), lineWidth: 2.4)
                    context.stroke(path, with: .color(.white.opacity(0.58)), lineWidth: 1)
                }
            }
            Machine(tone: .purple, width: 135, glows: true).offset(x: 390, y: 47)
            Machine(tone: .blue, width: 145, glows: true).offset(x: 88, y: 60)
            Machine(tone: .orange, width: 191, trays: 3, glows: true).offset(x: 213, y: 18)
        }
        .frame(width: 600, height: 240)
        .mask { EllipticalGradient(stops: [.init(color: .black, location: 0), .init(color: .black, location: 0.62), .init(color: .clear, location: 1)], center: .init(x: 0.52, y: 0.49), startRadiusFraction: 0, endRadiusFraction: 0.51) }
        .scaleEffect(0.95).allowsHitTesting(false).accessibilityHidden(true)
    }

    private func glow(_ tone: Tone, _ center: UnitPoint, _ strength: Double) -> some View {
        EllipticalGradient(colors: [tone.glow.opacity(strength), tone.glow.opacity(0)], center: center, startRadiusFraction: 0, endRadiusFraction: 0.34)
    }
}

/// Something that needs a person: on which server, what it is, what helps.
private struct NeedCard: View {
    @Environment(AppModel.self) private var model
    var insight: Insight

    private var lost: Bool { insight.kind == .offline }
    private var tint: Color { lost || insight.kind == .serviceFailed ? Ink.red : Ink.amber }
    private var symbol: String {
        switch insight.kind {
        case .diskFull: "internaldrive"
        case .offline: "wifi.slash"
        case .memory: "memorychip"
        case .serviceFailed: "gearshape.2"
        default: "bell"
        }
    }
    /// Without the name, which stands above it.
    private var title: String {
        guard insight.title.hasPrefix(insight.server + " ") else { return insight.title }
        let rest = insight.title.dropFirst(insight.server.count + 1)
        return rest.prefix(1).uppercased() + rest.dropFirst()
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(alignment: .top, spacing: 14) {
                Medal(symbol: symbol, tint: tint)
                VStack(alignment: .leading, spacing: 2) {
                    Text(insight.server).font(.system(size: 14, weight: .semibold)).foregroundStyle(tint)
                    Text(title).font(.system(size: 19, weight: .semibold)).tracking(-0.4).lineLimit(2).fixedSize(horizontal: false, vertical: true)
                }
                Spacer(minLength: 0)
            }
            Text(insight.detail).font(.system(size: 14)).foregroundStyle(Ink.text2).lineLimit(2).frame(minHeight: 36, alignment: .topLeading).help(insight.detail).padding(.top, 11)
            Spacer(minLength: 12)
            HStack(spacing: 6) {
                ForEach(Array(insight.actions.prefix(2).enumerated()), id: \.element) { index, action in
                    Button(action.title) { model.act(insight, action) }.buttonStyle(.pill(index == 0 ? .soft : .bare, 34))
                }
            }
        }
        .frame(maxWidth: .infinity, minHeight: 136, alignment: .topLeading)
        .overlay(alignment: .bottomTrailing) { if insight.series.compactMap(\.self).count > 1 { Curve(series: insight.series, tint: tint, limit: insight.kind == .diskFull, ends: true).frame(width: 150, height: 52) } }
        .panel(padding: 22, tint: tint)
        .contentShape(RoundedRectangle(cornerRadius: Metrics.tile, style: .continuous)).onTapGesture { model.open(insight.server) }
        .contextMenu { ServerActions(names: model.about(insight.server)) }
        .accessibilityElement(children: .contain).accessibilityAction(named: "Open \(insight.server)") { model.open(insight.server) }
    }
}

/// Something about the fleet itself, such as an update or a request.
private struct GeneralInsight: View {
    @Environment(AppModel.self) private var model
    var insight: Insight

    var body: some View {
        HStack(spacing: 15) {
            Medal(symbol: insight.kind == .update ? "arrow.down.circle" : insight.kind == .approval ? "checkmark.circle" : "info.circle", tint: Ink.accent, size: 42)
            VStack(alignment: .leading, spacing: 3) {
                Text(insight.title).font(.system(size: 16, weight: .semibold))
                if !insight.detail.isEmpty { Text(insight.detail).font(.reading).foregroundStyle(Ink.text2) }
            }
            Spacer()
            ForEach(insight.actions, id: \.self) { action in Button(action.title) { model.act(insight, action) }.buttonStyle(.soft) }
        }
        .panel(padding: 16)
    }
}

/// How a reading went, from edge to edge of what it lies in.
struct Curve: View {
    var series: [Double?]
    var tint: Color
    /// Shows it against the upper end, where it would be full.
    var limit = false
    /// Marks the last reading.
    var ends = false

    var body: some View {
        Canvas { context, size in
            guard series.count > 1 else { return }
            let known = series.compactMap(\.self)
            let low = limit ? max(0, (known.min() ?? 0) - 0.05) : 0, high = limit ? min(1, (known.max() ?? 1) + 0.04) : max(0.4, (known.max() ?? 1) * 1.1)
            let step = size.width / CGFloat(series.count - 1)
            var points: [CGPoint] = []
            for (i, value) in series.enumerated() { if let value { points.append(CGPoint(x: CGFloat(i) * step, y: size.height - 6 - CGFloat((value - low) / max(0.01, high - low)) * (size.height - 12))) } else { break } }
            guard points.count > 1, let last = points.last else { return }
            let line = Path { path in
                path.move(to: points[0])
                for (a, b) in zip(points, points.dropFirst()) {
                    let middle = (a.x + b.x) / 2
                    path.addCurve(to: b, control1: CGPoint(x: middle, y: a.y), control2: CGPoint(x: middle, y: b.y))
                }
            }
            var area = line
            area.addLine(to: CGPoint(x: last.x, y: size.height)); area.addLine(to: CGPoint(x: 0, y: size.height)); area.closeSubpath()
            context.fill(area, with: .linearGradient(Gradient(colors: [tint.opacity(0.26), tint.opacity(0)]), startPoint: .zero, endPoint: CGPoint(x: 0, y: size.height)))
            context.stroke(line, with: .color(tint), style: StrokeStyle(lineWidth: 2, lineCap: .round, lineJoin: .round))
            // Where nothing came in any more, there is no line.
            if ends || points.count < series.count { context.fill(Path(ellipseIn: CGRect(x: min(last.x, size.width - 4) - 4, y: last.y - 4, width: 8, height: 8)), with: .color(tint)) }
        }
        .accessibilityHidden(true)
    }
}

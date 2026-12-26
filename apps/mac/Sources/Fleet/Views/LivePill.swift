// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Something that goes on right now or waits for a person.
struct Happening: Identifiable {
    var id: String
    var symbol: String
    var tint: Color
    var title: String
    var detail = ""
    /// From 0 to 1, if it is known.
    var progress: Double?
    /// The one thing to do about it.
    var button: String?
    var action: @MainActor () -> Void
}

extension AppModel {
    /// What goes on, first what waits for a person.
    var happening: [Happening] {
        var all = books.asking.map { run in
            Happening(id: "ask " + run.id, symbol: "bolt.fill", tint: Ink.accent, title: run.question?.text ?? "\(run.title ?? run.name) waits for you", detail: run.title ?? run.name, button: "Look") { [self] in
                remembered = .fleet
                show(.automation)
                books.open(run: run.id, in: self)
            }
        }
        all += approvals.filter { $0.status == "pending" }.prefix(3).map { approval in
            Happening(id: "approval \(approval.id)", symbol: "checkmark.circle.fill", tint: Ink.accent, title: "Somebody asks for your approval", detail: approval.server, button: "Look") { [self] in show(.approvals) }
        }
        all += jobs.active.map { run in
            let place = run.total == 1 ? run.results?.first?.server ?? "one server" : "\(run.total) servers"
            return Happening(id: run.id, symbol: "gearshape.fill", tint: Ink.blue, title: "\(run.words) on \(place)", progress: run.total > 1 ? run.progress : nil) { [self] in jobs.listOpen = true }
        }
        return all
    }
}

/// In the middle of the toolbar: what goes on, in one line, and a click away
/// everything that does. With nothing going on it is not there.
struct LivePill: View {
    @Environment(AppModel.self) private var model
    @State private var hovering = false

    var body: some View {
        let all = model.happening, jobs = model.jobs
        Group {
            if let first = all.first {
                HStack(spacing: 10) {
                    Button { jobs.listOpen.toggle() } label: {
                        HStack(spacing: 10) {
                            LiveSign(item: first)
                            Text(first.title).font(.system(size: 13, weight: .medium)).lineLimit(1).truncationMode(.tail).contentTransition(.opacity)
                            if all.count > 1 { Text("+\(all.count - 1)").font(.unit(12, .semibold)).foregroundStyle(.white.opacity(0.62)).contentTransition(.numericText()) }
                        }
                        .frame(maxWidth: 380, alignment: .leading).fixedSize(horizontal: true, vertical: false).contentShape(Rectangle())
                    }
                    .buttonStyle(.plain).accessibilityHint("Shows everything that goes on")
                    if let button = first.button {
                        Button(button, action: first.action).buttonStyle(.plain).font(.system(size: 12.5, weight: .semibold)).foregroundStyle(Ink.onAccent)
                            .padding(.horizontal, 12).frame(height: 24).background(Ink.main, in: Capsule())
                    }
                }
                .foregroundStyle(.white).padding(.leading, 13).padding(.trailing, first.button == nil ? 16 : 6).frame(height: 36)
                .background(Color(hex: hovering ? 0x14161D : 0x05060A), in: Capsule())
                .overlay { Capsule().strokeBorder(.white.opacity(0.13)) }
                .onHover { hovering = $0 }
            }
        }
        .animation(.snappy(duration: 0.28), value: all.map(\.id))
    }
}

private struct LiveSign: View {
    var item: Happening
    var body: some View {
        if let progress = item.progress {
            ZStack {
                Circle().stroke(.white.opacity(0.22), lineWidth: 2.5)
                Circle().trim(from: 0, to: max(0.04, progress)).stroke(Color(hex: 0x70BAFF), style: StrokeStyle(lineWidth: 2.5, lineCap: .round)).rotationEffect(.degrees(-90))
            }
            .frame(width: 15, height: 15).animation(.smooth, value: progress).accessibilityLabel("\(progress.percent) done")
        } else if item.button == nil {
            ProgressView().controlSize(.mini).environment(\.colorScheme, .dark)
        } else {
            Circle().fill(Color(hex: 0xFF9659)).frame(width: 8, height: 8).shadow(color: Color(hex: 0xFF9659), radius: 5)
        }
    }
}

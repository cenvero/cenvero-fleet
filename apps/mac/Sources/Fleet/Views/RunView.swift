// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// One command on many servers. Equal answers are shown once.
struct RunView: View {
    @Environment(AppModel.self) private var model
    @State private var command = "nginx -v"
    @FocusState private var typing: Bool

    var body: some View {
        Page {
            PageHeader(title: "Two agree, one is different", subtitle: "nginx -v on 3 servers, 0.4 seconds")
            Stage {
                VStack(alignment: .leading, spacing: 16) {
                    HStack(spacing: 8) {
                        Text("On").foregroundStyle(Glow.text3)
                        TargetChip(text: "Production"); TargetChip(text: "role = web")
                        Button { } label: { Label("Narrow down", systemImage: "plus") }.buttonStyle(.plain).foregroundStyle(Glow.accent).padding(.leading, 6)
                        Spacer()
                        Text("3 servers").font(.unit(13, .medium))
                    }
                    .font(.system(size: 13, weight: .medium))
                    HStack(spacing: 14) {
                        Text("$").font(.unit(22, .medium)).foregroundStyle(Glow.accent)
                        TextField("Command", text: $command).textFieldStyle(.plain).font(.unit(22, .medium)).focused($typing)
                        Button { } label: { Text("Run").font(.system(size: 15, weight: .semibold)).padding(.horizontal, 14) }
                            .buttonStyle(.glassProminent).tint(Glow.accent).controlSize(.extraLarge).keyboardShortcut(.return, modifiers: .command)
                    }
                    .padding(.leading, 20).padding(.trailing, 12).frame(height: 66)
                    .background(.black.opacity(0.32), in: RoundedRectangle(cornerRadius: 14, style: .continuous))
                    .overlay { RoundedRectangle(cornerRadius: 14, style: .continuous).strokeBorder(.white.opacity(0.12)) }
                }
                .padding(24)
            }
            HStack(alignment: .top, spacing: 16) {
                ForEach(Array(model.answers.enumerated()), id: \.element.id) { index, group in
                    AnswerPanel(group: group, odd: index > 0)
                }
            }
            proposal
        }
    }

    private var proposal: some View {
        VStack(alignment: .leading, spacing: 18) {
            HStack(alignment: .top) {
                VStack(alignment: .leading, spacing: 5) {
                    Text("Bring web-03 in line").font(.title)
                    Text("nginx is on hold there, so upgrades have skipped it since October.").foregroundStyle(Ink.text2)
                }
                Spacer()
                Button("Edit") {}.buttonStyle(.glass)
                Button("Ask for approval") {}.buttonStyle(.glassProminent)
            }
            .controlSize(.large)
            Text("apt-mark unhold nginx\napt-get install -y nginx=1.30.2-1")
                .font(.unit(13.5)).lineSpacing(6).foregroundStyle(Glow.text).textSelection(.enabled)
                .frame(maxWidth: .infinity, alignment: .leading).padding(16)
                .background(Color(hex: 0x1A1B18), in: RoundedRectangle(cornerRadius: 11, style: .continuous))
            HStack(alignment: .top, spacing: 28) {
                Step(symbol: "person.2.fill", title: "Someone else says yes", text: "Your rules ask for a second person on production servers.")
                Step(symbol: "scope", title: "It runs on web-03 only", text: "You watch the output here while it runs.")
                Step(symbol: "arrow.uturn.backward", title: "It undoes itself", text: "Unless you confirm within 5 minutes that all is well.")
            }
        }
        .panel(padding: 24)
    }
}

private struct TargetChip: View {
    var text: String
    var body: some View {
        Text(text).padding(.horizontal, 12).frame(height: 28)
            .background(.white.opacity(0.10), in: Capsule())
            .overlay { Capsule().strokeBorder(.white.opacity(0.14)) }
    }
}

private struct AnswerPanel: View {
    var group: AnswerGroup
    var odd: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(odd ? "\(group.servers.count) is different" : "\(group.servers.count) gave the same answer").font(.title)
                .foregroundStyle(odd ? Ink.red : Ink.text)
            HStack(spacing: 6) {
                ForEach(group.servers, id: \.self) { name in
                    Text(name).font(.unit(12.5, .medium)).padding(.horizontal, 10).frame(height: 24)
                        .background(Ink.text.opacity(0.07), in: Capsule())
                }
            }
            Text(group.output).font(.unit(14)).textSelection(.enabled)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .panel(padding: 22)
        .overlay {
            if odd { RoundedRectangle(cornerRadius: Metrics.panel, style: .continuous).strokeBorder(Ink.red.opacity(0.7), lineWidth: 1.5) }
        }
    }
}

private struct Step: View {
    var symbol, title, text: String
    var body: some View {
        HStack(alignment: .top, spacing: 12) {
            Image(systemName: symbol).font(.system(size: 15, weight: .medium)).foregroundStyle(Ink.accent).frame(width: 24)
            VStack(alignment: .leading, spacing: 3) {
                Text(title).font(.system(size: 13.5, weight: .semibold))
                Text(text).font(.system(size: 13)).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

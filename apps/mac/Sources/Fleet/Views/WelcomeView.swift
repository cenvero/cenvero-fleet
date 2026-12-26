// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Shown until a fleet controller on this Mac answers.
struct WelcomeView: View {
    @Environment(AppModel.self) private var model

    /// Whether the picture shows a working connection.
    private var lit: Bool { model.setup == .fresh || model.setup == .ready }

    var body: some View {
        VStack(spacing: 0) {
            Spacer(minLength: 20)
            HStack(spacing: 0) {
                Computer(connected: lit).frame(width: 270).shadow(color: Color(hex: 0xFF7832, opacity: lit ? 0.30 : 0), radius: 60, y: 20)
                Socket(connected: lit).frame(width: 190, height: 40).offset(y: 12)
                servers
            }
            .padding(.bottom, 70)
            Text(model.setup.title).font(.statement).tracking(-1.9).multilineTextAlignment(.center).contentTransition(.opacity)
            Text(model.setup.text).font(.system(size: 19)).foregroundStyle(Ink.text2).multilineTextAlignment(.center).lineSpacing(4)
                .frame(maxWidth: 560).padding(.top, 16)
            Group {
                if case .installing(let step) = model.setup { progress(step) } else { buttons }
            }
            .frame(height: 170, alignment: .top).padding(.top, 40)
            Spacer(minLength: 20)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity).foregroundStyle(Ink.text)
        .background { Backdrop() }
        .animation(.smooth(duration: 0.5), value: model.setup)
    }

    @ViewBuilder private var buttons: some View {
        VStack(spacing: 16) {
            switch model.setup {
            case .looking: ProgressView().controlSize(.large)
            case .missing, .untrusted: main("Install Fleet") { model.install() }
            case .tooOld: main("Update Fleet") { model.install() }
            case .fresh: main("Set up Fleet") { model.setUp() }
            default: main("Try again") { model.tryAgain() }
            }
        }
    }

    private func main(_ title: String, _ action: @escaping () -> Void) -> some View {
        Button(title, action: action).buttonStyle(.pill(.main, 56)).keyboardShortcut(.defaultAction)
    }

    private func progress(_ step: Int) -> some View {
        VStack(alignment: .leading, spacing: 16) {
            ForEach(Array(Setup.steps.enumerated()), id: \.offset) { index, text in
                HStack(spacing: 12) {
                    Group {
                        if index < step { Image(systemName: "checkmark.circle.fill").foregroundStyle(Ink.green) }
                        else if index == step { ProgressView().controlSize(.small) }
                        else { Image(systemName: "circle").foregroundStyle(Ink.text3.opacity(0.6)) }
                    }
                    .frame(width: 20)
                    Text(text).font(.system(size: 17, weight: index == step ? .semibold : .regular)).foregroundStyle(index > step ? Ink.text3 : Ink.text)
                }
            }
        }
    }

    private var servers: some View {
        VStack(spacing: 14) {
            ForEach(0..<3) { index in
                HStack(spacing: 18) { Light(health: lit ? .ok : .pending); Slats(value: lit ? [0.35, 0.6, 0.2][index] : 0, count: 18, dimmed: !lit).frame(width: 120, height: 14) }
                    .panel(padding: 22, radius: 20)
            }
        }
        .opacity(lit ? 1 : 0.55)
    }
}

private struct Socket: View {
    var connected: Bool
    var body: some View {
        Canvas { context, size in
            let y = size.height / 2
            if connected {
                context.stroke(Path { $0.move(to: .init(x: 0, y: y)); $0.addLine(to: .init(x: size.width, y: y)) }, with: .color(Ink.accent), lineWidth: 1.6)
                return
            }
            let line = GraphicsContext.Shading.color(Ink.text2)
            context.stroke(Path { $0.move(to: .init(x: 0, y: y)); $0.addLine(to: .init(x: 34, y: y)) }, with: line, lineWidth: 1.4)
            context.stroke(Path(roundedRect: CGRect(x: 34, y: y - 8, width: 18, height: 16), cornerRadius: 3), with: line, lineWidth: 1.4)
            context.stroke(Path { $0.move(to: .init(x: 52, y: y - 4)); $0.addLine(to: .init(x: 60, y: y - 4)); $0.move(to: .init(x: 52, y: y + 4)); $0.addLine(to: .init(x: 60, y: y + 4)) }, with: line, lineWidth: 1.4)
            context.stroke(Path(roundedRect: CGRect(x: 92, y: y - 9, width: 16, height: 18), cornerRadius: 3), with: .color(Ink.text3), lineWidth: 1.4)
            context.stroke(Path { $0.move(to: .init(x: 108, y: y)); $0.addLine(to: .init(x: size.width, y: y)) }, with: .color(Ink.text3), lineWidth: 1.4)
        }
        .accessibilityHidden(true)
    }
}

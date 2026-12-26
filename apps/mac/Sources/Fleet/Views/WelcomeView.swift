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
                Computer(connected: lit).frame(width: 250)
                Plug(connected: lit).frame(width: 150, height: 40).offset(y: 6)
                socket
            }
            .padding(.bottom, 54)
            Text(model.setup.title).font(.system(size: 40, weight: .semibold)).tracking(-1.2).contentTransition(.opacity)
            Text(model.setup.text).font(.system(size: 16)).foregroundStyle(Glow.text2).multilineTextAlignment(.center).lineSpacing(3)
                .frame(maxWidth: 520).padding(.top, 10)
            Group {
                if case .installing(let step) = model.setup { progress(step) } else { buttons }
            }
            .frame(height: 150, alignment: .top).padding(.top, 32)
            Spacer(minLength: 20)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .foregroundStyle(Glow.text)
        .background { Stage { Color.clear }.padding(-30).ignoresSafeArea() }
        .toolbarBackgroundVisibility(.hidden, for: .windowToolbar)
        .environment(\.colorScheme, .dark)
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
        Button(action: action) { Text(title).font(.system(size: 15, weight: .semibold)).foregroundStyle(Glow.onAccent).padding(.horizontal, 22) }
            .buttonStyle(.glassProminent).tint(Glow.accent).controlSize(.extraLarge).keyboardShortcut(.defaultAction)
    }

    private func progress(_ step: Int) -> some View {
        VStack(alignment: .leading, spacing: 12) {
            ForEach(Array(Setup.steps.enumerated()), id: \.offset) { index, text in
                HStack(spacing: 12) {
                    Group {
                        if index < step { Image(systemName: "checkmark.circle.fill").foregroundStyle(Glow.green) }
                        else if index == step { ProgressView().controlSize(.small) }
                        else { Image(systemName: "circle").foregroundStyle(Glow.text3.opacity(0.6)) }
                    }
                    .frame(width: 20)
                    Text(text).font(.system(size: 14, weight: index == step ? .semibold : .regular)).foregroundStyle(index > step ? Glow.text3 : Glow.text)
                }
            }
        }
    }

    private var socket: some View {
        VStack(spacing: 8) {
            ForEach(0..<3) { _ in
                HStack { Light(health: lit ? .ok : .pending); Spacer(); Slats(value: lit ? 0.35 : 0, count: 16, dimmed: true).frame(width: 90, height: 14) }
                    .padding(.horizontal, 16).frame(width: 210, height: 42).modifier(Plate())
            }
        }
        .opacity(lit ? 1 : 0.55)
    }
}

private struct Plug: View {
    var connected: Bool
    var body: some View {
        Canvas { context, size in
            let y = size.height / 2
            if connected {
                context.stroke(Path { $0.move(to: .init(x: 0, y: y)); $0.addLine(to: .init(x: size.width, y: y)) }, with: .color(Glow.accent), lineWidth: 1.6)
                return
            }
            let line = GraphicsContext.Shading.color(Glow.text2)
            context.stroke(Path { $0.move(to: .init(x: 0, y: y)); $0.addLine(to: .init(x: 34, y: y)) }, with: line, lineWidth: 1.4)
            context.stroke(Path(roundedRect: CGRect(x: 34, y: y - 8, width: 18, height: 16), cornerRadius: 3), with: line, lineWidth: 1.4)
            context.stroke(Path { $0.move(to: .init(x: 52, y: y - 4)); $0.addLine(to: .init(x: 60, y: y - 4)); $0.move(to: .init(x: 52, y: y + 4)); $0.addLine(to: .init(x: 60, y: y + 4)) }, with: line, lineWidth: 1.4)
            context.stroke(Path(roundedRect: CGRect(x: 92, y: y - 9, width: 16, height: 18), cornerRadius: 3), with: .color(Glow.text3), lineWidth: 1.4)
            context.stroke(Path { $0.move(to: .init(x: 108, y: y)); $0.addLine(to: .init(x: size.width, y: y)) }, with: .color(Glow.text3), lineWidth: 1.4)
        }
        .accessibilityHidden(true)
    }
}

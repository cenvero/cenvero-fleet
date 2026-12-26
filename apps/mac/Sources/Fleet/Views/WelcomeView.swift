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
            Machine(tone: .orange, width: 210, trays: 3, lit: lit, glows: true).padding(.bottom, 44)
            Text(model.setup.title).font(.statement).tracking(-1.4).multilineTextAlignment(.center).contentTransition(.opacity)
            Text(model.setup.text).font(.system(size: 16)).foregroundStyle(Ink.text2).multilineTextAlignment(.center).lineSpacing(4)
                .frame(maxWidth: 500).padding(.top, 12)
            Group {
                if case .installing(let step) = model.setup { progress(step) } else { buttons }
            }
            .frame(height: 170, alignment: .top).padding(.top, 30)
            Spacer(minLength: 20)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity).foregroundStyle(Ink.text)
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
        Button(title, action: action).buttonStyle(.pill(.main, 46)).keyboardShortcut(.defaultAction)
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
                    Text(text).font(.system(size: 15, weight: index == step ? .semibold : .regular)).foregroundStyle(index > step ? Ink.text3 : Ink.text)
                }
            }
        }
    }
}

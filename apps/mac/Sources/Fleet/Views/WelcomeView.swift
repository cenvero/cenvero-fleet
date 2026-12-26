// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct WelcomeView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        VStack(spacing: 8) {
            Text("Fleet").font(.title)
            Text(message).font(.reading).foregroundStyle(Ink.text2).multilineTextAlignment(.center).frame(maxWidth: 440)
            Group {
                switch model.setup {
                case .looking, .ready: ProgressView().controlSize(.small)
                case .installing(let step): Track(value: Double(step + 1) / Double(Setup.steps.count))
                case .missing, .untrusted: Button("Install Fleet") { model.install() }
                case .tooOld: Button("Update Fleet") { model.install() }
                case .fresh: Button("Set up Fleet") { model.setUp() }
                default: Button("Try again") { model.tryAgain() }
                }
            }.buttonStyle(.strong).keyboardShortcut(.defaultAction).padding(.top, 8)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity).foregroundStyle(Ink.text)
    }

    private var message: String {
        switch model.setup {
        case .missing: "Install the Fleet controller on this Mac to manage your servers"
        case .installing(let step): Setup.steps.indices.contains(step) ? Setup.steps[step] : model.setup.title
        case .fresh: "Create Fleet’s keys and settings on this Mac"
        case .untrusted(let path): "Other users of this Mac can change \(path)"
        case .tooOld: "Update the Fleet controller to connect this app"
        case .disabled: "This app is disabled in the Fleet controller settings"
        case .failed(let message): message
        default: model.setup.title
        }
    }
}

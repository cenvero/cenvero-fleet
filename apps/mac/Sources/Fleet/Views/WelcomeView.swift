// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// What a new user sees first: what Fleet is, and the one button that goes on.
struct WelcomeView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        VStack(spacing: 0) {
            Sprout(grown: grown).padding(.bottom, 30)
            Text(title).font(.sized(26, .semibold)).accessibilityAddTraits(.isHeader)
            Text(model.setup.text).font(.sized(15)).foregroundStyle(Ink.text2).lineSpacing(3).fixedSize(horizontal: false, vertical: true).frame(maxWidth: 440).padding(.top, 9)
            Group {
                switch model.setup {
                case .looking, .ready: ProgressView().controlSize(.small)
                case .installing(let step): steps(step)
                case .missing, .untrusted: Button("Install Fleet") { model.install() }
                case .tooOld(let command?):
                    VStack(spacing: 18) {
                        HStack(spacing: 8) { Text(verbatim: command).font(.code()).textSelection(.enabled); CopyValue(text: command, label: "Copy the command") }.padding(.horizontal, 12).padding(.vertical, 8).background(Ink.picked, in: .rect(cornerRadius: 7))
                        Button("Look again") { model.tryAgain() }
                    }
                case .tooOld: Button("Update Fleet") { model.install() }
                case .fresh: Button("Set up Fleet") { model.setUp() }
                case .disabled, .failed: Button("Try again") { model.tryAgain() }
                }
            }
            .buttonStyle(.strong).controlSize(.large).keyboardShortcut(.defaultAction).padding(.top, 24)
            if model.setup == .missing {
                Text("Fleet runs on this Mac. There is no account to make").font(.quiet).foregroundStyle(Ink.text3).padding(.top, 16)
            }
        }
        .multilineTextAlignment(.center).padding(Metrics.edge).frame(maxWidth: .infinity, maxHeight: .infinity).overlay(alignment: .bottom) { Logo().padding(.bottom, 34) }.foregroundStyle(Ink.text).moves(.page, model.setup.title)
    }

    private var title: String { model.setup == .missing ? "All your servers, in one place" : model.setup.title }

    private var grown: Double {
        switch model.setup {
        case .installing(let step): Double(step + 1) / Double(Setup.steps.count + 1)
        case .fresh, .ready: 1
        default: 0
        }
    }

    private func steps(_ now: Int) -> some View {
        VStack(alignment: .leading, spacing: 11) {
            ForEach(Array(Setup.steps.enumerated()), id: \.offset) { index, step in
                HStack(spacing: 11) {
                    Sign(kind: index < now ? .done : index == now ? .running : .waiting)
                    Text(step).font(.reading).foregroundStyle(index > now ? Ink.text3 : Ink.text)
                }
                .accessibilityElement(children: .combine).accessibilityValue(index < now ? "Done" : index == now ? "Going on" : "Not yet")
            }
        }
    }
}

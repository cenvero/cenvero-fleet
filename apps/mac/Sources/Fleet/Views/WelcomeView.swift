// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// What a new user sees first: what Fleet is, and the one button that goes on.
struct WelcomeView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        // A small window leaves out the picture first, then it scrolls.
        ViewThatFits(in: .vertical) {
            VStack(spacing: 0) {
                Spacer(minLength: 24)
                Sprout(grown: grown).padding(.bottom, 30)
                message
                Spacer(minLength: 34)
                Logo().padding(.bottom, 14)
            }
            message
            ScrollView { message.frame(maxWidth: .infinity) }
        }
        .multilineTextAlignment(.center).padding(Metrics.edge).frame(maxWidth: .infinity, maxHeight: .infinity).foregroundStyle(Ink.text).fitted().moves(.page, model.setup.title)
    }

    private var message: some View {
        VStack(spacing: 0) {
            Text(model.setup.title).font(.sized(26, .semibold)).accessibilityAddTraits(.isHeader)
            Text(model.setup.text).font(.sized(15)).foregroundStyle(Ink.text2).lineSpacing(3).fixedSize(horizontal: false, vertical: true).frame(maxWidth: 440).padding(.top, 9)
            Group {
                switch model.setup {
                case .looking, .ready: ProgressView().controlSize(.small)
                case .installing(let step): steps(step)
                case .missing, .untrusted: Button("Install Fleet CLI") { model.install() }
                case .tooOld(let command?):
                    VStack(spacing: 18) {
                        line(command)
                        Button("Look again") { model.tryAgain() }
                    }
                case .tooOld: Button("Update Fleet") { model.install() }
                case .fresh: Button("Set up Fleet") { model.setUp() }
                case .disabled, .failed: Button("Try again") { model.tryAgain() }
                }
            }
            .buttonStyle(.strong).controlSize(.large).keyboardShortcut(.defaultAction).padding(.top, 24)
            if model.setup == .missing { whatItDoes.padding(.top, 30) }
        }
    }

    /// Before anything is put on the Mac: what, from where, to where. And the same by hand.
    private var whatItDoes: some View {
        VStack(alignment: .leading, spacing: 20) {
            Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: 18, verticalSpacing: 10) {
                fact("This Mac", "\(Installer.processor). You get the version for it")
                fact("Checked", "Both signatures, before it is installed")
                fact("Goes to", "\(Installer.place()). No administrator needed")
                fact("Then", "The command fleet also works in new terminal windows")
            }
            VStack(alignment: .leading, spacing: 8) {
                Text("Or run this in Terminal. The app goes on by itself").font(.quiet).foregroundStyle(Ink.text3)
                line(Installer.command)
            }
        }
        .multilineTextAlignment(.leading).padding(20).frame(maxWidth: 500).background(Ink.raised, in: .rect(cornerRadius: 12)).overlay { RoundedRectangle(cornerRadius: 12).strokeBorder(Ink.line) }
    }

    private func fact(_ name: String, _ text: String) -> some View {
        GridRow {
            Text(name).foregroundStyle(Ink.text3)
            Text(text).foregroundStyle(Ink.text).fixedSize(horizontal: false, vertical: true).frame(maxWidth: .infinity, alignment: .leading)
        }
        .font(.reading).accessibilityElement(children: .combine)
    }

    /// A command to take to a terminal.
    private func line(_ command: String) -> some View {
        HStack(spacing: 8) { Text(verbatim: command).font(.code()).textSelection(.enabled); CopyValue(text: command, label: "Copy the command") }.padding(.horizontal, 12).padding(.vertical, 8).background(Ink.picked, in: .rect(cornerRadius: 7))
    }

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

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// The agent on its way to a server: signing in, installing, starting, answering.
@MainActor @Observable
final class SetupRun {
    private(set) var working = false
    private(set) var steps: [Step] = []
    private(set) var problem: String?
    private(set) var details: String?
    /// Whether there is something to show instead of the form.
    var shown: Bool { working || !steps.isEmpty }

    fileprivate static let stages = [("connect", "Signing in", "Signed in"), ("install", "Installing the agent", "Agent copied"), ("start", "Starting the agent", "Agent started"), ("answer", "Waiting for its first answer", "The agent answers")]

    /// Back to the form, to change something.
    func again() { (steps, problem, details) = ([], nil, nil) }

    /// `begin` asks Fleet to start and returns what it is followed by.
    func start(_ model: AppModel, begin: @escaping @MainActor (FleetClient) async throws -> String, done: @escaping @MainActor () -> Void) {
        guard !working, model.isDemo || model.client != nil else { return }
        (working, problem, details, steps) = (true, nil, nil, [Step(stage: "connect", state: .running)])
        Task {
            defer { working = false }
            do {
                if let client = model.client {
                    try await client.stages("/api/app/servers/add/stream", try await begin(client)) { self.show($0) }
                } else {
                    for (stage, _, end) in Self.stages {
                        show(Step(stage: stage, state: .running))
                        try await Task.sleep(for: .milliseconds(450))
                        show(Step(stage: stage, state: .done, summary: end))
                    }
                }
                done()
            } catch {
                (problem, details) = (error.localizedDescription, (error as? FleetError)?.hint)
                if let i = steps.lastIndex(where: { $0.state == .running }) { steps[i] = Step(stage: steps[i].stage, state: .failed, summary: steps[i].summary) }
            }
        }
    }

    private func show(_ step: Step) {
        if let i = steps.firstIndex(where: { $0.stage == step.stage }) { steps[i] = step } else { steps.append(step) }
    }
}

/// How far it is, and why it went no further.
struct SetupSteps: View {
    var run: SetupRun

    var body: some View {
        VStack(alignment: .leading, spacing: 20) {
            ForEach(SetupRun.stages, id: \.0) { stage, title, _ in
                let step = run.steps.first { $0.stage == stage }
                HStack(alignment: .top, spacing: 18) {
                    Sign(kind: step?.state == .failed ? .failed : step?.state == .done ? .done : step?.state == .running ? .running : .waiting)
                    VStack(alignment: .leading, spacing: 2) {
                        Text(title).foregroundStyle(step == nil ? Ink.text3 : Ink.text)
                        if let summary = step?.summary, !summary.isEmpty { Text(summary).foregroundStyle(step?.state == .failed ? Ink.red : Ink.text2).fixedSize(horizontal: false, vertical: true) }
                    }
                }
            }
            if let problem = run.problem { Text(problem).foregroundStyle(Ink.red).fixedSize(horizontal: false, vertical: true).textSelection(.enabled) }
            if let details = run.details { Text(details).foregroundStyle(Ink.text2).fixedSize(horizontal: false, vertical: true).textSelection(.enabled) }
        }
        .font(.reading).frame(maxWidth: .infinity, minHeight: 236, alignment: .topLeading)
    }
}

/// With what Fleet signs in this once: a key, or a password that is not kept.
struct SignInWith: View {
    enum Way: String, CaseIterable { case key = "SSH key", password = "Password" }
    @Binding var way: Way
    @Binding var key: String
    @Binding var password: String

    var body: some View {
        Field(title: "With") {
            HStack(spacing: 14) {
                Switcher(options: Way.allCases.map { ($0, $0.rawValue) }, chosen: $way)
                if way == .key { TextField("Key file", text: $key, prompt: Text("Fleet’s own key")).font(.code()).typed() } else { SecureField("Password", text: $password).typed() }
            }
        }
    }
}

/// The group a server goes into: none, one that is there, or a new one.
struct Joining: Equatable {
    enum Pick: Hashable { case none, known(String), new }
    var pick = Pick.none
    var name = ""
    var typed: String { name.trimmingCharacters(in: .whitespaces) }
}

extension AppModel {
    /// The tag that puts a server into the chosen group.
    func tag(for joining: Joining) -> GroupTag? {
        switch joining.pick {
        case .none: nil
        case .known(let name): grouped.first { $0.name == name }?.tag
        case .new: GroupTag(value: joining.typed)
        }
    }
    func problem(with joining: Joining) -> String? { joining.pick == .new ? GroupTag.problem(joining.typed, others: groups) : nil }
    /// Says where a server goes, so that nobody has to guess.
    func words(for joining: Joining) -> String {
        switch joining.pick {
        case .none: GroupTag.place(nil, has: 0)
        case .known(let name): GroupTag.place(name, has: servers.count { $0.group == name })
        case .new: GroupTag.place(joining.typed, has: nil)
        }
    }

    /// Puts a server that was just added into its group. That it is there counts more than that.
    func put(_ server: String, into joining: Joining, _ client: FleetClient) async {
        guard let tag = tag(for: joining) else { return }
        do { try await client.setTags([tag.key: tag.value], on: [server]) } catch { say("\(server) could not be put into \(tag.name)") }
    }
}

/// Chooses the group, and makes one on the way.
struct GroupChoice: View {
    @Environment(AppModel.self) private var model
    @Binding var joining: Joining
    /// Says below it where a new server goes.
    var tells = false
    @FocusState private var naming: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: 5) {
            HStack(spacing: 10) {
                Choice("Group", [(.none, Server.withoutGroup)] + model.grouped.map { (.known($0.name), $0.name) } + [(.new, "New group…")], $joining.pick)
                if joining.pick == .new { TextField("Name of the new group", text: $joining.name, prompt: Text("Name, such as Shop")).typed().focused($naming).onAppear { naming = true } }
            }
            if let problem = model.problem(with: joining) { Text(problem).font(.quiet).foregroundStyle(Ink.amber) } else if tells { Text(model.words(for: joining)).font(.quiet).foregroundStyle(Ink.text3) }
        }
    }
}

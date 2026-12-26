// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// The run that is looked at, kept current until it is over.
@Observable
final class RunWatch {
    private(set) var run: Ansible.Run?
    @ObservationIgnored private var following: Task<Void, Never>?
    /// Where runs of this kind are streamed.
    @ObservationIgnored let stream: String

    init(stream: String) { self.stream = stream }

    func show(_ first: Ansible.Run?, _ client: FleetClient? = nil) {
        following?.cancel()
        withAnimation(.smooth) { run = first }
        guard let first, !first.isOver, let client else { return }
        following = Task {
            while !Task.isCancelled, let now = run, now.id == first.id, !now.isOver {
                do {
                    for try await event in try await client.stream(stream, [("id", first.id), ("after", "\(now.lastSeq ?? 0)")]) {
                        guard !Task.isCancelled, run?.id == first.id, let change = try? API.decoder().decode(Ansible.Event.self, from: Data(event.data.utf8)) else { continue }
                        withAnimation(.smooth(duration: 0.25)) { run?.apply(change) }
                    }
                } catch is CancellationError { return
                } catch { try? await Task.sleep(for: .seconds(1)) }
            }
        }
    }
}

/// Ansible's playbooks that the user has, and the run that is looked at.
@Observable
final class PlaybookModel {
    private(set) var status: Ansible.Status?
    private(set) var library = Ansible.Library()
    private(set) var runs: [Ansible.Run] = []
    private let watch = RunWatch(stream: "/api/app/ansible/run/stream")
    var run: Ansible.Run? { watch.run }
    private(set) var chosen: String?
    var targets: Set<String> = []
    var asRoot = false
    /// The run waits for a yes to this.
    var question: (text: String, request: Ansible.Request)?
    var client: FleetClient?

    var playbook: Ansible.Library.Entry? { library.playbooks.first { $0.path == chosen } }

    func show(library: Ansible.Library, run: Ansible.Run) { (self.library, chosen, targets) = (library, run.playbook, Set(run.servers)); watch.show(run) }

    /// Reads what changed; topics as in the daemon's events.
    func refresh(_ topics: Set<String>) async throws {
        guard let client else { return }
        if topics.contains("ansible.status") { status = try await client.ansible() }
        if topics.contains("ansible.library") || topics.contains("ansible.runs") {
            library = try await client.library()
            if playbook == nil { chosen = nil; watch.show(nil) }
        }
        if topics.contains("ansible.runs") || run == nil { try await loadRuns() }
    }

    func choose(_ path: String, in model: AppModel) {
        guard path != chosen else { return }
        (chosen, runs) = (path, [])
        watch.show(nil)
        model.attempt { try await self.loadRuns() }
    }

    /// Back to all of them.
    func close() { (chosen, runs) = (nil, []); watch.show(nil) }

    private func loadRuns() async throws {
        guard let client, let chosen else { return }
        let found = try await client.playbookRuns(of: chosen)
        guard self.chosen == chosen else { return } // another playbook was chosen meanwhile
        runs = found
        if run == nil, let last = found.first {
            let details = try await client.playbookRun(last.id)
            guard self.chosen == chosen, run == nil else { return }
            targets = Set(last.servers)
            follow(details)
        }
    }

    func open(_ id: String, in model: AppModel) {
        guard let client else { return }
        model.attempt { self.follow(try await client.playbookRun(id)) }
    }

    private func follow(_ first: Ansible.Run) { watch.show(first, client) }

    func start(trial: Bool, in model: AppModel) {
        guard let chosen else { return }
        var request = Ansible.Request(playbook: chosen, servers: targets.sorted())
        request.check = trial
        request.become = asRoot
        start(request, in: model)
    }

    func start(_ request: Ansible.Request, in model: AppModel) {
        guard let client else { return }
        model.attempt {
            do { self.follow(try await client.start(request)) } catch let error as FleetError where error.code == "confirm-required" {
                var confirmed = request
                confirmed.confirm = true
                self.question = (error.message, confirmed)
            }
        }
    }

    func stop(in model: AppModel) {
        guard let client, let run else { return }
        model.attempt { try await client.cancelPlaybook(run.id) }
    }

    func add(_ folder: URL, in model: AppModel) {
        guard let client else { return }
        model.attempt {
            try await client.addLibrary(folder.path(percentEncoded: false))
            try await self.refresh(["ansible.library"])
            // A folder with one playbook was chosen for that one.
            if let added = self.library.folders.last?.playbooks, added.count == 1 { self.choose(added[0].path, in: model) }
        }
    }

    func install(in model: AppModel) {
        guard let client else { return }
        model.attempt {
            try await client.installAnsible()
            self.status = try await client.ansible()
        }
    }
}

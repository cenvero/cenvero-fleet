// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Everything the servers were asked to do, and how far it is.
@Observable
final class JobCenter {
    /// Something that needs an answer before it starts.
    struct Question: Identifiable {
        var id = UUID()
        var offer: Job.Offer
        var servers: [String]
        var params: [String: String] = [:]
        /// What the rules on this Mac want to have confirmed.
        var rule: String?
        /// One server after the other, until one is not well.
        var careful = true
        var canBeCareful: Bool { offer.id == "install-updates" && servers.count > 1 }
    }

    private(set) var offers: [Job.Offer] = []
    /// Newest first.
    private(set) var runs: [Job.Run] = []
    var question: Question?
    /// The list under the button in the toolbar.
    var listOpen = false
    var client: FleetClient?
    private var following: [String: Task<Void, Never>] = [:]

    var active: [Job.Run] { runs.filter { !$0.isOver } }
    /// How far all that is going on is, from 0 to 1.
    var progress: Double { active.isEmpty ? 1 : active.map(\.progress).reduce(0, +) / Double(active.count) }

    func offer(_ id: String) -> Job.Offer? { offers.first { $0.id == id } }
    /// Whether all of these servers can do it.
    func can(_ id: String, _ servers: [Server]) -> Bool { offer(id).map { offer in !servers.isEmpty && servers.allSatisfy(offer.works) } ?? false }
    func last(_ task: String) -> Job.Run? { runs.first { $0.task == task } }
    /// The newest result of a job on a server.
    func last(_ task: String, on server: String) -> (run: Job.Run, result: Job.Result)? {
        for run in runs where run.task == task { if let result = run.result(for: server) { return (run, result) } }
        return nil
    }

    func show(offers: [Job.Offer], runs: [Job.Run]) { (self.offers, self.runs) = (offers, runs) }

    /// Reads what there is, and follows what goes on.
    func refresh() async throws {
        guard let client else { return }
        if offers.isEmpty { offers = try await client.offers() }
        var details: Set<String> = [] // of each job the last run is enough
        for run in try await client.jobs() where details.insert(run.task).inserted || !run.isOver {
            if let known = runs.first(where: { $0.id == run.id }), known.isOver || following[run.id] != nil { continue }
            follow(try await client.job(run.id))
        }
    }

    // MARK: Asking

    /// Starts a job, after a question if it needs more or if it has consequences.
    func ask(_ id: String, on servers: [String], with params: [String: String] = [:], in model: AppModel) {
        guard let offer = offer(id), !servers.isEmpty else { return }
        let question = Question(offer: offer, servers: servers.sorted(), params: params)
        let missing = (offer.params ?? []).contains { $0.optional != true && params[$0.id] == nil }
        if missing || offer.confirm != nil { self.question = question } else { start(question, confirmed: false, in: model) }
    }

    func start(_ question: Question, confirmed: Bool, in model: AppModel) {
        self.question = nil
        guard let client else { return }
        model.attempt {
            do {
                let id = try await client.start(question.offer.id, on: question.servers, with: question.params, confirmed: confirmed, careful: question.careful && question.canBeCareful)
                self.follow(try await client.job(id))
                self.listOpen = true
            } catch let error as FleetError where error.code == "confirm-required" {
                var again = question
                again.id = UUID()
                again.rule = error.message
                self.question = again
            }
        }
    }

    func stop(_ run: Job.Run, in model: AppModel) { model.attempt { try await self.client?.cancelJob(run.id) } }

    // MARK: Following

    private func change(_ id: String, _ work: (inout Job.Run) -> Void) {
        guard let i = runs.firstIndex(where: { $0.id == id }) else { return }
        withAnimation(.smooth(duration: 0.25)) { work(&runs[i]) }
    }

    private func follow(_ run: Job.Run) {
        withAnimation(.smooth) {
            runs.removeAll { $0.id == run.id }
            runs.append(run)
            runs.sort { $0.startedAt > $1.startedAt }
            if runs.count > 60 { runs.removeLast(runs.count - 60) }
        }
        guard !run.isOver, following[run.id] == nil else { return }
        following[run.id] = Task { [weak self] in
            await self?.listen(run.id)
            self?.following[run.id] = nil
        }
    }

    private func listen(_ id: String) async {
        while let client, !Task.isCancelled, runs.first(where: { $0.id == id })?.isOver == false {
            do {
                for try await event in try await client.stream("/api/app/tasks/stream", [("id", id)]) {
                    let data = Data(event.data.utf8)
                    if event.event == "result", let result = try? API.decoder().decode(Job.Result.self, from: data) { change(id) { $0.apply(result) } }
                    if event.event == "done", let last = try? API.decoder().decode(Job.Run.self, from: data) { change(id) { $0.end(as: last) } }
                }
            } catch let error as FleetError where error.status == 404 {
                return runs.removeAll { $0.id == id } // the daemon was restarted and has forgotten it
            } catch {}
            try? await Task.sleep(for: .milliseconds(600))
        }
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Everything besides servers, files and playbooks: tunnels, schedules, jobs,
/// changes that go back, access, secrets and what looks after the fleet.
@Observable
final class FeatureModel {
    private(set) var glance = Feature.Glance()
    private(set) var now: [Feature.Now] = []
    private(set) var tunnels: [Feature.Tunnel] = []
    private(set) var schedules = Feature.Schedules()
    private(set) var jobs: [Feature.BackgroundJob] = []
    private(set) var guards: [Feature.Guard] = []
    private(set) var scripts: [Feature.Script] = []
    private(set) var templates: [Feature.Template] = []
    private(set) var secrets: [Feature.Secret] = []
    private(set) var tokens: [Feature.Token] = []
    private(set) var rules = Feature.Rules()
    private(set) var keys: Feature.Keys?
    private(set) var health: Feature.HealthReport?
    private(set) var drift: Feature.Drift?
    private(set) var syncs: [Feature.Sync] = []
    private(set) var backups: Feature.Backups?
    private(set) var notices: Feature.Notices?
    /// What the connected daemon can do.
    private(set) var offered: Set<String> = []

    @ObservationIgnored var client: FleetClient?

    /// The features this looks after, as the daemon names them.
    static let names = ["glance", "now", "tunnels", "schedules", "jobs", "guards", "scripts", "templates", "secrets", "tokens", "rules", "keys", "health", "drift", "syncs", "backups", "notify"]

    func has(_ name: String) -> Bool { offered.contains(name) }

    /// Reads the features the daemon offers.
    func start(offering features: [String]) async throws {
        offered = Set(features)
        try await refresh(Set(Self.names))
    }

    /// Reads what changed. One feature that fails does not hide the others.
    func refresh(_ topics: Set<String>) async throws {
        guard let client else { return }
        for topic in Self.names where topics.contains(topic) && has(topic) {
            do {
                switch topic {
                case "glance": let new = try await client.glance(); withAnimation(.smooth) { glance = new }
                case "now": let new = try await client.now(); withAnimation(.snappy(duration: 0.28)) { now = new }
                case "tunnels": let new = try await client.tunnels(); withAnimation(.smooth) { tunnels = new }
                case "schedules": let new = try await client.schedules(); withAnimation(.smooth) { schedules = new }
                case "jobs": let new = try await client.backgroundJobs(); withAnimation(.smooth) { jobs = new }
                case "guards": let new = try await client.guards(); withAnimation(.smooth) { guards = new }
                case "scripts": scripts = try await client.scripts()
                case "templates": templates = try await client.templates()
                case "secrets": let new = try await client.secrets(); withAnimation(.smooth) { secrets = new }
                case "tokens": let new = try await client.tokens(); withAnimation(.smooth) { tokens = new }
                case "rules": rules = try await client.rules()
                case "keys": keys = try await client.keys()
                case "health": let new = try await client.health(); withAnimation(.smooth) { health = new }
                case "drift": drift = try await client.drift()
                case "syncs": let new = try await client.syncs(); withAnimation(.smooth) { syncs = new }
                case "backups": backups = try await client.backups()
                default: notices = try await client.notices()
                }
            } catch let error as FleetError where error.isUnreachable { throw error // the connection is gone, not the feature
            } catch is CancellationError { throw CancellationError()
            } catch {}
        }
    }

    func show(_ demo: DemoFeatures) {
        (glance, now, tunnels, schedules, jobs, guards) = (demo.glance, demo.now, demo.tunnels, demo.schedules, demo.jobs, demo.guards)
        (scripts, templates, secrets, tokens, rules, keys) = (demo.scripts, demo.templates, demo.secrets, demo.tokens, demo.rules, demo.keys)
        (health, drift, syncs, backups, notices) = (demo.health, demo.drift, demo.syncs, demo.backups, demo.notices)
        offered = Set(Self.names)
    }
}

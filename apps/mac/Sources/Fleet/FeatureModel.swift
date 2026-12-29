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
    private(set) var machines: [Feature.Machine] = []
    private(set) var settings: [Feature.Setting] = []
    private(set) var agents: Feature.Agents?
    private(set) var rounds: Feature.AgentRounds?
    private(set) var enrolling: Feature.Enrolling?
    private(set) var helpers: [Feature.Helper] = []
    private(set) var backups: Feature.Backups?
    private(set) var notices: Feature.Notices?
    private(set) var limits = Feature.Limits.usual
    /// What the connected daemon can do.
    private(set) var offered: Set<String> = []
    /// Changes with every word that the ports of some server are different now.
    private(set) var portsStamp = 0

    @ObservationIgnored var client: FleetClient?

    /// The features this looks after, as the daemon names them.
    static let names = ["glance", "now", "tunnels", "schedules", "jobs", "guards", "scripts", "templates", "secrets", "tokens", "rules", "keys", "health", "drift", "syncs", "inventory", "backups", "notify", "settings", "agents", "enroll", "helpers", "alerts"]

    func has(_ name: String) -> Bool { offered.contains(name) }

    /// Reads the features the daemon offers.
    func start(offering features: [String]) async throws {
        offered = Set(features)
        try await refresh(Set(Self.names + ["config"]))
    }

    /// Reads what changed. One feature that fails does not hide the others.
    func refresh(_ topics: Set<String>) async throws {
        if topics.contains("ports") { portsStamp += 1 }
        guard let client else { return }
        // Of the alerts only their limits are kept here, and those are a setting.
        for topic in Self.names where topics.contains(topic == "alerts" ? "config" : topic) && has(topic) {
            do {
                switch topic {
                case "glance": glance = try await client.glance()
                case "now": now = try await client.now()
                case "tunnels": tunnels = try await client.tunnels()
                case "schedules": schedules = try await client.schedules()
                case "jobs": jobs = try await client.backgroundJobs()
                case "guards": guards = try await client.guards()
                case "scripts": scripts = try await client.scripts()
                case "templates": templates = try await client.templates()
                case "secrets": secrets = try await client.secrets()
                case "tokens": tokens = try await client.tokens()
                case "rules": rules = try await client.rules()
                case "keys": keys = try await client.keys()
                case "health": health = try await client.health()
                case "drift": drift = try await client.drift()
                case "syncs": syncs = try await client.syncs()
                case "inventory": machines = try await client.machines()
                case "settings": settings = try await client.settings()
                case "agents": (agents, rounds) = (try await client.agents(), try await client.agentRounds())
                case "enroll": enrolling = try await client.enrolling()
                case "helpers": helpers = try await client.helpers()
                case "backups": backups = try await client.backups()
                case "alerts": limits = try await client.limits()
                default: notices = try await client.notices()
                }
            } catch let error as FleetError where error.isUnreachable { throw error // the connection is gone, not the feature
            } catch is CancellationError { throw CancellationError()
            } catch {}
        }
    }

    func show(_ demo: DemoFeatures, withGuards: Bool = true) {
        (glance, tunnels, schedules, jobs) = (demo.glance, demo.tunnels, demo.schedules, demo.jobs)
        now = demo.now.filter { withGuards || $0.kind != "guard" }
        guards = withGuards ? demo.guards : []
        (scripts, templates, secrets, tokens, rules, keys) = (demo.scripts, demo.templates, demo.secrets, demo.tokens, demo.rules, demo.keys)
        (health, drift, syncs, backups, notices) = (demo.health, demo.drift, demo.syncs, demo.backups, demo.notices)
        machines = demo.machines
        limits = demo.limits
        (settings, agents, rounds, enrolling, helpers) = (demo.settings, demo.agents, demo.rounds, demo.enrolling, demo.helpers)
        offered = Set(Self.names + ["ports", "copies", "alerts", "connection"])
    }
}

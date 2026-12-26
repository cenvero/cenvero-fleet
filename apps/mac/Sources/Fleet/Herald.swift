// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import Foundation
import UserNotifications

/// Tells the user about new problems while they look at something else.
final class Herald: NSObject {
    /// What was already there when the app connected is on the screen, not news.
    private var known: Set<String>?
    var open: ((String) -> Void)?
    var openRun: ((String) -> Void)?

    /// Notifications need a real app bundle.
    private var center: UNUserNotificationCenter? { Bundle.main.bundleIdentifier == nil ? nil : .current() }

    func look(at insights: [Insight], appIsActive: Bool) {
        let ids = Set(insights.map(\.id))
        defer { known = ids }
        guard let known, UserDefaults.standard.object(forKey: "notify") as? Bool ?? true, let center else { return }
        center.removeDeliveredNotifications(withIdentifiers: Array(known.subtracting(ids))) // over
        guard !appIsActive else { return }
        for insight in insights where !known.contains(insight.id) && !insight.server.isEmpty { Task { await tell(insight, center) } }
    }

    /// A rollout waits for an answer.
    func ask(_ run: Ansible.Run, appIsActive: Bool) {
        guard !appIsActive, UserDefaults.standard.object(forKey: "notify") as? Bool ?? true, let center else { return }
        Task {
            center.delegate = self
            guard (try? await center.requestAuthorization(options: [.alert, .sound])) == true else { return }
            let content = UNMutableNotificationContent()
            content.title = run.question?.text ?? "Go on?"
            content.body = "\(run.title ?? run.name) waits for your answer."
            content.userInfo = ["run": run.id]
            try? await center.add(UNNotificationRequest(identifier: "ask " + run.id, content: content, trigger: nil))
        }
    }

    private func tell(_ insight: Insight, _ center: UNUserNotificationCenter) async {
        center.delegate = self
        guard (try? await center.requestAuthorization(options: [.alert, .sound])) == true else { return }
        let content = UNMutableNotificationContent()
        content.title = insight.title
        content.body = insight.detail
        content.threadIdentifier = insight.server
        content.userInfo = ["server": insight.server]
        try? await center.add(UNNotificationRequest(identifier: insight.id, content: content, trigger: nil))
    }
}

extension Herald: UNUserNotificationCenterDelegate {
    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse) async {
        let about = response.notification.request.content.userInfo
        let server = about["server"] as? String, run = about["run"] as? String
        await MainActor.run { if let server { open?(server) } else if let run { openRun?(run) } }
    }
}

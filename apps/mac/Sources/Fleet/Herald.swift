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
        guard let server = response.notification.request.content.userInfo["server"] as? String else { return }
        await MainActor.run { open?(server) }
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import CoreGraphics
import Foundation
import Testing
@testable import FleetKit

@Suite struct DomainTests {
    @Test func cableStartsAtTheControllerAndEndsAtTheServer() {
        let cable = Cable(start: CGPoint(x: 10, y: 50), bendX: 30, end: CGPoint(x: 100, y: 200))
        #expect(cable.point(at: 0) == cable.start)
        #expect(cable.point(at: 1) == cable.end)
        let mid = cable.point(at: 0.6)
        #expect(mid.x > 30 && mid.x < 100 && mid.y > 50 && mid.y < 200)
    }

    @Test func positionsStayInsideTheHistory() {
        let from = Date(timeIntervalSince1970: 0), to = Date(timeIntervalSince1970: 100)
        let history = History(from: from, to: to, rows: [], events: [])
        #expect(history.position(of: Date(timeIntervalSince1970: 25)) == 0.25)
        #expect(history.position(of: Date(timeIntervalSince1970: -5)) == 0)
        #expect(history.position(of: Date(timeIntervalSince1970: 500)) == 1)
        #expect(History(from: from, to: from, rows: [], events: []).position(of: to) == 0)
    }

    @Test func sharesAreShownAsWholePercent() {
        #expect(0.416.percent == "42%")
        #expect(1.0.percent == "100%")
    }
}

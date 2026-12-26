// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import CoreGraphics

/// The course of a cable from the controller to a server: straight out, then one
/// soft bend. Also used to place the signals that travel along it.
public struct Cable: Sendable {
    public var start, bend, end: CGPoint

    public init(start: CGPoint, bendX: CGFloat, end: CGPoint) {
        self.start = start
        self.bend = CGPoint(x: bendX, y: start.y)
        self.end = end
    }

    public var control1: CGPoint { CGPoint(x: (bend.x + end.x) / 2, y: bend.y) }
    public var control2: CGPoint { CGPoint(x: (bend.x + end.x) / 2, y: end.y) }

    /// The point at t from 0 (controller) to 1 (server).
    public func point(at t: CGFloat) -> CGPoint {
        let straight: CGFloat = 0.18 // share of the way before the bend
        if t <= straight {
            return CGPoint(x: start.x + (bend.x - start.x) * t / straight, y: start.y)
        }
        let u = (t - straight) / (1 - straight), v = 1 - u
        let a = v * v * v, b = 3 * v * v * u, c = 3 * v * u * u, d = u * u * u
        return CGPoint(x: a * bend.x + b * control1.x + c * control2.x + d * end.x,
                       y: a * bend.y + b * control1.y + c * control2.y + d * end.y)
    }
}

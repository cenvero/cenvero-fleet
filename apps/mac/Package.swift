// swift-tools-version: 6.2
// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import PackageDescription

let package = Package(
    name: "FleetApp",
    platforms: [.macOS(.v26)],
    dependencies: [
        // Terminal emulator (MIT), 1.21.0. By its commit: a tag can be moved. Package.resolved belongs to it.
        .package(url: "https://github.com/migueldeicaza/SwiftTerm", revision: "222bb3b8dfeeb64ebc37873f5564e5fd241fcbb5"),
    ],
    targets: [
        // Everything without a window: the data model and the connection to the daemon.
        .target(name: "FleetKit"),
        .executableTarget(
            name: "Fleet",
            dependencies: ["FleetKit", .product(name: "SwiftTerm", package: "SwiftTerm")],
            swiftSettings: [.defaultIsolation(MainActor.self)]
        ),
        .testTarget(name: "FleetKitTests", dependencies: ["FleetKit"]),
    ]
)

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

/// Fleet's own playbooks.
struct FleetBooks: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        Gallery {
            ForEach(Demo.books) { book in
                BookCard(symbols: (book.kinds ?? []).map(StepKind.symbol), title: book.title, about: book.about ?? "", last: "Ran 3 hours ago on 4 servers") {}
            }
            NewCard(title: "New playbook") {}
        }
    }
}

/// The signs for the kinds of steps.
enum StepKind {
    static func symbol(_ kind: String) -> String {
        ["package": "shippingbox", "service": "gearshape", "file": "doc", "updates": "arrow.down.circle", "restart": "arrow.clockwise", "wait": "clock", "ask": "bubble.left", "command": "bolt"][kind] ?? "circle"
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct HomeView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        Page {
            PageHeader(title: model.headline, subtitle: model.subline)
            Stage {
                Rack(servers: model.visibleServers, insights: model.visibleInsights, open: { model.open($0.name) }, act: model.act)
            }
            .animation(.smooth, value: model.visibleServers)
        }
    }
}

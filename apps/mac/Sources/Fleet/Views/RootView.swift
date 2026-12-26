// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

import FleetKit
import SwiftUI

struct RootView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        if model.setup == .ready { main } else { WelcomeView() }
    }

    private var main: some View {
        @Bindable var model = model
        @Bindable var jobs = model.jobs
        return HStack(spacing: 0) {
            if !model.sidebarHidden { Sidebar().frame(width: 252).transition(.move(edge: .leading).combined(with: .opacity)) }
            ZStack {
                // A page keeps its place while a server is open on top of it.
                page.opacity(model.path.isEmpty ? 1 : 0).allowsHitTesting(model.path.isEmpty).accessibilityHidden(!model.path.isEmpty)
                // Every server has a page of its own: nothing of the last one may stay when one follows the other.
                if let name = model.path.last { ServerView(name: name).id(name).transition(.opacity.combined(with: .offset(y: 10))) }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .overlay(alignment: .top) { TopBar() }
            .animation(.smooth(duration: 0.28), value: model.path)
        }
        .background { Backdrop() }
        .ignoresSafeArea(edges: .top)
        .animation(.smooth(duration: 0.28), value: model.sidebarHidden)
        .sheet(isPresented: $model.addingServer) { AddServer().environment(model) }
        .sheet(item: $jobs.question) { JobQuestion(question: $0).environment(model) }
        .alert(model.removing.map { $0.problem == nil ? "Remove \($0.server) from Fleet?" : "The agent on \($0.server) could not be removed" } ?? "",
               isPresented: Binding(get: { model.removing != nil }, set: { if !$0 { model.removing = nil } }), presenting: model.removing) { removal in
            Button(removal.problem == nil ? "Remove" : "Take It off the List", role: .destructive) { model.remove(removal) }
            Button("Cancel", role: .cancel) {}
        } message: { removal in
            Text(removal.problem == nil ? "Fleet removes its agent there and forgets the server. The server itself and everything on it stays as it is." : "Probably the server does not answer. You can take it off the list anyway; the agent then stays on it.")
        }
        .onAppear { model.openTerminal = { openWindow(id: "terminal", value: $0) } }
        .overlay(alignment: .bottom) {
            if let notice = model.notice { NoticeView(notice: notice).padding(.bottom, 24).transition(.move(edge: .bottom).combined(with: .opacity)) }
        }
        .animation(.smooth(duration: 0.3), value: model.notice)
        .overlay {
            if model.paletteOpen {
                ZStack(alignment: .top) {
                    Color.black.opacity(0.28).ignoresSafeArea().onTapGesture { model.paletteOpen = false }
                    Palette().padding(.top, 120)
                }
                .transition(.opacity.combined(with: .scale(scale: 0.98, anchor: .top)))
            }
        }
        .animation(.smooth(duration: 0.2), value: model.paletteOpen)
    }

    @ViewBuilder private var page: some View {
        switch model.page {
        case .home, .group: HomeView()
        case .activity: ActivityView()
        case .updates: UpdatesView()
        case .compare: CompareView()
        case .run: RunView()
        case .playbooks: PlaybooksView()
        case .approvals: ApprovalsView()
        }
    }
}

/// The way back, and what is at hand on every page.
private struct TopBar: View {
    @Environment(AppModel.self) private var model
    var body: some View {
        HStack(spacing: 10) {
            if model.canGoBack {
                Button { model.goBack() } label: { RoundSign(symbol: "chevron.left") }.accessibilityLabel("Back").help("Back (⌘[)").keyboardShortcut("[")
            }
            Spacer()
            JobsButton()
            Button { model.openPalette() } label: { RoundSign(symbol: "magnifyingglass") }.accessibilityLabel("Search").help("Search (⌘K)")
            Button { model.addingServer = true } label: { RoundSign(symbol: "plus") }.accessibilityLabel("Add server").help("Add a server (⌘N)")
        }
        .buttonStyle(.plain).padding(.leading, model.sidebarHidden ? 96 : 28).padding(.trailing, 28).padding(.top, 20)
    }
}

private struct Sidebar: View {
    @Environment(AppModel.self) private var model

    /// How many servers have updates, as far as is known.
    private var behind: Int {
        model.servers.filter { server in
            guard let found = model.jobs.last("check-updates", on: server.name), (found.result.value?.count ?? 0) > 0 else { return false }
            guard let installed = model.jobs.last("install-updates", on: server.name), installed.run.startedAt > found.run.startedAt else { return true }
            return installed.result.state != .done
        }.count
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            row("Overview", "server.rack", .home, Set(model.insights.map(\.server)).subtracting([""]).count, urgent: true)
            row("Activity", "waveform.path.ecg", .activity)
            row("Updates", "arrow.down.circle", .updates, behind)
            row("Compare", "square.on.square", .compare)
            row("Playbooks", "book.closed", .playbooks)
            row("Approvals", "checkmark.circle", .approvals, model.approvals.filter { $0.status == "pending" }.count, urgent: true)
            Text("Groups").font(.system(size: 13, weight: .medium)).foregroundStyle(Ink.text3).padding(.horizontal, 13).padding(.top, 30).padding(.bottom, 6)
            ScrollView {
                VStack(spacing: 4) { ForEach(model.groups, id: \.self) { row($0, "square.stack.3d.up", .group($0)) } }
            }
            .scrollBounceBehavior(.basedOnSize).scrollIndicators(.never)
            HStack(spacing: 11) {
                Light(health: model.online ? .ok : .pending)
                Text(model.online ? "Connected" : "Connecting again").font(.system(size: 13)).foregroundStyle(Ink.text3)
            }
            .padding(.horizontal, 13).padding(.top, 12)
        }
        .padding(.horizontal, 18).padding(.top, 66).padding(.bottom, 22)
    }

    private func row(_ title: String, _ symbol: String, _ page: AppModel.Page, _ count: Int = 0, urgent: Bool = false) -> some View {
        SidebarRow(title: title, symbol: symbol, count: count, urgent: urgent, chosen: model.page == page) { model.show(page) }
    }
}

private struct SidebarRow: View {
    var title, symbol: String
    var count: Int
    var urgent, chosen: Bool
    var action: () -> Void
    @State private var hovering = false

    var body: some View {
        Button(action: action) {
            HStack(spacing: 13) {
                Image(systemName: symbol).font(.system(size: 16, weight: .medium)).foregroundStyle(chosen ? Ink.accent : Ink.text3).frame(width: 22)
                Text(title).font(.system(size: 15, weight: .medium)).foregroundStyle(chosen ? Ink.text : Ink.text2).lineLimit(1)
                Spacer(minLength: 4)
                if count > 0 { Text("\(count)").font(.unit(13, .medium)).foregroundStyle(urgent ? Ink.red : Ink.text3).contentTransition(.numericText()) }
            }
            .padding(.horizontal, 13).frame(height: 42)
            .background(chosen ? Ink.text.opacity(0.085) : hovering ? Ink.text.opacity(0.04) : .clear, in: RoundedRectangle(cornerRadius: 13, style: .continuous))
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain).onHover { hovering = $0 }.accessibilityAddTraits(chosen ? .isSelected : [])
    }
}

private struct NoticeView: View {
    @Environment(AppModel.self) private var model
    var notice: Notice

    var body: some View {
        HStack(spacing: 13) {
            Image(systemName: notice.isProblem ? "exclamationmark.triangle.fill" : "checkmark.circle.fill").font(.system(size: 16)).foregroundStyle(notice.isProblem ? Ink.red : Ink.green)
            VStack(alignment: .leading, spacing: 2) {
                Text(notice.text).font(.system(size: 15, weight: .medium)).textSelection(.enabled)
                if let hint = notice.hint { Text(hint).font(.quiet).foregroundStyle(.secondary).textSelection(.enabled) }
            }
            Button { model.notice = nil } label: { Image(systemName: "xmark").font(.system(size: 10, weight: .bold)) }.buttonStyle(.plain).foregroundStyle(.secondary).accessibilityLabel("Close").padding(.leading, 8)
        }
        .padding(.horizontal, 24).padding(.vertical, 18).frame(maxWidth: 680).fixedSize(horizontal: notice.text.count + (notice.hint?.count ?? 0) < 70, vertical: true)
        .glassEffect(.regular, in: RoundedRectangle(cornerRadius: 24, style: .continuous))
        .shadow(color: .black.opacity(0.25), radius: 20, y: 8)
        .task(id: notice.id) {
            try? await Task.sleep(for: .seconds(notice.isProblem ? 12 : 4))
            if !Task.isCancelled, model.notice?.id == notice.id { model.notice = nil }
        }
    }
}

/// The fleet in the menu bar.
struct MenuBarView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(model.headline).font(.system(size: 17, weight: .semibold)).tracking(-0.3)
            ForEach(model.insights.prefix(5)) { insight in
                HStack(alignment: .firstTextBaseline, spacing: 10) {
                    Light(health: .attention)
                    VStack(alignment: .leading, spacing: 2) {
                        Text(insight.title).font(.system(size: 13, weight: .medium))
                        Text(insight.detail).font(.system(size: 12)).foregroundStyle(.secondary)
                    }
                }
            }
            Divider()
            HStack {
                Button("Open Fleet") { openWindow(id: "main"); NSApp.activate() }.buttonStyle(.pill(.main, 34))
                Spacer()
                Button("Quit") { NSApp.terminate(nil) }.buttonStyle(.pill(.soft, 34))
            }
        }
        .padding(18).frame(width: 330)
    }
}

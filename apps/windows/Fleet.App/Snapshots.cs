// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Runtime.InteropServices;
using Fleet.App.Views;
using Fleet.Core.Books;
using Microsoft.Graphics.Canvas;
using Microsoft.UI.Windowing;
using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Controls.Primitives;
using Microsoft.UI.Xaml.Media;
using Windows.Graphics;
using Windows.Graphics.DirectX;

namespace Fleet.App;

/// <summary>Pictures of every screen, for reviews on the build machine: FLEET_SNAPSHOTS=folder FleetApp.exe</summary>
internal static class Snapshots
{
    /// <summary>What is on the screen, for when something goes wrong.</summary>
    internal static string Scene { get; private set { field = value; Console.WriteLine(value); } } = "";

    public static async void Take(MainWindow window, string folder)
    {
        try
        {
            Stand(window, 1440, 940);
            var model = window.Model;
            await Task.Delay(2500);
            var jobs = model.Jobs;
            void Pick(string page, params string[] servers) { window.Go(page); model.Mark(servers); }
            var again = Environment.GetEnvironmentVariable("FLEET_SNAPSHOTS_AGAIN");
            // With large letters there is less room on the display.
            void Full() => Stand(window, again is null ? 1440 : 1240, again is null ? 940 : 690);
            var scenes = new (string Name, bool Dark, Func<Task> Prepare)[]
            {
                ("1-overview", true, () => Do(() => window.Go("home"))),
                ("1a-overview-else", true, () => Do(() => (window.Page as OverviewPage)?.TellElse(true))),
                ("1b-overview-picked", true, () => Do(() => { (window.Page as OverviewPage)?.TellElse(false); Pick("home", "db-01"); })),
                ("1c-overview-lost", true, () => Do(() => Pick("home", "backup-01"))),
                ("1d-servers", true, () => Do(() => window.Go("servers"))),
                ("1d0-server-picked", true, () => Do(() => Pick("servers", "db-01"))),
                ("1d1-two-picked", true, () => Do(() => Pick("servers", "web-01", "web-02"))),
                ("1e-servers-filter", true, () => Do(() => { model.Mark([]); (window.Page as ServersPage)?.Filter("web"); })),
                ("1f-servers-sorted", true, () => Do(() => { (window.Page as ServersPage)?.Filter(""); (window.Page as ServersPage)?.Servers.Head.Sort("disk"); })),
                ("1g-servers-several", true, () => Do(() => { (window.Page as ServersPage)?.Servers.Head.Sort("name"); model.Mark(["web-01", "web-02", "web-03"]); })),
                ("1h-servers-problems", true, () => Do(() => window.Go("servers:problems"))),
                ("1i-group", true, () => Do(() => window.Go("group:Staging"))),
                ("1i2-servers-menu", true, () => Do(() => { window.Go("servers"); (window.Page as ServersPage)?.OpenLook(); })),
                ("1i3-servers-whole", true, () => Do(() => { Hidden(window); (window.Page as ServersPage)?.AsWhole(true); })),
                ("1l-group", true, () => Do(() => { (window.Page as ServersPage)?.AsWhole(false); window.Go("group:Production"); })),
                ("1m-new-group", true, () => Do(() => window.NewGroup(["web-01", "web-02"]))),
                ("1n-change-group", true, async () => { await Closed(window); window.EditGroup("Production"); }),
                ("1o-change-group-light", false, async () => { await Closed(window); window.EditGroup("Storage"); }),
                ("1p-tags", true, async () => { await Closed(window); window.EditTags("db-01"); }),
                ("1q-group-of-a-server", true, async () => { await Closed(window); ServerMenu.For(window, ["db-01"]).ShowAt(window.Page); }),
                ("1u-no-group", true, () => Do(() => { Hidden(window); window.Go("group:" + GroupTag.Without); })),
                ("1u2-new-server", true, () => Do(() => { window.Go("group:Staging"); window.AddServer(); })),
                ("1u3-new-server-new-group", true, () => Do(() => { var dialog = window.open as AddServerDialog; dialog?.Fill("mail-01", "mail-01.example.com"); dialog?.Group.Pretend(GroupChoice.New, "Mail"); dialog?.Unfold(); })),
                ("1u4-new-server-new-group-light", false, () => Do(() => { })),
                ("1u5-new-server-smallest", true, () => Do(() => Stand(window, 560, 490))),
                ("1v-configuration", true, async () => { await Closed(window); Full(); window.Go("servers"); window.Configure("web-01"); }),
                ("1v2-configuration-light", false, () => Do(() => { })),
                ("1v3-no-answer", true, async () => { if (window.open is ConfigurationDialog dialog) { await dialog.Pretend(port: 2300); await dialog.Press(); } }),
                ("1v4-another-server", true, async () => { if (window.open is ConfigurationDialog dialog) { await dialog.Pretend(Demo.Address("web-02"), 2222); await dialog.Press(); } }),
                ("1v5-configuration-smallest", true, async () => { await Closed(window); Stand(window, 560, 490); window.Configure("web-01"); }),
                ("1v6-set-up-again", true, async () => { Full(); await Renew(window); }),
                ("1v7-set-up-again-light", false, () => Do(() => (window.open as SetupDialog)?.Pretend(2300))),
                ("1v8-calls-home", true, async () => { await Closed(window); model.Pretend([.. Demo.Servers.Select(s => s.Name == "stage-01" ? s with { CallsHome = true } : s)]); window.Configure("stage-01"); }),
                ("1w-servers-smallest", true, async () => { await Closed(window); model.Pretend(Demo.Servers); Stand(window, 560, 490); window.Go("servers"); }),
                ("1w2-servers-smallest-light", false, () => Do(() => { })),
                ("1w3-server-smallest", true, () => Server(window, "web-01")),
                ("1r-things", true, () => Do(() => { Full(); window.Go("home"); (window.Page as OverviewPage)?.ShowRest(null, null); })),
                ("1s-connect", true, () => Do(() => { (window.Page as OverviewPage)?.ShowRest(null, null); window.Go("connect"); })),
                ("1s2-protect", true, () => Do(() => window.Go("protect"))),
                ("1s3-automate-light", false, () => Do(() => window.Go("automate"))),
                ("1s4-everything", true, () => Do(() => window.Go("everything"))),
                ("1s5-tall", true, () => Do(() => { window.Go("home"); Stand(window, 1300, 1040); })),
                ("1s6-only-signs", true, () => Do(() => { Full(); window.OpenPane(false); window.Go("maintain"); })),
                ("1k-there", true, async () =>
                {
                    // The page before is gone at once, and only the new one fades in.
                    window.OpenPane(true);
                    window.Go("activity");
                    await Task.Delay(900);
                    window.Go("updates");
                    await Task.Delay(130);
                    await Shoot(window.Handle, Path.Combine(folder, $"1j-between{again}.png"));
                }),
                ("1t-two-servers", true, () => Do(() => window.OpenBoth("web-01", "web-02"))),
                ("1t2-two-services", true, () => Do(() => (window.Page as PairPage)?.Turn(Part.Services))),
                ("1t3-two-files", true, () => Do(() => (window.Page as PairPage)?.Turn(Part.Files))),
                ("1t4-two-logs", true, () => Do(() => (window.Page as PairPage)?.Turn(Part.Logs))),
                ("1t5-two-servers-light", false, () => Do(() => { (window.Page as PairPage)?.Turn(Part.Summary); window.OpenBoth("db-01", "web-01"); })),
                ("1t6-two-networks-light", false, () => Do(() => (window.Page as PairPage)?.Turn(Part.Network))),
                ("1t7-two-folders", true, () => Do(() => window.OpenFolders("web-01", "web-02"))),
                ("2-server", true, async () => { if (window.Page is FilesPage) View(window).Toggle(); await Server(window, "db-01"); }),
                ("2a-server-more", true, () => Do(() => (window.Page as ServerPage)?.TellMore(true))),
                ("2b-files", true, () => { (window.Page as ServerPage)?.TellMore(false); return Server(window, "db-01", Part.Files); }),
                ("2b2-read-a-file", true, () => Do(() => _ = window.Present(ReaderDialog.Pretend("db-01", Sample, SampleText, null)))),
                ("2b3-change-a-file", true, async () => { await Closed(window); _ = window.Present(ReaderDialog.Pretend("db-01", Sample, SampleText, SampleText + "one more line")); }),
                ("2b4-change-a-file-light", false, () => Do(() => { })),
                ("2c-network", true, async () => { await Closed(window); await Server(window, "db-01", Part.Network); }),
                ("2d-services", true, () => Server(window, "db-01", Part.Services)),
                ("2e-logs", true, () => Server(window, "db-01", Part.Logs)),
                ("2f-windows-server", true, () => Server(window, "stage-win")),
                ("3-activity", true, () => Do(() => window.Go("activity"))),
                ("3b-activity-load", true, () => Do(() => { (window.Page as ActivityPage)?.ShowLoad(true); (window.Page as ActivityPage)?.Only("Deploy", "web-01"); Choose(window); })),
                ("4-updates", true, () => Do(() => { (window.Page as ActivityPage)?.Only("", ""); (window.Page as ActivityPage)?.ShowLoad(false); window.Go("updates"); })),
                ("4a-update-picked", true, () => Do(() => Choose(window))),
                ("4a1-health", true, () => Do(() => window.Go("health"))),
                ("4a2-watched", true, () => Do(() => window.Go("watched"))),
                ("4a3-backups", true, () => Do(() => window.Go("backups"))),
                ("4a4-notices", true, () => Do(() => window.Go("notices"))),
                ("4a5-helpers", true, () => Do(() => window.Go("helpers"))),
                ("4b-compare", true, () => Do(() => window.Go("compare"))),
                ("4c-run", true, () => Do(() => window.Go("run"))),
                ("4d-answers", true, () => Do(() => model.Runner.Pretend("uname -r", new(["web-01", "web-02"], "ok", 0, "6.14.0"), new(["web-03"], "ok", 0, "6.12.0"), new(["db-01"], "failed", 127, "sh: uname: not found")))),
                ("4e-files", true, () => Files(window, "web-01", "/srv/shop")),
                ("4e2-files-preview", true, async () => { View(window).TogglePreview(); await Files(window, "web-01", "/srv/shop", "index.html"); }),
                ("4e3-files-rename", true, async () => { View(window).TogglePreview(); await Files(window, "web-01", "/srv/shop", "shop.css"); View(window).Panels.Active.Rename(); }),
                ("4f-files-both", true, async () => { await Files(window, "web-01", "/srv/shop", "index.html", "shop.css"); View(window).Beside("", DemoFiles.Home + @"\Desktop\site"); }),
                ("4f2-this-pc", true, async () => { View(window).Toggle(); await Files(window, "", ""); View(window).Places!.Unfold("db-01"); }),
                ("4f3-files-icons", true, async () => { View(window).Look("icons"); await Files(window, "", DemoFiles.Home + @"\Desktop\site\images", "logo.png"); }),
                ("4f4-files-list", true, async () => { View(window).Look("list"); await Files(window, "db-01", "/var/log/postgresql"); }),
                ("4f5-files-taken", true, async () => { View(window).Look("details"); await Files(window, "web-01", "/srv/shop"); _ = model.Moving.Bring("", [.. (await DemoList(DemoFiles.Home + @"\Desktop\site"))], "web-01", "/srv/shop", false); }),
                ("4f6-files-properties", true, async () => { await Closed(window); await Files(window, "web-01", "/srv/shop", "index.html"); View(window).Panels.Active.ShowProperties(); }),
                ("4f7-files-on-their-way", true, async () => { await Closed(window); await Files(window, "db-01", "/var/log/postgresql", "postgresql-2026-12-25.log", "postgresql-2026-12-24.log"); _ = model.Moving.Bring("db-01", View(window).Panels.Active.Chosen, "backup-02", "/srv", false); }),
                ("4f8-files-windows", true, () => Files(window, "stage-win", @"C:\inetpub\logs\LogFiles")),
                ("4h-files-light", false, async () => { foreach (var job in model.Moving.Jobs.ToList()) job.Stop(); View(window).TogglePreview(); await Files(window, "web-01", "/srv/shop", "robots.txt"); }),
                ("4h2-files-icons-light", false, async () => { View(window).TogglePreview(); View(window).Look("icons"); await Files(window, "", DemoFiles.Home + @"\Documents"); }),
                ("4h3-files-taken-light", false, async () => { View(window).Look("details"); await Files(window, "web-01", "/srv/shop"); _ = model.Moving.Bring("", [.. (await DemoList(DemoFiles.Home + @"\Desktop\site"))], "web-01", "/srv/shop", false); }),
                ("4h4-files-both-light", false, async () => { await Closed(window); await Files(window, "web-01", "/srv/shop"); View(window).Beside("", DemoFiles.Home + @"\Desktop\site"); }),
                ("5-books", true, () => Do(() => { window.Preferences.Playbooks = "fleet"; window.Go("playbooks"); })),
                ("5a-book-picked", true, () => Do(() => Choose(window))),
                ("5a2-folders", true, () => Do(() => (window.Page as PlaybooksPage)?.ShowFolders())),
                ("5b-new", true, () => Do(() => (window.Page as PlaybooksPage)?.Make())),
                ("5c-book", true, () => Do(() => window.OpenBook(model.Books, "/fleet/playbooks/a-web-server.yaml"))),
                ("5d-asking", true, () => Do(() => window.OpenRun("ask"))),
                ("5e-run", true, () => Do(() => { if (model.Books.Run is { } run) model.Books.Answer(run, true); })),
                ("5f-editor", true, () => Do(() => { model.Books.Create("My web server", ""); window.ShowBook(model.Books); })),
                ("5g-step", true, () => Do(() => Fill(window))),
                ("5g2-settings", true, () => Do(() => (window.Page as BookPage)?.Editor?.Settle(own: true))),
                ("5h-problem", true, () => Do(() => { var editor = (window.Page as BookPage)?.Editor; editor?.Add("wait"); editor?.ShowProblems(); })),
                ("5i-ansible", true, () => Do(() => { model.Books.Discard(); model.Books.Delete(); window.Preferences.Playbooks = "ansible"; window.Go("playbooks"); })),
                ("5i2-ansible-picked", true, () => Do(() => Choose(window))),
                ("5j-ansible-book", true, () => Do(() => window.OpenBook(model.Playbooks, "/a/patch-debian.yml"))),
                ("5k-run-of-many", true, () => Do(() => { model.Playbooks.Show(Demo.Library, Demo.RunOn(14)); (window.Page as BookPage)?.ShowRun(); })),
                ("5l-run-of-one", true, () => Do(() => { model.Playbooks.Show(Demo.Library, Demo.RunOn(1)); (window.Page as BookPage)?.ShowRun(); })),
                ("30-tunnels", true, () => Do(() => window.Go("tunnels"))),
                ("30a-tunnel-picked", true, () => Do(() => Choose(window))),
                ("30b-new-tunnel", true, () => Do(() => window.Go("tunnel:db-01"))),
                ("30d-no-tunnel", true, () => Do(() => { model.Pretend([.. Demo.Servers.Select(s => s.Name == "stage-01" ? s with { CallsHome = true } : s)]); window.Go("tunnel:stage-01"); })),
                ("30e-critical", true, () => Do(() => { model.Judge(new(new(50, 80), new(50, 70), new(80, 90), 6)); window.Go("servers"); })),
                ("31-schedules", true, () => Do(() => { model.Pretend(Demo.Servers); model.Judge(Demo.Limits); window.Go("schedules"); })),
                ("31a-schedule-picked", true, () => Do(() => Choose(window))),
                ("31b-new-schedule", true, () => Do(() => (window.Page as IPart)?.Make())),
                ("31c-jobs", true, () => Do(() => { window.Go("jobs"); Choose(window); })),
                ("31d-new-job", true, () => Do(() => (window.Page as IPart)?.Make())),
                ("32-access", true, () => Do(() => window.Go("access"))),
                ("32a-access-picked", true, () => Do(() => Choose(window))),
                ("32b-new-access", true, () => Do(() => (window.Page as IPart)?.Make())),
                ("32c-token", true, () => Do(() => (window.open as NewAccessDialog)?.Pretend("Mira"))),
                ("33-secrets", true, async () => { await Closed(window); window.Go("secrets"); }),
                ("33b-new-secret", true, () => Do(() => (window.Page as IPart)?.Make())),
                ("33c-rules", true, () => Do(() => window.Go("rules"))),
                ("33c2-try-a-command", true, () => Do(() => (window.Page as RulesView)?.Try(true))),
                ("33d-keys", true, () => Do(() => window.Go("keys"))),
                ("33d2-key-details", true, () => Do(() => (window.Page as KeysView)?.Tell(true))),
                ("33e-new-key", true, () => Do(() => _ = window.Present(new KeyDialog(isMove: false)))),
                ("33f-log", true, async () => { await Closed(window); window.Go("log"); Choose(window); }),
                ("34-guard", true, () => Do(() => { window.Go("home"); model.Features.Show(withGuards: true); })),
                ("34b-new-guard", true, () => Do(() => _ = window.Present(new GuardDialog("db-01")))),
                ("34c-guard-light", false, async () => { await Closed(window); }),
                ("35-network", true, async () => { await Closed(window); model.Features.Show(withGuards: false); await Server(window, "db-01", Part.Network); }),
                ("35b-open-port", true, () => Do(() => _ = window.Present(new PortDialog("db-01", true, () => { })))),
                ("35c-health", true, async () => { await Closed(window); await Server(window, "db-01", Part.Health); }),
                ("35d-changed", true, () => Server(window, "web-01", Part.Changes)),
                ("35d2-content-only", true, () => Do(() => Choose(window, "/etc/ssh/sshd_config"))),
                ("35e-watch", true, () => Do(() => _ = window.Present(new WatchDialog("web-01", ["/etc/nginx/conf.d/shop.conf"])))),
                ("36-machines", true, async () => { await Closed(window); window.Go("servers"); (window.Page as ServersPage)?.AsMachines(true); }),
                ("36b-same", true, () => Do(() => { (window.Page as ServersPage)?.AsMachines(false); window.Go("files"); (window.Page as FilesPage)?.Same(true); Choose(window); })),
                ("36c-new-sync", true, () => Do(() => _ = window.Present(new SyncDialog(@"C:\Users\ada\site", "web-01", "/srv/site")))),
                ("36d-compare", true, async () => { await Closed(window); (window.Page as FilesPage)?.Same(false); (window.Page as FilesPage)?.Compare(); }),
                ("35f-network-light", false, async () => { await Closed(window); await Server(window, "db-01", Part.Network); }),
                ("35g-changed-light", false, () => Server(window, "web-01", Part.Changes)),
                ("30c-tunnels-light", false, () => Do(() => { model.Features.Show(withGuards: false); window.Go("tunnels"); })),
                ("31e-schedules-light", false, () => Do(() => window.Go("schedules"))),
                ("32d-access-light", false, () => Do(() => window.Go("access"))),
                ("38b2-new-place-light", false, () => Do(() => _ = window.Present(new NoticeDialog(null, model.Features.Notices?.Events ?? [])))),
                ("33g2-no-shells-light", false, async () => { await Closed(window); window.Go("terminal"); if (window.Page is TerminalPage page) page.PretendsRules = true; }),
                ("33g-rules-light", false, () => Do(() => { if (window.Page is TerminalPage page) page.PretendsRules = false; window.Go("rules"); })),
                ("33h-log-light", false, () => Do(() => window.Go("log"))),
                ("37-scripts", true, () => Do(() => window.Go("scripts"))),
                ("37a-script-picked", true, () => Do(() => Choose(window))),
                ("37b-new-script", true, () => Do(() => (window.Page as IPart)?.Make())),
                ("37c-templates", true, () => Do(() => window.Go("templates"))),
                ("37d-template-plan", true, () => Do(() => { window.Go("templates"); Choose(window); (window.Page as TemplatesView)?.Pretend("stage-01"); })),
                ("37e-change-template", true, () => Do(() => (window.Page as TemplatesView)?.Edit("web"))),
                ("38-notifications", true, () => Do(() => window.Go("settings:notifications"))),
                ("38b-new-place", true, () => Do(() => _ = window.Present(new NoticeDialog(null, DemoFeatures.Notices.Events!)))),
                ("38c-warnings", true, async () => { await Closed(window); window.Go("settings:warnings"); }),
                ("38d-backup", true, () => Do(() => window.Go("settings:backup"))),
                ("38e-updates", true, () => Do(() => window.Go("settings:updates"))),
                ("38f-helpers", true, () => Do(() => window.Go("settings:helpers"))),
                ("38g-fleet", true, () => Do(() => window.Go("settings:fleet"))),
                ("38h-fleet-light", false, () => Do(() => window.Go("settings:fleet"))),
                ("38i-notifications-light", false, () => Do(() => window.Go("settings:notifications"))),
                ("38j-backup-light", false, () => Do(() => window.Go("settings:backup"))),
                ("37f-scripts-light", false, () => Do(() => window.Go("scripts"))),
                ("37g-templates-light", false, () => Do(() => window.Go("templates"))),
                ("39-firewall", true, async () => { await Closed(window); window.Go("home"); window.AddServer(); await Task.Delay(500); (window.open as AddServerDialog)?.Pretend(withCode: false); }),
                ("39b-code", true, () => Do(() => (window.open as AddServerDialog)?.Pretend(withCode: true))),
                ("39c-code-light", false, () => Do(() => { })),
                ("39d-agents", true, async () => { await Closed(window); jobs.Show(Demo.Offers, [.. Demo.Jobs.Where(j => j.Task != "install-updates")]); window.Go("updates"); }),
                ("39e-updating-agents", true, () => Do(() => (window.Page as UpdatesPage)?.Agents.Pretend(new Step { Stage = "agents", StateName = "running", Summary = "Updating backup-02", Done = 0, Total = 1 }))),
                ("6-search", true, async () => { jobs.Show(Demo.Offers, Demo.Jobs); await Closed(window); window.Go("home"); window.Find("db"); }),
                ("7-overview-light", false, () => Do(() => { window.EndSearch(); model.Playbooks.Show(Demo.Library, Demo.Run); window.Go("home"); })),
                ("7b-overview-picked-light", false, () => Do(() => model.Mark(["db-01"]))),
                ("7c-servers-light", false, () => Do(() => window.Go("servers"))),
                ("7c2-server-picked-light", false, () => Do(() => Pick("servers", "db-01"))),
                ("7d-terminal-light", false, () => Do(() => window.Go("terminal"))),
                ("7e-health-light", false, () => Do(() => window.Go("health"))),
                ("7f-watched-light", false, () => Do(() => window.Go("watched"))),
                ("7g-group-light", false, () => Do(() => window.Go("group:Staging"))),
                ("8-updates-light", false, () => Do(() => { window.Go("updates"); })),
                ("8b-marked", false, () => Do(() => Pick("home", "web-01", "web-02", "web-03"))),
                ("8c-question", false, () => Do(() => jobs.Ask("service", ["web-01", "web-02", "web-03"], ("action", "restart")))),
                ("8d-jobs", true, () => Do(() => { window.open?.Hide(); model.Mark([]); window.ShowJobs(); })),
                ("8e-restart", true, () => Do(() => { window.HideJobs(); jobs.Ask("restart", ["db-01"]); })),
                ("8e2-command", true, async () => { await Task.Delay(500); (window.open as JobDialog)?.Unfold(); }),
                ("9-server-light", false, () => { window.open?.Hide(); return Server(window, "db-01"); }),
                ("9a-server-more-light", false, () => Do(() => (window.Page as ServerPage)?.TellMore(true))),
                ("9b-compare-light", false, () => Do(() => window.Go("compare"))),
                ("10-welcome", true, () => Do(() => model.Setup = new(SetupKind.Missing))),
                ("10b-winget", true, () => Do(() => model.Setup = new(SetupKind.TooOld, WinGet.Upgrade))),
                ("11-installing", true, () => Do(() => model.Setup = new(SetupKind.Installing, "", 1))),
                ("11b-ready", true, () => Do(() => model.Setup = new(SetupKind.Fresh))),
                ("12-approvals-light", false, () => Do(() => { model.Setup = new(SetupKind.Ready); window.Go("approvals"); })),
                ("12b-approvals", true, () => Do(() => window.Go("approvals"))),
                ("12c-approval-of-a-playbook", true, () => Do(() => (window.Page as ApprovalsPage)?.Pick("5"))),
                ("13-settings", true, () => Do(() => window.Go("settings:general"))),
                ("16-activity-light", false, () => Do(() => window.Go("activity"))),
                ("17-books-light", false, () => Do(() => { window.Preferences.Playbooks = "fleet"; window.Go("playbooks"); })),
                ("17a-book-picked-light", false, () => Do(() => Choose(window))),
                ("17b-book-light", false, () => Do(() => window.OpenBook(model.Books, "/fleet/playbooks/release-the-shop.yaml"))),
                ("17c-editor-light", false, () => Do(() => { model.Books.Edit(); (window.Page as BookPage)?.Editor?.Open(1); })),
                ("17c2-settings-light", false, () => Do(() => (window.Page as BookPage)?.Editor?.Settle(own: false))),
                ("17d-files-light", false, () => Do(() => { model.Books.Discard(); window.Go("files"); })),
                ("18-zoomed", true, () => Do(() => { window.Go("home"); window.Zoom(1); window.Zoom(1); window.Zoom(1); })),
                ("19-group-problem", true, () => Do(() => { window.Zoom(0); window.Go("group:Staging"); model.Notice = new("backup-01 did not answer: connection refused", "Check that it is switched on and that its agent runs.", IsProblem: true); })),
                ("14-many", true, () => Do(() => { model.Notice = null; model.Pretend(Demo.Crowd()); window.Go("servers"); (window.Page as ServersPage)?.Filter(""); })),
                ("14b-overview-many", true, () => Do(() => window.Go("home"))),
                ("14c-none", true, () => Do(() => model.Pretend([]))),
                ("20-small", true, () => Do(() => { model.Pretend(Demo.Servers); window.Go("home"); Stand(window, 1000, 700); })),
                ("20a-small-picked", true, () => Do(() => model.Mark(["db-01"]))),
                ("20b-smallest", true, () => Do(() => Stand(window, 560, 490))),
                ("21-small-server", true, () => { Stand(window, 1000, 700); return Server(window, "db-01"); }),
                ("21a-small-server-more", true, () => Do(() => (window.Page as ServerPage)?.TellMore(true))),
                ("21b-small-server-more-light", false, () => Do(() => { })),
                ("22-add-server", true, () => Do(() => { (window.Page as ServerPage)?.TellMore(false); Full(); window.Go("home"); window.AddServer(); })),
                ("22b-adding", true, () => Do(() => (window.open as AddServerDialog)?.Pretend())),
            };
            // A few of them again with other settings of the display, see scripts/pictures.ps1.
            if (again is not null)
            {
                Stand(window, 1240, 690);
                scenes = [.. scenes.Where(s => s.Name is "1-overview" or "1a-overview-else" or "1b-overview-picked" or "1d0-server-picked" or "1l-group" or "1s-connect" or "1t-two-servers" or "1t3-two-files" or "1s4-everything" or "1s6-only-signs" or "1k-there" or "1m-new-group" or "1u2-new-server" or "1v-configuration" or "1v5-configuration-smallest" or "1w-servers-smallest" or "1n-change-group" or "1p-tags" or "2b3-change-a-file" or "4a1-health" or "4a2-watched" or "4a3-backups" or "2a-server-more" or "4a-update-picked" or "1d-servers" or "2-server" or "2b-files" or "2d-services" or "3-activity" or "4-updates" or "4b-compare" or "4e-files" or "4e2-files-preview" or "4e3-files-rename" or "4f3-files-icons" or "4f4-files-list" or "4h4-files-both-light" or "4d-answers" or "5-books" or "5d-asking" or "5e-run" or "5g-step" or "12b-approvals" or "13-settings" or "30-tunnels" or "31-schedules" or "32-access" or "33c-rules" or "34-guard" or "35-network" or "35d-changed" or "37-scripts" or "37d-template-plan" or "38-notifications" or "38b-new-place" or "38c-warnings" or "38d-backup" or "38g-fleet" or "39-firewall" or "39b-code" or "39d-agents" or "7-overview-light" or "8b-marked" or "8c-question" or "9-server-light")];
            }
            // The parts of it can be made side by side. Each begins with a scene that needs none before it.
            var part = Environment.GetEnvironmentVariable("FLEET_SNAPSHOTS_PART") ?? "";
            string[] begins = ["1-overview", "4-updates", "31-schedules", "38-notifications"];
            if (part.StartsWith("scenes-", StringComparison.Ordinal))
            {
                var which = part[^1] - '1';
                int Of(string name) => scenes.Index().First(s => s.Item.Name == name).Index;
                scenes = scenes[Of(begins[which])..(which + 1 < begins.Length ? Of(begins[which + 1]) : scenes.Length)];
            }
            else if (part.Length > 0) scenes = [];
            var silent = new SortedSet<string>();
            await Quick(window, silent);
            foreach (var (name, dark, prepare) in scenes)
            {
                Scene = $"before {name}";
                window.Preferences.Theme = dark ? "dark" : "light";
                window.ApplyTheme();
                // Of the few that are made again not all follow on what was there before.
                if (again is not null && name != "39b-code") await Closed(window);
                await prepare();
                Scene = $"at {name}";
                await Task.Delay(900);
                // On a busy machine a dialog takes longer.
                var isLate = false;
                for (var i = 0; i < 50 && window.open is { } dialog && !(dialog.IsLoaded && dialog.ActualHeight > 0); i++) { isLate = true; await Task.Delay(100); }
                if (isLate || window.open is not null) await Task.Delay(500);
                await Settle(window);
                await Shoot(window.Handle, Path.Combine(folder, name + again + ".png"), name, silent, Icons(window), (picture, frame) => RowsInSight.Judge(window, picture, frame, name, silent));
                Listen(window.Content, name, silent);
                Scene = $"after {name}";
                if (scenes.Index().First(s => s.Item.Name == name).Index % 8 == 0)
                {
                    using var self = System.Diagnostics.Process.GetCurrentProcess();
                    Console.WriteLine($"note {self.PrivateMemorySize64 >> 20} MB, {self.HandleCount} handles, {Native.GetGuiResources(self.Handle, 0)} GDI and {Native.GetGuiResources(self.Handle, 1)} window objects, {self.Threads.Count} threads");
                }
                await Readable(window, name, dark, silent);
            }
            window.open?.Hide();
            await Task.Delay(600);
            if (part is "" or "use") { await Alive(window, silent); await Registered(window, silent); }
            if (part is "" or "sizes") if (!Controls.Paint.HighContrast) await Sizes(window, silent, again is null ? folder : null);
            if (part is "" or "use") if (!Controls.Paint.HighContrast) await Evening(window, silent);
            Console.WriteLine($"note {RowsInSight.Seen} lines of lists were looked at in the pictures");
            Console.WriteLine(silent.Count == 0 ? "ok   a screen reader has a name for everything one can reach" : $"BAD  not as it should be: {string.Join("; ", silent)}");
            if (again is not null || part is not ("" or "use")) Native.End(silent.Count > 0 ? 1 : 0);
            foreach (var light in new[] { false, true })
            {
                window.Preferences.Theme = light ? "light" : "dark";
                window.ApplyTheme();
                if (!light) { window.OpenTerminal("web-01"); window.OpenTerminal("db-01"); }
                await window.Terminals!.Panel("db-01")!.Size().WaitAsync(TimeSpan.FromSeconds(90));
                await Task.Delay(1200);
                await Shoot(window.Handle, Path.Combine(folder, light ? "15b-terminal-light.png" : "15-terminal.png"));
                window.Terminals!.Tell(!light);
                await Task.Delay(500);
                if (!light) await Shoot(window.Handle, Path.Combine(folder, "15a-terminal-about.png"));
            }
            foreach (var light in new[] { false, true })
            {
                window.Preferences.Theme = light ? "light" : "dark";
                window.ApplyTheme();
                // The same one again when it is there, and beside it one of another server.
                window.OpenFloating("db-01");
                if (light) window.OpenFloating("web-02");
                foreach (var floating in window.Floats) await floating.Panel.Size().WaitAsync(TimeSpan.FromSeconds(90));
                await Task.Delay(1500);
                await Shoot(window.Handle, Path.Combine(folder, light ? "15d-floating-light.png" : "15c-floating.png"));
                // The main window stands in front of everything for the pictures, but not of this one.
                if (window.AppWindow.Presenter is OverlappedPresenter over) over.IsAlwaysOnTop = false;
                await Task.Delay(300);
                // As when somebody asks for it again while it is behind the main window.
                window.Activate();
                await Task.Delay(200);
                window.OpenFloating("db-01");
                for (var i = 0; i < 20 && !window.Floats[0].IsSeen; i++) await Task.Delay(100);
                if (!window.Floats[0].IsSeen) { silent.Add("floating"); Console.WriteLine("BAD  a floating terminal that is asked for again stays behind the main window"); }
                await Task.Delay(400);
                await Shoot(WinRT.Interop.WindowNative.GetWindowHandle(window.Floats[0]), Path.Combine(folder, light ? "15f-floating-alone-light.png" : "15e-floating-alone.png"));
                if (window.Floats.Count != (light ? 2 : 1) || window.Floats[0].Words != "db-01, Production" || window.Floats[0].AppWindow.Title != "db-01, Production") { silent.Add("floating"); Console.WriteLine($"BAD  floating terminals: {string.Join("; ", window.Floats.Select(f => $"{f.AppWindow.Title} / {f.Words}"))}"); }
            }
            // Each of them has a switch of its own that holds it in front.
            if (window.Floats is [var one, var two])
            {
                void Front(string when, bool ofOne, bool ofTwo) { if ((one.IsInFront, two.IsInFront) != (ofOne, ofTwo)) { silent.Add("in front"); Console.WriteLine($"BAD  {when} {one.Server} is {(one.IsInFront ? "in front" : "as usual")} and {two.Server} {(two.IsInFront ? "in front" : "as usual")}"); } }
                Front("at first", false, false);
                two.Hold(true);
                Front("with the switch of the other", false, true);
                two.Hold(false);
                one.Hold(true);
                Front("with its own switch", true, false);
                await Task.Delay(300);
                await Shoot(WinRT.Interop.WindowNative.GetWindowHandle(one), Path.Combine(folder, "15h-floating-in-front-light.png"));
                one.Close();
                window.OpenFloating("db-01");
                if (window.Floats.FirstOrDefault(f => f.Server == "db-01") is not { IsInFront: true } again2) { silent.Add("in front"); Console.WriteLine("BAD  it is forgotten that a terminal stays in front"); }
                else { again2.Hold(false); if (again2.IsInFront) { silent.Add("in front"); Console.WriteLine("BAD  a terminal cannot go behind the others again"); } }
            }
            else { silent.Add("floating"); Console.WriteLine($"BAD  there are {window.Floats.Count} floating terminals"); }
            _ = window.CloseFloats();
            Stand(window, 1440, 940);
            await Task.Delay(500);
            if (window.Floats.Count > 0) { silent.Add("floating"); Console.WriteLine("BAD  a floating terminal is left"); }
            window.OpenTerminals("web-01", "db-01");
            await Task.Delay(1500);
            if (window.Terminals!.Seen != ("web-01", "db-01")) { silent.Add("terminals"); Console.WriteLine($"BAD  two terminals are {window.Terminals.Seen}"); }
            await Shoot(window.Handle, Path.Combine(folder, "15g-two-terminals.png"));
            // Three tabs at the left, in a large window and in small ones: each row has its whole width, and the tools are at the right end above both.
            for (var i = 0; i < 3 && window.Terminals.Shown.Rows[0].TabItems.Count < 3; i++) { window.Terminals.WorkIn(window.Terminals.Shown.Rows[0]); window.OpenTerminal("web-02"); }
            foreach (var width in new[] { 1440, 900, 640 })
            {
                Stand(window, width, 700);
                await Task.Delay(900);
                await Shoot(window.Handle, Path.Combine(folder, $"15i-two-terminals-{width}.png"));
                Windows.Foundation.Rect Place(FrameworkElement item) => item.TransformToVisual(window.Terminals).TransformBounds(new(0, 0, item.ActualWidth, item.ActualHeight));
                var (rows, tools) = window.Terminals.Shown;
                Windows.Foundation.Rect left = Place(rows[0]), right = Place(rows[1]), above = Place(tools);
                var words = Shown<TextBlock>(tools, t => t.Text == TerminalWindow.Called) is not null;
                List<Windows.Foundation.Rect> heads = [.. rows[0].TabItems.OfType<TabViewItem>().Select(Place)];
                if (above.Bottom > Math.Min(left.Top, right.Top) + 1 || Math.Abs(above.Right - window.Terminals.ActualWidth) > 12 || !words || width == 1440 && heads.Any(h => h.Left < left.Left - 1 || h.Right > left.Right + 1 || h.Width < 90))
                {
                    silent.Add("terminals");
                    Console.WriteLine($"BAD  at {width} the tools are at {above}, the rows at {left} and {right}, their tabs at {string.Join("; ", heads)}, words {words}");
                }
            }
            Stand(window, 1440, 940);
            window.Preferences.Theme = "dark";
            window.ApplyTheme();
            var tray = new TrayWindow(window);
            tray.Toggle();
            await Task.Delay(1200);
            await Shoot(WinRT.Interop.WindowNative.GetWindowHandle(tray), Path.Combine(folder, "23-tray.png"));
            Native.End(silent.Count > 0 ? 1 : 0);
        }
        catch (Exception problem)
        {
            Log.Write("pictures", problem);
            Native.End(1);
        }
    }

    /// <summary>Picking, sorting and changing the page answer at once, also with 300 servers.</summary>
    private static async Task Quick(MainWindow window, SortedSet<string> wrong)
    {
        async Task Measure(string what, Action act)
        {
            var clock = System.Diagnostics.Stopwatch.StartNew();
            act();
            (window.Content as FrameworkElement)?.UpdateLayout();
            Console.WriteLine($"note {what}: {clock.ElapsedMilliseconds} ms");
            await Task.Delay(400);
        }
        var model = window.Model;
        await Measure("the servers", () => window.Go("servers"));
        await Measure("picking one", () => model.Mark(["web-01"]));
        await Measure("picking the next", () => model.Mark(["web-02"]));
        model.Pretend(Demo.Crowd());
        await Task.Delay(400);
        await Measure("picking one of 300", () => model.Mark([model.Servers[4].Name]));
        await Measure("sorting 300", () => (window.Page as ServersPage)?.Servers.Head.Sort("cpu"));
        await Measure("sorting 300 the other way", () => (window.Page as ServersPage)?.Servers.Head.Sort("cpu"));
        (window.Page as ServersPage)?.Servers.Head.Sort("cpu");
        await Measure("the overview of 300", () => window.Go("home"));
        model.Pretend(Demo.Servers);
        await Measure("the activity for the first time", () => window.Go("activity"));
        await Measure("the overview again", () => window.Go("home"));
        await Measure("the activity again", () => window.Go("activity"));
        await Measure("the servers again", () => window.Go("servers"));
        window.Go("home");
        await Task.Delay(300);
    }

    /// <summary>Waits until the window was drawn so many times.</summary>
    private static Task Frames(int count)
    {
        var done = new TaskCompletionSource(TaskCreationOptions.RunContinuationsAsynchronously);
        void Next(object? sender, object args)
        {
            if (--count > 0) return;
            CompositionTarget.Rendering -= Next;
            done.TrySetResult();
        }
        CompositionTarget.Rendering += Next;
        return done.Task;
    }

    /// <summary>After all the pictures, so that no frame of the focus is in them.</summary>
    private static async Task Alive(MainWindow window, SortedSet<string> wrong)
    {
        var model = window.Model;
        window.Zoom(0);
        // Answers to pick one of.
        if (model.Runner.Answers.Count == 0) model.Runner.Pretend("uname -r", new(["web-01", "web-02"], "ok", 0, "6.14.0"), new(["db-01"], "failed", 127, "sh: uname: not found"));
        // Groups that come and go while the side bar closes and opens again.
        Scene = "with other groups";
        window.Go("access");
        await Task.Delay(300);
        window.Go("home");
        for (var i = 0; i < 3; i++)
        {
            model.Pretend([]);
            await Task.Delay(300);
            model.Pretend(Demo.Servers);
            window.OpenPane(false);
            Stand(window, 1000, 700);
            await Task.Delay(500);
            window.OpenPane(true);
            Stand(window, 1440, 940);
            await Task.Delay(400);
        }
        // A page has something beside it only when somebody has picked or begun something.
        void Check(bool right, string what) { if (!right) { wrong.Add(what); Console.WriteLine($"BAD  {what}"); } }
        Scene = "with nothing picked";
        (window.Page as OverviewPage)?.TellElse(false);
        foreach (var place in new[] { "home", "servers", "activity", "updates", "tunnels", "playbooks", "schedules", "jobs", "scripts", "templates", "access", "secrets", "rules", "keys", "log", "health", "watched", "backups", "notices", "helpers", "run", "compare" })
        {
            window.Go(place);
            // What somebody has begun to fill in is still there when they come back; the pictures have left such forms.
            if (window.Page is IPlace { IsMaking: true } left) { left.LetGo(); window.FitDetails(); }
            await Task.Delay(250);
            Check(!window.ShowsSide, $"{place} has details although nothing is picked");
            if (place is "home" or "rules" or "keys" or "health" or "watched" or "backups" or "notices" or "helpers") continue;
            if (place == "servers") model.Mark(["web-01"]); else Choose(window);
            await Task.Delay(250);
            Check(window.ShowsSide, $"{place} has no details of what is picked");
            window.CloseSide();
            await Task.Delay(250);
            Check(!window.ShowsSide, $"the details of {place} cannot be closed");
        }
        window.Go("approvals");
        await Task.Delay(250);
        Check(window.ShowsSide, "the first request that waits is not shown");
        // Seven places stand in the side bar, and only the one where one is shows its pages. Every page is at most two clicks away.
        window.Go("home");
        await Task.Delay(300);
        string[] seven = ["home", "servers", "connect", "automate", "maintain", "protect", "activity"];
        Check(window.Entries.SequenceEqual(seven) && window.ChosenEntry == "home", $"on the first page the side bar has {string.Join(' ', window.Entries)}, and {window.ChosenEntry} is marked");
        async Task Press(string id)
        {
            if (window.Entry(id) is { IsLoaded: true, ActualHeight: > 0 } entry && new NavigationViewItemAutomationPeer(entry).GetPattern(PatternInterface.SelectionItem) is Microsoft.UI.Xaml.Automation.Provider.ISelectionItemProvider press) press.Select();
            else Check(false, $"there is no entry {id} to press");
            await Task.Delay(120);
        }
        foreach (var room in Places.Rooms)
        {
            window.Go("home");
            await Task.Delay(60);
            await Press(room.Id);
            Check(window.ChosenEntry == room.Id, $"one click does not lead to {room.Title}, but to {window.ChosenEntry}");
            Check(window.Entries.Where(e => seven.Contains(e)).SequenceEqual(seven), $"at {room.Title} a place is gone: {string.Join(' ', window.Entries)}");
            var below = window.Entries.Except(seven).ToList();
            List<string> pages = room.Id == "servers" ? ["all", .. model.Grouped.Select(g => "group:" + g.Name), "group:" + GroupTag.Without, "new-server", "new-group"] : [.. room.Pages.Select(p => p.Id)];
            Check(below.SequenceEqual(pages), $"below {room.Title} stand {string.Join(' ', below)}");
            foreach (var page in room.Pages)
            {
                // Once with the line in the side bar, once with the tile.
                window.Go(room.Id);
                await Task.Delay(80);
                Check((window.Page as RoomPage)?.Pages.Contains(page.Id) == true, $"{room.Title} has no tile for {page.Title}");
                await Press(page.Id);
                Check(window.ChosenEntry == page.Id, $"two clicks do not lead to {page.Title}, but to {window.ChosenEntry}");
                window.Go(room.Id);
                await Task.Delay(80);
                if (Shown<Tile>(window.Page, t => AutomationProperties.GetName(t).StartsWith(page.Title + ",", StringComparison.Ordinal)) is { } tile) ((Microsoft.UI.Xaml.Automation.Provider.IInvokeProvider)new ButtonAutomationPeer(tile).GetPattern(PatternInterface.Invoke)).Invoke();
                await Task.Delay(80);
                Check(window.ChosenEntry == page.Id, $"the tile of {page.Title} leads to {window.ChosenEntry}");
            }
        }
        window.Go("everything");
        await Task.Delay(200);
        Check((window.Page as RoomPage)?.Pages.SequenceEqual(Places.All.Select(p => p.Id)) == true, "something is missing in everything Fleet can do");
        window.Go("servers");
        await Task.Delay(200);
        List<string> wanted = [.. window.Entries];
        // The first page has the one thing that matters most, and six things people come for.
        window.Go("home");
        await Task.Delay(200);
        Check(Shown<Tile>(window.Page, t => AutomationProperties.GetName(t).StartsWith("Update my servers", StringComparison.Ordinal)) is not null && Shown<Button>(window.Page, b => b.Content is string text && text.EndsWith("more things", StringComparison.Ordinal)) is not null, "the first page does not say what there is to do");
        if (Shown<Button>(window.Page, b => AutomationProperties.GetName(b) == "Do not suggest this again") is { } gone)
        {
            var before = window.Preferences.HintsGone.Count;
            ((Microsoft.UI.Xaml.Automation.Provider.IInvokeProvider)new ButtonAutomationPeer(gone).GetPattern(PatternInterface.Invoke)).Invoke();
            await Task.Delay(100);
            Check(window.Preferences.HintsGone.Count == before + 1, "a suggestion cannot be sent away");
        }
        else Check(false, "nothing is suggested");
        // Groups are made, get other names, change their places and go, also while one looks at them.
        Scene = "with groups that come and go";
        var plain = model.Servers;
        for (var i = 0; i < 6; i++)
        {
            await model.Retag(new GroupTag($"Shop {i}").Changes(model.Servers, null, ["web-01", "web-02"]));
            window.Go($"group:Shop {i}");
            await Task.Delay(i % 3 * 90 + 1);
            Check(window.Entries.Contains($"group:Shop {i}") && window.ChosenEntry == $"group:Shop {i}", $"a new group is not in the side bar, but {window.ChosenEntry}");
            await model.Retag(new GroupTag($"Store {i}").Changes(model.Servers, $"Shop {i}", ["web-01"]));
            await Task.Delay(i % 2 * 120 + 1);
            Check(window.Page is ServersPage && window.ChosenEntry == "servers", $"without its group the page is {window.Page}, and {window.ChosenEntry} is marked");
            window.Go($"group:Store {i}");
            await model.Retag(new GroupTag($"Store {i}").Changes(model.Servers, $"Store {i}", []));
        }
        Check(model.Servers.Zip(plain).All(p => p.First.Group == p.Second.Group && p.First.Tags.Equals(p.Second.Tags)), "the servers are not in their groups again");
        // More groups than there are entries for, and then few again.
        for (var i = 0; i < 2; i++)
        {
            model.Pretend([.. plain.Concat(plain.Select(s => s with { Name = s.Name + "-b" })).Select((s, at) => s.Retag(new TagSet { ["group"] = $"G{at}" }))]);
            window.Go("group:G20");
            await Task.Delay(200);
            Check(window.Entries.Count(e => e.StartsWith("group:", StringComparison.Ordinal)) == 24 && window.ChosenEntry == "group:G20", $"of 24 groups the side bar has {string.Join(' ', window.Entries)}");
            model.Pretend(plain);
            await Task.Delay(i * 200 + 1);
        }
        await Task.Delay(300);
        window.Go("servers");
        await Task.Delay(200);
        Check(window.Entries.SequenceEqual(wanted), $"after all that the side bar has {string.Join(' ', window.Entries)}");
        // A new playbook begins with its first step, and with nothing beside it.
        window.Preferences.Playbooks = "fleet";
        model.Books.Create("Only a test", "");
        window.ShowBook(model.Books);
        await Task.Delay(400);
        Check((window.Page as BookPage)?.Editor is not null && !window.ShowsSide, "a new playbook begins with its settings");
        (window.Page as BookPage)?.Editor?.Add("wait");
        await Task.Delay(300);
        Check(window.ShowsSide, "a new step does not ask anything");
        window.CloseSide();
        await Task.Delay(300);
        Check(!window.ShowsSide && model.Books.Editor?.Steps.Count == 1, "what a step asks cannot be closed");
        (window.Page as BookPage)?.Editor?.Settle(own: false);
        await Task.Delay(300);
        Check(window.ShowsSide, "the settings of a playbook do not show up");
        model.Books.Discard();
        model.Books.Delete();
        window.Go("home");
        // Entries come and go while the mark of the chosen one is still on its way.
        Scene = "with quick changes of the side bar";
        foreach (var place in new[] { "servers", "terminal", "home", "tunnels", "updates", "activity", "files" })
            foreach (var wait in new[] { 0, 40, 250 })
            {
                window.Go(place);
                await Task.Delay(1 + wait);
                window.OpenPane(false);
                window.Go(place == "home" ? "log" : "home");
                await Task.Delay(1 + wait);
                window.OpenPane(true);
            }
        Scene = "with the keyboard";
        window.Go("activity");
        window.Go("home");
        await Task.Delay(400);
        // The tree has a circle for everything, and its signals run only while somebody can see them.
        if (Find(window.Content) is not { } tree) { Check(false, "the overview has no tree"); return; }
        Check(tree.Knobs.Count() == 1 + model.Groups.Count + model.Servers.Count, $"the tree has {tree.Knobs.Count()} circles");
        Check(tree.IsAwake, "the signals of the tree do not run");
        window.Go("activity");
        await Task.Delay(300);
        Check(!tree.IsAwake, "the signals of the tree run without anybody to see them");
        window.Go("home");
        await Task.Delay(300);
        Check(tree.IsAwake, "the signals of the tree do not run again");
        await Keys(window, tree, Check);

        static Controls.FleetTree? Find(DependencyObject item)
        {
            if (item is Controls.FleetTree found) return found;
            for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) if (Find(VisualTreeHelper.GetChild(item, i)) is { } below) return below;
            return null;
        }
    }

    /// <summary>A new server with its group, and what can be set for one, as a person does it with the made-up fleet.</summary>
    private static async Task Registered(MainWindow window, SortedSet<string> wrong)
    {
        void Check(bool right, string what) { if (!right) { wrong.Add(what); Console.WriteLine($"BAD  {what}"); } }
        async Task Until(Func<bool> done, string what) { for (var i = 0; i < 100 && !done(); i++) await Task.Delay(50); Check(done(), what); }
        var model = window.Model;
        Button? On(string name) => Shown<Button>(window.Page, b => b.ActualWidth > 0 && (FrameworkElementAutomationPeer.CreatePeerForElement(b)?.GetName() ?? "") == name);
        Scene = "with new servers and their groups";
        window.Go("servers");
        foreach (var width in new[] { 1440, 1100, 900, 700, 560 })
        {
            Stand(window, width, 700);
            await Task.Delay(500);
            // Nothing that can be chosen is cut off.
            Check(Shown<ComboBox>(window.Page, b => AutomationProperties.GetName(b) == "Group") is not null || Shown<SelectorBarItem>(window.Page, i => i.Text == GroupTag.Without) is { } last && last.TransformToVisual(window.Page).TransformBounds(new(0, 0, last.ActualWidth, 1)).Right < window.Page!.ActualWidth, $"at {width} not all groups can be chosen");
            Check(On("New server") is not null, $"at {width} there is no button for a new server");
            // It has its button or its place in the menu, but not both.
            var (hasButton, isInMenu) = (On("New group") is not null, (window.Page as ServersPage)?.Looks.Contains("New group…") == true);
            Check(hasButton != isInMenu && (hasButton || window.Page!.ActualWidth < 640), $"at {width} a new group has {(hasButton ? "a button" : "no button")} and {(isInMenu ? "a place" : "no place")} in the menu");
        }
        Stand(window, 1440, 940);
        string Said() => string.Join(", ", Shown<SelectorBar>(window.Page, b => AutomationProperties.GetName(b) == "Group")?.Items.Select(i => i.Text) ?? []);
        await Task.Delay(300);
        Check(Said() == "All, Production, Staging, Storage, No group", $"the groups to choose are {Said()}");
        window.Go("group:" + GroupTag.Without);
        await Task.Delay(200);
        Check(On("Change group") is null && On("New group") is null && (window.Page as ServersPage)?.Servers is not null, "those without a group can be changed as if they were one");

        async Task<AddServerDialog?> Dialog(string from)
        {
            window.Go(from);
            window.AddServer();
            await Until(() => window.open is AddServerDialog { IsLoaded: true }, "the dialog for a new server does not open");
            return window.open as AddServerDialog;
        }
        if (await Dialog("group:Staging") is { } first)
        {
            Check(first.Group.Group is null && first.Group.Said.Contains("no group", StringComparison.Ordinal), $"without a choice a new server goes into {first.Group.Group}: {first.Group.Said}");
            Check(first.Group.Choices.SequenceEqual(["No group", "Production", "Staging", "Storage", "New group…"]), $"its groups are {string.Join(", ", first.Group.Choices)}");
            first.Group.Pretend("Staging");
            Check(first.Group.Said == "It goes into Staging, with 3 other servers", $"about the group it says “{first.Group.Said}”");
            Check(first.AsksForPort, "the port of the agent cannot be chosen");
            var clock = System.Diagnostics.Stopwatch.StartNew();
            var (reached, problem) = await first.Try("shop-02", "shop-02.example.com", 22, "example");
            Check(reached == "answer" && problem.Length == 0 && clock.ElapsedMilliseconds < 6000, $"adding ends at “{reached}” with “{problem}” after {clock.ElapsedMilliseconds} ms");
            await Until(() => window.Page is ServerPage { Server: "shop-02" }, "the page of a new server does not open");
            Check(model.Server("shop-02") is { Group: "Staging", Health: Health.Ok }, $"the new server is {model.Server("shop-02")}");
        }
        await Closed(window);
        if (await Dialog("servers") is { } second)
        {
            Check(second.Group.Group is null, "from all servers a new one has a group already");
            second.Group.Pretend(GroupChoice.New, "Staging");
            Check((await second.Try("mail-01", "mail-01.example.com", 22, "example")).Problem.Length > 0 && model.Server("mail-01") is null, "a new group can have the name of another one");
            second.Group.Pretend(GroupChoice.New, "Mail");
            await second.Try("mail-01", "mail-01.example.com", 22, "example");
            await Until(() => model.Server("mail-01") is { Group: "Mail", Health: Health.Ok }, "a server cannot begin a new group");
            window.Go("servers");
            await Task.Delay(300);
            Check(window.Entries.Contains("group:Mail"), $"the new group is not in the side bar: {string.Join(' ', window.Entries)}");
        }
        await Closed(window);
        if (await Dialog("servers") is { } third)
        {
            var form = third.Pretend(withCode: false);
            third.Group.Pretend("Mail");
            form.Fill("shop-pc", "192.168.1.20");
            await form.Begin();
            Check(form.HasCode && model.Server("shop-pc") is { Group: "Mail", CallsHome: true, Health: Health.Pending }, $"a server behind a firewall is {model.Server("shop-pc")}");
            for (var i = 0; i < 200 && !form.HasArrived; i++) await Task.Delay(50);
            Check(form.HasArrived && model.Server("shop-pc")?.Health == Health.Ok, "a server behind a firewall does not arrive");
        }
        await Closed(window);

        Scene = "with the configuration of a server";
        async Task<T?> Open<T>(Action open) where T : ContentDialog
        {
            open();
            await Until(() => window.open is T { IsLoaded: true }, $"{typeof(T).Name} does not open");
            return window.open as T;
        }
        async Task<Feature.ServerConnection> Place(string name) => await model.Registry!.ConnectionOf(name);
        if (await Open<ConfigurationDialog>(() => window.Configure("web-01")) is { } set)
        {
            Check(!set.IsPrimaryButtonEnabled, "a configuration can be saved without a change");
            await set.Pretend("10.0.4.22");
            await set.Press();
            Check(set.Said.StartsWith("Another server than web-01", StringComparison.Ordinal) && !set.IsPrimaryButtonEnabled, $"another server there: {set.Said}, {(set.IsPrimaryButtonEnabled ? "and it can be saved" : "")}");
            await set.Pretend("10.0.4.24", 2300);
            Check(set.IsPrimaryButtonEnabled, "after that another place cannot be saved");
            await set.Press();
            Check(set.Said.Contains("Save it anyway?", StringComparison.Ordinal) && set.PrimaryButtonText == "Save all the same" && (await Place("web-01")).Port == 2222, $"where nothing answers it says {set.Said}, and the button {set.PrimaryButtonText}");
            set.Group.Pretend("Mail");
            await Task.Delay(200);
            await set.Press();
            Check((await Place("web-01")).Port == 2222, "a yes counts for something else that was changed since");
            await set.Press();
            Check(await Place("web-01") is { Port: 2300, Address: "10.0.4.24" } && model.Server("web-01")?.Group == "Mail", $"it is saved as {await Place("web-01")}, in {model.Server("web-01")?.Group}");
        }
        await Closed(window);
        if (await Open<SetupDialog>(() => _ = Renew(window, "web-01")) is { } again)
        {
            again.Pretend(2400);
            await again.Press();
            Check(await Place("web-01") is { Port: 2400, Address: "10.0.4.24" }, $"after the setup it is {await Place("web-01")}");
        }
        await Closed(window);
        model.Move(["web-01"], null);
        await Task.Delay(200);
        Check(model.Server("web-01")?.Group == GroupTag.Without && model.Server("web-01")?.Tags.Count == 0, "a server cannot leave its group");

        // An earlier Fleet does not know any of this, and then nobody is asked for it.
        foreach (var knows in new[] { true, false })
        {
            if (!knows) model.Missing.Add("connection");
            window.Go("home");
            window.Open("web-02");
            await Task.Delay(500);
            var tool = Shown<Button>((window.Page as IPlace)?.Tools, b => AutomationProperties.GetName(b) == ServerMenu.Configuration);
            Check(tool is not null == knows && On(ServerMenu.Configuration) is not null == knows, $"{(knows ? "there is no configuration" : "a configuration is offered without the feature")} on the page of a server");
            Check(ServerMenu.For(window, ["web-02"]).Items.OfType<MenuFlyoutItem>().Any(i => i.Text == "Configuration…") == knows, $"{(knows ? "there is none" : "it is offered without the feature")} in the menu of a server");
            if (await Dialog("servers") is { } plain) Check(plain.AsksForPort == knows, $"the port of the agent is {(knows ? "not " : "")}asked for");
            await Closed(window);
        }
        model.Missing.Clear();
        model.Pretend(Demo.Servers);
        window.Go("home");
    }

    /// <summary>To the setup of the agent, by way of the configuration.</summary>
    private static async Task Renew(MainWindow window, string? server = null)
    {
        if (server is not null) window.Configure(server);
        for (var i = 0; i < 60 && window.open is not ConfigurationDialog { IsLoaded: true }; i++) await Task.Delay(50);
        (window.open as ConfigurationDialog)?.Renew();
        for (var i = 0; i < 60 && window.open is not SetupDialog { IsLoaded: true }; i++) await Task.Delay(50);
    }

    /// <summary>
    /// In the evening Windows changes the colors while somebody looks at a page. Whatever that
    /// page has made anew then, its lists say as much as before.
    /// </summary>
    private static async Task Evening(MainWindow window, SortedSet<string> wrong)
    {
        void Check(bool right, string what) { if (!right) { wrong.Add(what); Console.WriteLine($"BAD  {what}"); } }
        void Turn(bool light)
        {
            window.Preferences.Theme = light ? "light" : "dark";
            window.ApplyTheme();
        }
        var (looked, filled, turns) = (0, 0, new List<long>());
        async Task Look(string where)
        {
            await Task.Delay(300);
            var rows = RowsInSight.Filled(window);
            Check(RowsInSight.Of(window).Count == rows, $"{where}: {RowsInSight.Of(window).Count - rows} lines are empty");
            // Twice at once, once in the middle of the way, and then each of them for good.
            foreach (var (light, wait) in new[] { (true, 0), (false, 1), (true, 40), (false, 180), (true, 180) })
            {
                var clock = System.Diagnostics.Stopwatch.StartNew();
                Turn(light);
                if (wait == 180)
                {
                    await Frames(3);
                    turns.Add(clock.ElapsedMilliseconds);
                }
                if (wait > 0) await Task.Delay(wait);
                if (wait == 180 && RowsInSight.Filled(window) is var now) Check(now == rows, $"{where}: {rows} lines say something, but {now} once it is {(light ? "light" : "dark")}");
            }
            Turn(false);
            (looked, filled) = (looked + 1, filled + rows);
        }
        Scene = "with colors that change";
        Stand(window, 1440, 940);
        foreach (var place in Places.Rooms.Select(r => r.Id).Concat(Places.All.Select(p => p.Id)).Concat(window.Model.Groups.Select(g => "group:" + g)).Append("everything").Append("settings").ToList())
        {
            window.Go(place);
            await Look(place);
        }
        foreach (var part in Enum.GetValues<Part>())
        {
            await Server(window, "db-01", part);
            await Look($"db-01, {part}");
        }
        Console.WriteLine($"note the colors changed on {looked} pages with {filled} lines, which took {turns.Average():0} ms and {turns.Max()} ms at most");
        Check(turns.Average() < 600, $"other colors take {turns.Average():0} ms");

        // The list of the search lies above the window: once it is open while that happens, and once shut.
        Scene = "with the search";
        window.Go("home");
        foreach (var isOpen in new[] { true, false })
            foreach (var light in new[] { true, false })
            {
                window.Find("db");
                await Task.Delay(400);
                if (!isOpen) { window.LeaveSearch(); await Task.Delay(300); }
                Turn(light);
                await Task.Delay(400);
                if (!isOpen) { window.Find("db"); await Task.Delay(400); }
                var lists = VisualTreeHelper.GetOpenPopupsForXamlRoot(window.Content.XamlRoot).Select(p => p.Child).Where(c => c is not null and not ToolTip).ToList();
                Check(lists.Count > 0, $"the search shows its list, {(isOpen ? "open" : "shut")} while the colors changed");
                foreach (var shown in lists) foreach (var what in Old(shown, light)) Check(false, $"the search, {(isOpen ? "open" : "shut")} while the colors changed: {what}");
                window.LeaveSearch();
                await Task.Delay(300);
            }

        // The tabs of a server stay free where the window has no room beside the page.
        Scene = "with little room";
        Stand(window, 1000, 700);
        await Server(window, "db-01");
        (window.Page as ServerPage)?.TellMore(true);
        await Task.Delay(500);
        Check(window.ShowsSide, "a small window does not tell more about a server");
        foreach (var name in new[] { "Summary", "Network", "Health", "Changed files" })
            if (Shown<SelectorBarItem>(window.Page, t => t.Text.StartsWith(name, StringComparison.Ordinal)) is { } tab)
                Check(RowsInSight.IsFree(window, tab, tab.TransformToVisual(window.Content).TransformBounds(new(0, 0, tab.ActualWidth, tab.ActualHeight))), $"in a small window something lies over the tab {name}");
            else Check(false, $"there is no tab {name}");
        (window.Page as ServerPage)?.TellMore(false);
        Stand(window, 1440, 940);

        // Lines that come to a list while its page is being left, and then a page that comes back in other colors.
        async Task<(int Filled, int All)> Return()
        {
            window.Go("activity");
            (window.Page as ActivityPage)?.Only("Deploy", "web-01");
            await Task.Delay(300);
            Choose(window);
            Turn(true);
            await Task.Delay(300);
            Turn(false);
            (window.Page as ActivityPage)?.Only("", "");
            window.Go("updates");
            await Task.Delay(300);
            window.Go("settings");
            await Task.Delay(300);
            Turn(true);
            window.Go("activity");
            await Task.Delay(900);
            return (RowsInSight.Filled(window), RowsInSight.Of(window).Count);
        }
        // The same while every frame takes longer than a list waits for.
        async Task<(int Filled, int All)> Slowly()
        {
            static void Slow(object? sender, object args) => Thread.Sleep(60);
            window.Go("activity");
            (window.Page as ActivityPage)?.Only("Deploy", "web-01");
            await Task.Delay(300);
            (window.Page as ActivityPage)?.Only("", "");
            window.Go("updates");
            await Task.Delay(300);
            CompositionTarget.Rendering += Slow;
            window.Go("activity");
            await Task.Delay(900);
            var found = (RowsInSight.Filled(window), RowsInSight.Of(window).Count);
            CompositionTarget.Rendering -= Slow;
            await Task.Delay(300);
            return found;
        }
        Scene = "with lines that come while their page is left";
        for (var i = 0; i < 3; i++)
        {
            var back = await Return();
            Check(back.All > 3 && back.Filled == back.All, $"of the lines that came while their page was left only {back.Filled} of {back.All} say something");
        }
        var slow = await Slowly();
        Check(slow.All > 3 && slow.Filled == slow.All, $"on a busy PC only {slow.Filled} of {slow.All} lines say something");
        // The same as a list does it by itself, to see that this is what the setting in Theme.xaml is for. Nothing uses this page after it.
        if (Shown<ListView>(window.Page, l => l.Items.Count > 0) is { } list)
        {
            list.ShowsScrollingPlaceholders = true;
            var (left, busy) = (await Return(), await Slowly());
            Console.WriteLine($"note with placeholders {left.Filled} of {left.All} lines say something after their page was left, and {busy.Filled} of {busy.All} on a busy PC");
        }
        Turn(false);
        window.Go("home");
    }

    /// <summary>
    /// The window in every size, small and large, also after somebody has pulled at its corner again
    /// and again: no page takes more than there is, every line ends where its list ends, and nothing
    /// of the page before is left. Then the pictures of it.
    /// </summary>
    private static async Task Sizes(MainWindow window, SortedSet<string> wrong, string? folder)
    {
        void Check(bool right, string what) { if (!right) { wrong.Add(what); Console.WriteLine($"BAD  {what}"); } }
        Scene = "with every size of the window";
        var model = window.Model;
        window.Preferences.Theme = "dark";
        window.ApplyTheme();
        window.CloseSide();
        async Task At(string page)
        {
            switch (page)
            {
                case "server": window.Open("web-01"); break;
                case "pair": window.OpenBoth("web-01", "web-02"); break;
                case "pair:files": window.OpenBoth("web-01", "web-02", Part.Files); break;
                case "pair:services": window.OpenBoth("web-01", "web-02", Part.Services); break;
                case "folders": window.OpenFolders("web-01", "web-02"); break;
                default: window.Go(page); break;
            }
            await Task.Delay(160);
        }
        string[] pages = ["home", .. Places.Rooms.Select(r => r.Id).Skip(1), .. Places.All.Select(p => p.Id), "everything", "group:Production", "server", "pair:files", "pair:services", "folders", "settings", "settings:notifications", "settings:fleet"];
        var (looked, lines) = (0, 0);
        var scale = window.Content.XamlRoot.RasterizationScale;
        foreach (var (width, height) in new[] { (560, 490), (760, 560), (1000, 700), (1600, 1000) })
        {
            // On a display with large letters there is less room than this.
            if (scale > 1 && width > 1240) continue;
            Stand(window, width, height);
            await Task.Delay(300);
            foreach (var page in pages)
            {
                await At(page);
                var size = window.AppWindow.Size;
                Check(Math.Abs(size.Width / scale - width) < 3 && Math.Abs(size.Height / scale - height) < 3, $"{page} makes a window of {width}x{height} {size.Width / scale:0}x{size.Height / scale:0} large");
                foreach (var what in Beyond(window)) Check(false, $"{page} at {width}: {what}");
                var (count, bad) = Ends(window);
                foreach (var what in bad) Check(false, $"{page} at {width}: {what}");
                Check(window.Seen.SequenceEqual([window.Page]), $"at {page} other pages are seen, too: {string.Join(' ', window.Seen)}");
                looked++;
                lines += count;
            }
            var mode = Shown<NavigationView>(window.Content, _ => true)?.DisplayMode;
            Check(mode == (width < 640 ? NavigationViewDisplayMode.Minimal : width < 860 ? NavigationViewDisplayMode.Compact : NavigationViewDisplayMode.Expanded), $"at {width} the side bar is {mode}");
        }
        Console.WriteLine($"note {looked} pages were looked at in all sizes, with {lines} lines");
        if (scale > 1) { Stand(window, 1240, 690); return; }

        // Small and large again and again, as somebody does who pulls at a corner.
        Scene = "with a window that is pulled at";
        foreach (var page in new[] { "servers", "folders", "pair:files", "pair:services", "activity" })
        {
            await At(page);
            foreach (var width in new[] { 700, 1300, 620, 1500, 900, 1250, 700 })
            {
                Stand(window, width, 600);
                for (var i = 0; i < 20; i++) { await Task.Delay(50); if (Ends(window).Bad.Count == 0 && Beyond(window).Count == 0) break; }
                foreach (var what in Ends(window).Bad.Concat(Beyond(window))) Check(false, $"{page} pulled to {width}: {what}");
            }
        }
        // Its place becomes narrower and the window does not.
        Stand(window, 1300, 800);
        await At("servers");
        for (var i = 0; i < 3; i++)
            foreach (var marked in new string[][] { ["web-01"], [] })
            {
                model.Mark(marked);
                await Task.Delay(400);
                foreach (var what in Ends(window).Bad) Check(false, $"with {(marked.Length > 0 ? "details" : "none")}: {what}");
            }
        window.Go("files");
        await Task.Delay(300);
        if (View(window).Panels.Second is not null) View(window).Toggle();
        for (var i = 0; i < 4; i++)
        {
            View(window).Toggle();
            await Task.Delay(400);
            foreach (var what in Ends(window).Bad) Check(false, $"files with {(View(window).Panels.Second is null ? "one folder" : "two")}: {what}");
        }
        // Details lie over the list where both have no room, and beside it where they have.
        foreach (var (width, isOver) in new[] { (700, true), (1300, false) })
        {
            Stand(window, width, 700);
            window.Go("servers");
            model.Mark(["web-01"]);
            await Task.Delay(500);
            Check(window.ShowsSide && window.IsSideOver == isOver, $"at {width} the details are {(window.IsSideOver ? "over" : "beside")} the list");
            model.Mark([]);
        }

        // Two at once.
        Scene = "with two servers";
        await At("pair");
        Check(window.ChosenEntry == "pair" && (window.Page as PairPage)?.Now == ("web-01", "web-02"), $"two servers are {(window.Page as PairPage)?.Now}, at {window.ChosenEntry}");
        foreach (var part in Enum.GetValues<Part>())
        {
            (window.Page as PairPage)?.Turn(part);
            await Task.Delay(200);
            Check(window.Page is PairPage { Halves: var (one, two) } && one.Page.Now == part && two.Page.Now == part && one.Page.ActualWidth > 200 && two.Page.ActualWidth > 200, $"both do not show {part}");
        }
        (window.Page as PairPage)?.Turn(Part.Files);
        await Task.Delay(400);
        Check(All<FilesPanel>(window.Page).Select(p => p.Server).SequenceEqual(["web-01", "web-02"]) && All<FilesPanel>(window.Page).All(p => p is { IsRead: true, Count: > 0 }), $"two servers show the files of {string.Join(' ', All<FilesPanel>(window.Page).Select(p => $"{p.Server} {p.Count}"))}");
        if (window.Page is PairPage { Halves: var (first, _) })
        {
            // Another one, by the menu in the head of its half.
            ((Microsoft.UI.Xaml.Automation.Provider.IInvokeProvider)FrameworkElementAutomationPeer.CreatePeerForElement(first.Chooser).GetPattern(PatternInterface.Invoke)).Invoke();
            await Task.Delay(400);
            var other = VisualTreeHelper.GetOpenPopupsForXamlRoot(window.Content.XamlRoot).Select(p => Shown<MenuFlyoutItem>(p.Child, i => i.Text == "queue-01")).FirstOrDefault(i => i is not null);
            if (other is not null && FrameworkElementAutomationPeer.CreatePeerForElement(other) is { } peer)
            {
                if (peer.GetPattern(PatternInterface.Invoke) is Microsoft.UI.Xaml.Automation.Provider.IInvokeProvider press) press.Invoke();
                else if (peer.GetPattern(PatternInterface.Toggle) is Microsoft.UI.Xaml.Automation.Provider.IToggleProvider tick) tick.Toggle();
            }
            Hidden(window);
            await Task.Delay(400);
            Check((window.Page as PairPage)?.Now == ("queue-01", "web-02") && (window.Page as PairPage)?.Shown == Part.Files, $"the menu shows {(window.Page as PairPage)?.Now}, {(window.Page as PairPage)?.Shown}");
        }
        window.Go("home");
        window.Go("pair");
        await Task.Delay(200);
        Check((window.Page as PairPage)?.Now == ("queue-01", "web-02"), $"the pair is forgotten: {(window.Page as PairPage)?.Now}");
        window.OpenFolders("db-01", "web-03");
        await Task.Delay(500);
        Check(View(window).Panels is { First: { Server: "db-01", Count: > 0 }, Second: { Server: "web-03", Count: > 0 } } two2 && two2.First.ActualWidth > 200 && two2.Second.ActualWidth > 200, $"two folders are {View(window).Panels.First.Server} and {View(window).Panels.Second?.Server}");
        View(window).Toggle();
        window.Open("web-01");
        await Task.Delay(300);
        Check(Shown<Tile>(window.Page, t => AutomationProperties.GetName(t).StartsWith("Side by side, with ", StringComparison.Ordinal)) is not null, "a server has no way to another one beside it");
        window.Go("servers");
        model.Mark(["web-01", "web-02"]);
        await Task.Delay(300);
        Check(Shown<Button>((window.Page as IPlace)?.Details, b => AutomationProperties.GetName(b) == "Show both side by side") is not null, "two that are picked cannot be shown side by side");
        model.Mark([]);

        if (folder is null) return;
        Scene = "at the pictures of all sizes";
        foreach (var light in new[] { false, true })
        {
            window.Preferences.Theme = light ? "light" : "dark";
            window.ApplyTheme();
            foreach (var (width, height) in new[] { (640, 520), (900, 640), (1440, 900) })
            {
                Stand(window, width, height);
                await Task.Delay(300);
                foreach (var page in new[] { "home", "servers", "connect", "server", "pair", "pair:files", "folders", "run", "compare", "updates", "activity", "playbooks", "access", "settings" })
                {
                    await At(page);
                    if (page == "servers") model.Mark(["db-01"]);
                    await Task.Delay(500);
                    await Settle(window);
                    await Shoot(window.Handle, Path.Combine(folder, $"w{width}-{page.Replace(':', '-')}{(light ? "-light" : "")}.png"), $"{page} at {width}", wrong, Icons(window), (picture, frame) => RowsInSight.Judge(window, picture, frame, $"{page} at {width}", wrong));
                    model.Mark([]);
                }
            }
        }
        if (window.Page is FilesPage && View(window).Panels.Second is not null) View(window).Toggle();
        window.Preferences.Theme = "dark";
        window.ApplyTheme();
        Stand(window, 1440, 940);
        window.Go("home");
        await Task.Delay(300);
    }

    /// <summary>Waits until every folder is there and no more lines come. A picture taken before that shows empty lists on a slow machine.</summary>
    private static async Task Settle(MainWindow window)
    {
        var before = -1;
        for (var i = 0; i < 30; i++)
        {
            var now = All<Views.FilesPanel>(window.Content).Exists(p => p.IsLoading) ? -1 : RowsInSight.Of(window).Count;
            if (now >= 0 && now == before) return;
            before = now;
            await Task.Delay(200);
        }
    }

    private static List<T> All<T>(DependencyObject? item) where T : DependencyObject
    {
        if (item is null or UIElement { Visibility: Visibility.Collapsed }) return [];
        List<T> all = item is T it ? [it] : [];
        for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) all.AddRange(All<T>(VisualTreeHelper.GetChild(item, i)));
        return all;
    }

    /// <summary>What stands over the edge of the page: words, buttons and fields that nobody could see whole.</summary>
    private static List<string> Beyond(MainWindow window)
    {
        List<string> all = [];
        window.Content.UpdateLayout();
        void Walk(DependencyObject item, double least, double most)
        {
            if (item is UIElement { Visibility: Visibility.Collapsed } or UIElement { Opacity: 0 } || all.Count > 3) return;
            // What can be moved sideways may be wider than its place, and a list ends in a check of its own.
            if (item is ScrollViewer { HorizontalScrollMode: not ScrollMode.Disabled, ScrollableWidth: > 0 } or WebView2) return;
            if (item is FrameworkElement { ActualWidth: > 0, ActualHeight: > 0 } part)
            {
                var place = part.TransformToVisual(window.Content).TransformBounds(new(0, 0, part.ActualWidth, part.ActualHeight));
                // A column that is left out stands far away.
                if (place.Right < 0) return;
                if (part is ButtonBase or TextBox or ComboBox or ToggleSwitch or TextBlock or SelectorItem && (place.Left < least - 1.5 || place.Right > most + 1.5))
                {
                    all.Add($"{part.GetType().Name} “{(part is TextBlock words ? words.Text : FrameworkElementAutomationPeer.CreatePeerForElement(part)?.GetName())}” from {place.Left:0} to {place.Right:0} of {least:0} to {most:0}");
                    return;
                }
            }
            for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) Walk(VisualTreeHelper.GetChild(item, i), least, most);
        }
        foreach (var part in new[] { window.Page, window.Head })
            if (part is { ActualWidth: > 0, Visibility: Visibility.Visible })
            {
                var place = part.TransformToVisual(window.Content).TransformBounds(new(0, 0, part.ActualWidth, part.ActualHeight));
                Walk(part, Math.Max(0, place.Left), Math.Min(place.Right, window.Content.ActualSize.X));
            }
        return all;
    }

    /// <summary>The lines of every list that is seen, and those that do not end where their list ends.</summary>
    private static (int Count, List<string> Bad) Ends(MainWindow window)
    {
        window.Content.UpdateLayout();
        List<string> bad = [];
        var count = 0;
        foreach (var list in All<ListView>(window.Page).Where(l => l.ActualWidth > 0))
        {
            // Their own measure is that of the system's file manager: a little room at the sides.
            foreach (var cells in All<Panel>(list).Where(p => p is Controls.Cells or FileCells && p is { ActualWidth: > 0, ActualHeight: > 0 }))
            {
                count++;
                var room = cells is FileCells ? 20 : 2;
                if (Math.Abs(cells.ActualWidth - list.ActualWidth) > room) { bad.Add($"a line of “{AutomationProperties.GetName(list)}” is {cells.ActualWidth:0} wide and its list {list.ActualWidth:0}"); break; }
                if (cells is Controls.Cells { Shown: var (end, some) } && (some == 0 || Math.Abs(end - cells.ActualWidth) > 12)) { bad.Add($"{some} columns of “{AutomationProperties.GetName(list)}” end at {end:0} of {cells.ActualWidth:0}"); break; }
            }
        }
        return (count, bad);
    }

    /// <summary>The way through the first pages with real keys, without a mouse.</summary>
    private static async Task Keys(MainWindow window, Controls.FleetTree tree, Action<bool, string> check)
    {
        const byte tab = 0x09, enter = 0x0D, escape = 0x1B, down = 0x28, right = 0x27, left = 0x25, control = 0x11, alt = 0x12;
        async Task Press(byte key, byte with = 0)
        {
            // Arrows are on the second part of the keyboard, and say so.
            var part = key is >= 0x25 and <= 0x28 ? 1u : 0;
            if (with != 0) Native.Key(with, 0, 0, 0);
            Native.Key(key, 0, part, 0);
            Native.Key(key, 0, part | 2, 0);
            if (with != 0) Native.Key(with, 0, 2, 0);
            await Task.Delay(180);
        }
        FrameworkElement? Focused() => Microsoft.UI.Xaml.Input.FocusManager.GetFocusedElement(window.Content.XamlRoot) as FrameworkElement;
        bool InPage()
        {
            for (DependencyObject? item = Focused(); item is not null; item = VisualTreeHelper.GetParent(item)) if (ReferenceEquals(item, window.Page) || ReferenceEquals(item, (window.Page as IPlace)?.Details)) return true;
            return false;
        }
        string Name() => Focused() is { } item ? $"{item.GetType().Name} {AutomationProperties.GetName(item)}" : "nothing";
        bool InTree() => tree.Knobs.Any(k => ReferenceEquals(k, Focused()));

        var model = window.Model;
        model.Mark([]);
        Native.SetForegroundWindow(window.Handle);
        tree.Stop?.Focus(FocusState.Keyboard);
        await Task.Delay(200);
        var first = Focused();
        await Press(down);
        if (ReferenceEquals(first, Focused())) { Console.WriteLine($"note keys do not reach the window here ({Name()})"); return; }
        check(InTree() && Name().Contains("Open the group", StringComparison.Ordinal), $"down from this PC is a group, but the focus is on {Name()}");
        await Press(down);
        await Press(right);
        check(InTree() && !Name().Contains("group", StringComparison.Ordinal), $"down from a group are its servers, but the focus is on {Name()}");
        await Press(tab);
        check(!InTree() && Focused() is Button && InPage(), $"after the tree come the cards, but the focus is on {Name()}");
        window.Go("servers");
        for (var i = 0; i < 20 && Focused() is not ListViewItem; i++) await Task.Delay(80);
        check(Focused() is ListViewItem && model.Marked.Count == 0, $"the focus goes along to the servers without picking one, but {model.Marked.Count} are picked and it is on {Name()}");
        await Press(down);
        check(model.Marked.Count == 1, $"an arrow picks a server, but {model.Marked.Count} are picked and the focus is on {Name()}");
        var picked = model.Marked.FirstOrDefault();
        await Press(enter);
        check((window.Page as ServerPage)?.Server == picked && picked is not null, $"Return opens {picked}, but the page is {window.Page}");
        for (var i = 0; i < 20 && !InPage(); i++) await Task.Delay(80);
        check(InPage(), $"the focus goes along to the server, but it is on {Name()}");
        await Press(left, alt);
        check(window.Page is ServersPage && model.Marked.Count == 1 && model.Marked.Contains(picked ?? ""), $"Alt and left goes back to what was picked, but the page is {window.Page} with {model.Marked.Count}");
        for (var i = 0; i < 20 && Focused() is not ListViewItem; i++) await Task.Delay(80);
        check(Focused() is ListViewItem && Name().Contains(picked ?? "-", StringComparison.Ordinal), $"the focus is back on {picked}, but it is on {Name()}");
        // With the keyboard into the details and out of them again.
        for (var i = 0; i < 12 && Name() != "Button Close the details"; i++) await Press(tab);
        check(Name() == "Button Close the details", $"Tab reaches the cross of the details, but the focus is on {Name()}");
        await Press(escape);
        for (var i = 0; i < 20 && Focused() is not ListViewItem; i++) await Task.Delay(80);
        check(model.Marked.Count == 0 && !window.ShowsSide && Focused() is ListViewItem && Name().Contains(picked ?? "-", StringComparison.Ordinal), $"Escape closes the details and goes back to {picked}, but {model.Marked.Count} are picked and the focus is on {Name()}");
        foreach (var (at, page) in new[] { typeof(OverviewPage), typeof(ServersPage), typeof(RoomPage), typeof(RoomPage), typeof(RoomPage), typeof(RoomPage), typeof(ActivityPage) }.Index())
        {
            await Press((byte)('1' + at), control);
            check(page.IsInstanceOfType(window.Page), $"Ctrl+{at + 1} is {page.Name}, but the page is {window.Page}");
        }
        await Press((byte)'2', control);
        await Press((byte)'F', control);
        check(Focused() is TextBox, $"Ctrl+F is the filter, but the focus is on {Name()}");
        await Press(down);
        check(model.Marked.Count == 1, $"down from the filter picks the first server, but {model.Marked.Count} are picked and the focus is on {Name()}");
        await Press(escape);
        check(model.Marked.Count == 0, "Escape picks none");
        async Task Stays(string where)
        {
            for (var i = 0; i < 20 && !InPage(); i++) await Task.Delay(80);
            check(InPage(), $"the focus stays in the page of {where}, but it is on {Name()}");
        }
        // A list stays open although what it is in would be drawn anew, and that is done once it is shut.
        model.Playbooks.Show(Demo.Library, Demo.RunOn(14));
        window.OpenBook(model.Playbooks, "/a/patch-debian.yml");
        (window.Page as BookPage)?.ShowRun();
        await Task.Delay(500);
        ComboBox? List(DependencyObject item)
        {
            // The pages that are not shown are still there.
            if (item is UIElement { Visibility: Visibility.Collapsed }) return null;
            if (item is ComboBox { ActualWidth: > 0 } list && AutomationProperties.GetName(list) == "Server") return list;
            for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) if (List(VisualTreeHelper.GetChild(item, i)) is { } found) return found;
            return null;
        }
        if (List(window.Content) is { } servers)
        {
            servers.IsDropDownOpen = true;
            await Task.Delay(300);
            Controls.Paint.Redraw(window.Content);
            await Task.Delay(300);
            check(servers is { IsLoaded: true, IsDropDownOpen: true }, "a list that is open is not taken away");
            var next = (servers.Items[(servers.SelectedIndex + 1) % servers.Items.Count] as ComboBoxItem)?.Tag;
            servers.SelectedIndex = (servers.SelectedIndex + 1) % servers.Items.Count;
            servers.IsDropDownOpen = false;
            await Task.Delay(800);
            check(!servers.IsLoaded && (List(window.Content)?.SelectedItem as ComboBoxItem)?.Tag as string == next as string, "what is chosen in it counts once it is shut");
        }
        else check(false, "there is no list of servers in the run");
        window.OpenBook(model.Books, "/fleet/playbooks/release-the-shop.yaml");
        await Stays("a playbook");
        model.Books.Edit();
        await Stays("its editor");
        model.Books.Discard();
        await Stays("the playbook after editing");
        window.Go("run");
        await Stays("commands");
        window.Go("approvals");
        await Stays("the approvals");
        window.Go("scripts");
        await Stays("the scripts");
        // Whether the focus comes along must not depend on how quickly one thing follows the other. So the same way
        // ten times with another pause, each of them once with a look after every step and once with one at its end.
        async Task Ways()
        {
            List<string> moves = [];
            string Of(object? item) => item is FrameworkElement one ? $"{one.GetType().Name} {AutomationProperties.GetName(one)}".Trim() : item?.GetType().Name ?? "nothing";
            Microsoft.UI.Xaml.Input.GettingFocusEventArgs? last = null;
            void Moves(UIElement sender, Microsoft.UI.Xaml.Input.GettingFocusEventArgs args)
            {
                if (ReferenceEquals(args, last)) return;
                last = args;
                moves.Add($"{Of(args.OldFocusedElement)} -> {Of(args.NewFocusedElement)} ({args.FocusState}, {args.Direction}{(window.IsGone(args.OldFocusedElement) ? ", the old one is gone" : "")})");
            }
            void Got(object sender, RoutedEventArgs args) => moves.Add($"got {Of(args.OriginalSource)}");
            window.Content.GettingFocus += Moves;
            window.Content.GotFocus += Got;
            (string Name, Action Go)[] steps =
            [
                ("a playbook", () => window.OpenBook(model.Books, "/fleet/playbooks/release-the-shop.yaml")), ("its editor", model.Books.Edit), ("the playbook after editing", model.Books.Discard),
                ("commands", () => window.Go("run")), ("the approvals", () => window.Go("approvals")), ("the scripts", () => window.Go("scripts")),
            ];
            var (looks, misses) = (0, 0);
            foreach (var wait in new[] { 0, 1, 8, 17, 33, 60, 110, 180, 320, 600 })
                foreach (var each in new[] { true, false })
                {
                    moves.Clear();
                    foreach (var (at, (name, go)) in steps.Index())
                    {
                        moves.Add($"[{name}]");
                        go();
                        if (wait > 0) await Task.Delay(wait); else await Task.Yield();
                        if (!each && at < steps.Length - 1) continue;
                        // There at last, and also a while later: what is still on its way must not take it away again.
                        for (var i = 0; i < 20 && !InPage(); i++) await Task.Delay(50);
                        await Task.Delay(120);
                        looks++;
                        if (InPage()) continue;
                        misses++;
                        check(false, $"the focus comes along to {name}, {(each ? "step by step" : "at once")}");
                        Console.WriteLine($"note with {wait} ms between the steps it is on {Name()}, after {string.Join("; ", moves.TakeLast(16))}");
                        // The next one begins in the page again, so that each miss is one of its own.
                        (Microsoft.UI.Xaml.Input.FocusManager.FindFirstFocusableElement(window.Page) as Control)?.Focus(FocusState.Programmatic);
                        await Task.Delay(60);
                        moves.Clear();
                    }
                }
            window.Content.GettingFocus -= Moves;
            window.Content.GotFocus -= Got;
            Console.WriteLine($"note the focus was looked for {looks} times on its way through the pages and was not there {misses} times");
        }
        await Ways();
        for (var i = 0; i < 12 && Focused() is not ListViewItem; i++) await Press(tab);
        await Press(down);
        check(Focused() is ListViewItem && Name().Contains("renew-certificates", StringComparison.Ordinal), $"an arrow goes to the next script, but the focus is on {Name()}");
        // What has the focus goes away or is switched off, and nothing else on the page changes.
        foreach (var hides in new[] { true, false })
        {
            if (Microsoft.UI.Xaml.Input.FocusManager.FindLastFocusableElement(window.Page) is not Control end) { check(false, "the page of the scripts has nothing for the focus"); break; }
            end.Focus(FocusState.Programmatic);
            await Task.Delay(100);
            check(ReferenceEquals(Focused(), end), $"the last thing of the page can have the focus, but it is on {Name()}");
            if (hides) end.Visibility = Visibility.Collapsed; else end.IsEnabled = false;
            await Stays($"the scripts when what has it is {(hides ? "hidden" : "switched off")}");
            if (hides) end.Visibility = Visibility.Visible; else end.IsEnabled = true;
            await Task.Delay(100);
        }
        // But whoever goes out of the page stays there: with a screen reader, and with Tab.
        Button? Running(DependencyObject item)
        {
            if (item is UIElement { Visibility: Visibility.Collapsed }) return null;
            if (item is Button { ActualWidth: > 0 } found && AutomationProperties.GetName(found) == "2 running") return found;
            for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) if (Running(VisualTreeHelper.GetChild(item, i)) is { } below) return below;
            return null;
        }
        (window.Page as IPlace)?.Land();
        await Task.Delay(100);
        if (Running(window.Content) is { } running)
        {
            FrameworkElementAutomationPeer.CreatePeerForElement(running)?.SetFocus();
            await Task.Delay(400);
            check(ReferenceEquals(Focused(), running), $"a screen reader can go to what is running, but the focus is on {Name()}");
        }
        else check(false, "nothing says what is running");
        (window.Page as IPlace)?.Land();
        await Task.Delay(100);
        for (var i = 0; i < 40 && InPage(); i++) await Press(tab);
        await Task.Delay(400);
        check(!InPage(), "Tab leads out of the page");
        (window.Page as IPlace)?.Land();
        await Task.Delay(100);
        window.Go("settings:backup");
        await Stays("the settings");
        for (var i = 0; i < 6 && Focused() is not ComboBox; i++) await Press(tab);
        check(Name() == "ComboBox Make them by themselves", $"Tab reaches the first setting, but the focus is on {Name()}");
        for (var i = 0; i < 6 && !Name().Contains("Choose the folder", StringComparison.Ordinal); i++) await Press(tab);
        check(Name().Contains("Choose the folder", StringComparison.Ordinal), $"and those below it, but the focus is on {Name()}");
        Console.WriteLine("ok   the first pages can be used with the keyboard alone");
        window.Go("home");
    }

    /// <summary>
    /// What still has a color of ours that only the other theme has. Whether it can be read by
    /// chance does not matter: it was not chosen again.
    /// </summary>
    private static SortedSet<string> Old(DependencyObject root, bool wasDark)
    {
        var all = Application.Current.Resources.MergedDictionaries[1].ThemeDictionaries;
        Dictionary<Windows.UI.Color, string> Of(string theme)
        {
            Dictionary<Windows.UI.Color, string> colors = [];
            foreach (var (key, value) in (ResourceDictionary)all[theme]) if (value is SolidColorBrush { Color.A: > 0 } brush) colors.TryAdd(brush.Color, $"{key}");
            return colors;
        }
        var (left, now) = (Of(wasDark ? "Default" : "Light"), Of(wasDark ? "Light" : "Default"));
        var old = left.Where(c => !now.ContainsKey(c.Key)).ToDictionary();
        SortedSet<string> found = [];
        Walk(root, root);
        return found;

        void Walk(DependencyObject item, DependencyObject part)
        {
            if (item is UIElement { Visibility: Visibility.Collapsed } or WebView2) return;
            if (item is UserControl or ContentDialog || item.GetType().Namespace == "Fleet.App.Controls") part = item;
            void Is(Brush? brush, string what)
            {
                if (brush is SolidColorBrush { Color: var color } && old.TryGetValue(color, out var name)) found.Add($"{part.GetType().Name} keeps {name} of the other theme for {what}");
            }
            string Said(string text) => $"“{text[..Math.Min(24, text.Length)]}”";
            switch (item)
            {
                case TextBlock text:
                    if (text.Text.Trim().Length == 0) break;
                    Is(text.Foreground, Said(text.Text));
                    foreach (var run in text.Inlines.OfType<Microsoft.UI.Xaml.Documents.Run>()) Is(run.ReadLocalValue(Microsoft.UI.Xaml.Documents.TextElement.ForegroundProperty) as Brush, Said(run.Text));
                    break;
                case IconElement icon: Is(icon.Foreground, "a sign"); break;
                case Microsoft.UI.Xaml.Shapes.Shape shape: Is(shape.Fill, "a shape"); Is(shape.Stroke, "a line"); break;
                case Border border: Is(border.Background, "a ground"); Is(border.BorderBrush, "an edge"); break;
                case Panel panel: Is(panel.Background, "a ground"); break;
                case ContentPresenter presenter: Is(presenter.Background, "a ground"); Is(presenter.BorderBrush, "an edge"); break;
            }
            for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) Walk(VisualTreeHelper.GetChild(item, i), part);
        }
    }

    /// <summary>
    /// The colors are switched while the page is open, as Windows does it in the evening. After that
    /// every text has to stand out from its ground, also in what opens: lists, menus, questions.
    /// </summary>
    private static async Task Readable(MainWindow window, string scene, bool dark, SortedSet<string> wrong)
    {
        string moment;
        if (Controls.Paint.HighContrast) return;
        // As the picture shows it, and then in the other colors.
        moment = "in its picture";
        See(window.Content, Controls.Paint.Color("Canvas"), "page");
        foreach (var popup in Popups()) See(popup, Controls.Paint.Color("Raise"), "what is open");
        moment = "after the colors changed";
        var rows = RowsInSight.Filled(window);
        window.Preferences.Theme = dark ? "light" : "dark";
        window.ApplyTheme();
        await Task.Delay(260);
        await Frames(3);
        if (RowsInSight.Filled(window) is var now && now != rows) wrong.Add($"{scene}: {rows} lines say something, but {now} after the colors changed");
        // On a busy machine some colors are still on their way; what stays wrong is wrong.
        var before = wrong.ToList();
        void Kept(DependencyObject item) => wrong.UnionWith(Old(item, dark).Select(o => $"{scene}: {o}"));
        Kept(window.Content);
        See(window.Content, Controls.Paint.Color("Canvas"), "page");
        if (wrong.Count > before.Count)
        {
            await Task.Delay(900);
            wrong.Clear();
            wrong.UnionWith(before);
            Kept(window.Content);
            See(window.Content, Controls.Paint.Color("Canvas"), "page");
        }
        // The pointer of the machine can rest on something. Its words are gone as soon as it moves, and with them the old colors.
        IEnumerable<DependencyObject> Popups() => VisualTreeHelper.GetOpenPopupsForXamlRoot(window.Content.XamlRoot).Select(p => p.Child).Where(c => c is not null and not ToolTip);
        foreach (var popup in Popups()) { Kept(popup); See(popup, Controls.Paint.Color("Raise"), "what is open"); }
        if (window.open is not null) return;
        List<Control> openers = [];
        void Collect(DependencyObject item)
        {
            if (item is UIElement { Visibility: Visibility.Collapsed }) return;
            if (item is ComboBox { IsEnabled: true } or Button { IsEnabled: true, Flyout: not null }) openers.Add((Control)item);
            for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) Collect(VisualTreeHelper.GetChild(item, i));
        }
        Collect(window.Content);
        foreach (var opener in openers.DistinctBy(o => $"{o.GetType().Name} {FrameworkElementAutomationPeer.CreatePeerForElement(o)?.GetName()}").Take(5))
        {
            // Something that was replaced meanwhile cannot be opened by anybody, and Windows fails at it later.
            if (!opener.IsLoaded) continue;
            if (opener is ComboBox list) list.IsDropDownOpen = true; else (opener as Button)?.Flyout.ShowAt(opener);
            await Task.Delay(140);
            foreach (var popup in Popups()) See(popup, Controls.Paint.Color("Raise"), $"what {FrameworkElementAutomationPeer.CreatePeerForElement(opener)?.GetName()} opens");
            if (opener is ComboBox open) open.IsDropDownOpen = false; else (opener as Button)?.Flyout.Hide();
            await Task.Delay(60);
        }

        void See(DependencyObject item, Windows.UI.Color below, string where)
        {
            if (item is UIElement { Visibility: Visibility.Collapsed } or UIElement { Opacity: < 0.1 } or Control { IsEnabled: false } or WebView2) return;
            var brush = item switch { Border b => b.Background, Panel p => p.Background, ContentPresenter c => c.Background, _ => null };
            if (brush is SolidColorBrush { Color: var color, Opacity: var opacity }) below = Over(color, opacity, below);
            // The sign of a message lies on its own colored circle.
            if (item is TextBlock { ActualWidth: > 0, Name: not "StandardIcon" } text)
            {
                // Parts of a line can have a color of their own.
                foreach (var (words, brushed) in text.Inlines.OfType<Microsoft.UI.Xaml.Documents.Run>().Select(r => (r.Text, r.ReadLocalValue(Microsoft.UI.Xaml.Documents.TextElement.ForegroundProperty) as Brush ?? text.Foreground)).DefaultIfEmpty((text.Text, text.Foreground)))
                    if (words.Trim().Length > 0 && brushed is SolidColorBrush ink && Contrast(Over(ink.Color, ink.Opacity * text.Opacity, below), below) is var far and < 2.4)
                        wrong.Add($"{scene}, {where}, {moment}: “{words[..Math.Min(24, words.Length)]}” does not stand out ({far:0.0})");
            }
            for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) See(VisualTreeHelper.GetChild(item, i), below, where);
        }
        static Windows.UI.Color Over(Windows.UI.Color top, double opacity, Windows.UI.Color below)
        {
            var share = top.A / 255.0 * opacity;
            byte Mix(byte a, byte b) => (byte)Math.Round(a * share + b * (1 - share));
            return Windows.UI.Color.FromArgb(255, Mix(top.R, below.R), Mix(top.G, below.G), Mix(top.B, below.B));
        }
        static double Contrast(Windows.UI.Color a, Windows.UI.Color b)
        {
            static double Light(Windows.UI.Color c)
            {
                static double Part(byte v) => v / 255.0 is var s && s <= 0.03928 ? s / 12.92 : Math.Pow((s + 0.055) / 1.055, 2.4);
                return 0.2126 * Part(c.R) + 0.7152 * Part(c.G) + 0.0722 * Part(c.B);
            }
            var (x, y) = (Light(a) + 0.05, Light(b) + 0.05);
            return Math.Max(x, y) / Math.Min(x, y);
        }
    }

    /// <summary>What the keyboard can reach and a screen reader would only call "button" or "edit".</summary>
    private static void Listen(DependencyObject item, string scene, SortedSet<string> silent)
    {
        if (item is UIElement { Visibility: Visibility.Collapsed }) return;
        if (item is Control { IsTabStop: true, IsEnabled: true } control && control is (ButtonBase or TextBox or PasswordBox or ComboBox or ListViewBase or ToggleSwitch or NumberBox or CheckBox or SelectorBar or SelectorItem or Controls.Timeline)
            && string.IsNullOrEmpty(FrameworkElementAutomationPeer.CreatePeerForElement(control)?.GetName())) silent.Add($"{scene} {control.GetType().Name} {control.Name}{(control is SelectorItem { Content: var of } ? $"of {of?.GetType().Name}" : "")}");
        for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) Listen(VisualTreeHelper.GetChild(item, i), scene, silent);
    }

    /// <summary>What is of this kind on the page that is shown.</summary>
    private static T? Shown<T>(DependencyObject? item, Func<T, bool> fits) where T : DependencyObject
    {
        if (item is null or UIElement { Visibility: Visibility.Collapsed }) return null;
        if (item is T it && fits(it)) return it;
        for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) if (Shown(VisualTreeHelper.GetChild(item, i), fits) is { } below) return below;
        return null;
    }

    /// <summary>Picks a line of the list that is shown as a click does, the first without a name.</summary>
    internal static bool Choose(MainWindow window, string? id = null)
    {
        window.Content.UpdateLayout();
        return Shown<Controls.Sheet>(window.Page, s => s.Count > 0)?.Choose(id) == true;
    }

    /// <summary>Opens the menu of a button.</summary>
    private static void Open(MainWindow window, string button)
    {
        if (Shown<Button>(window.Page, b => b.Flyout is not null && AutomationProperties.GetName(b) == button) is { } found) found.Flyout.ShowAt(found);
        else Console.WriteLine($"BAD  there is no button “{button}”");
    }

    /// <summary>Closes the menu that is open.</summary>
    private static void Hidden(MainWindow window)
    {
        foreach (var popup in VisualTreeHelper.GetOpenPopupsForXamlRoot(window.Content.XamlRoot)) popup.IsOpen = false;
    }

    /// <summary>Makes "install nginx" as a person would.</summary>
    private static void Fill(MainWindow window)
    {
        if ((window.Page as BookPage)?.Editor is not { } editor || window.Model.Books.Editor is not { } book || window.Model.Books.Catalog is not { } catalog) return;
        var row = editor.Add("package");
        book.Set(row.Step, catalog.Kind("package")!.Fields[0], new[] { "nginx" }.ToJson());
        editor.Changed(row);
        row = editor.Add("file");
        book.Set(row.Step, catalog.Kind("file")!.Fields[0], System.Text.Json.Nodes.JsonValue.Create("/var/www/html/index.html"));
        editor.Changed(row);
        editor.Open(1);
    }

    /// <summary>Ends the question that is open. The next one can only be asked when it is really gone.</summary>
    private static async Task Closed(MainWindow window)
    {
        window.open?.Hide();
        for (var i = 0; i < 60 && window.open is not null; i++) await Task.Delay(50);
        await Task.Delay(60);
    }

    /// <summary>A file for the pictures.</summary>
    private static readonly FileEntry Sample = new("shop.conf", "/etc/nginx/conf.d/shop.conf", false, false, 214, "");
    private const string SampleText = "server {\r    listen 443 ssl;\r    server_name shop.example.com;\r    client_max_body_size 64m;\r    proxy_read_timeout 120s;\r    location / {\r        proxy_pass http://127.0.0.1:3000;\r    }\r}\r";

    private static Task Do(Action work) { work(); return Task.CompletedTask; }

    private static FilesView View(MainWindow window) => ((FilesPage)window.Page!).View;
    private static async Task<IEnumerable<FileEntry>> DemoList(string folder) => (await ((IFiles)DemoFiles.All).Folder("", folder)).Entries.Select(e => e.ToEntry(Demo.Now));

    /// <summary>A folder in the files, with some of it chosen.</summary>
    private static async Task Files(MainWindow window, string server, string folder, params string[] chosen)
    {
        if (window.Page is not FilesPage) { window.Go("files"); await Task.Delay(400); }
        await View(window).Panels.Active.To(server, folder);
        View(window).Panels.Active.Choose(chosen);
        await Task.Delay(100);
    }

    private static async Task Server(MainWindow window, string name, Part part = Part.Summary)
    {
        if ((window.Page as ServerPage)?.Server != name) window.Go("home");
        await Task.Delay(100);
        window.Open(name, part);
    }

    /// <summary>Where the icons of the system and other pictures are on the screen. They have the colors they have.</summary>
    private static List<Native.Rect> Icons(MainWindow window)
    {
        List<Native.Rect> all = [];
        var corner = default(Native.Point);
        Native.ClientToScreen(window.Handle, ref corner);
        var scale = window.Content.XamlRoot.RasterizationScale;
        void Walk(DependencyObject item)
        {
            if (item is UIElement { Visibility: Visibility.Collapsed }) return;
            if (item is Image { ActualWidth: > 0 } picture)
            {
                var at = picture.TransformToVisual(window.Content).TransformBounds(new(0, 0, picture.ActualWidth, picture.ActualHeight));
                all.Add(new() { Left = corner.X + (int)(at.Left * scale) - 2, Top = corner.Y + (int)(at.Top * scale) - 2, Right = corner.X + (int)(at.Right * scale) + 2, Bottom = corner.Y + (int)(at.Bottom * scale) + 2 });
            }
            for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) Walk(VisualTreeHelper.GetChild(item, i));
        }
        Walk(window.Content);
        foreach (var popup in VisualTreeHelper.GetOpenPopupsForXamlRoot(window.Content.XamlRoot)) if (popup.Child is { } child) Walk(child);
        return all;
    }

    /// <summary>In front of everything, in the same place and size every time.</summary>
    public static void Stand(MainWindow window, int width, int height)
    {
        if (window.AppWindow.Presenter is OverlappedPresenter presenter) presenter.IsAlwaysOnTop = true;
        var scale = Native.GetDpiForWindow(window.Handle) / 96.0;
        window.AppWindow.MoveAndResize(new RectInt32(40, 20, (int)(width * scale), (int)(height * scale)));
        window.Activate();
    }

    /// <summary>What the screen shows where the window is, menus and backdrop included.</summary>
    public static async Task Shoot(nint window, string file, string scene = "", SortedSet<string>? wrong = null, IReadOnlyList<Native.Rect>? icons = null, Action<byte[], Native.Rect>? look = null)
    {
        const uint copyWithLayers = 0x40CC0020, frame = 9;
        Native.DwmGetWindowAttribute(window, frame, out var at, 16);
        int width = at.Right - at.Left, height = at.Bottom - at.Top;
        var bytes = Copy(at.Left, at.Top, width, height, copyWithLayers);
        // Color is for problems only: no blue of the system anywhere, whatever is picked, chosen or typed in.
        if (wrong is not null && !Controls.Paint.HighContrast && Blue(bytes, width, height, at, icons ?? []) is > 20 and var count) wrong.Add($"{scene}: {count} blue points");
        look?.Invoke(bytes, at);
        using var picture = CanvasBitmap.CreateFromBytes(CanvasDevice.GetSharedDevice(), bytes, width, height, DirectXPixelFormat.B8G8R8A8UIntNormalized);
        await picture.SaveAsync(file, CanvasBitmapFileFormat.Png);
        Console.WriteLine($"{Path.GetFileName(file)}: {width}x{height}");
    }

    private static int Blue(byte[] picture, int width, int height, Native.Rect frame, IReadOnlyList<Native.Rect> icons)
    {
        // The desktop shines through at the very edge.
        const int edge = 12;
        var count = 0;
        for (var y = edge; y < height - edge; y++)
            for (var x = edge; x < width - edge; x++)
            {
                var at = 4 * (y * width + x);
                int blue = picture[at], green = picture[at + 1], red = picture[at + 2];
                if (blue > red + 60 && blue > green + 15 && !icons.Any(i => x + frame.Left >= i.Left && x + frame.Left <= i.Right && y + frame.Top >= i.Top && y + frame.Top <= i.Bottom)) count++;
            }
        return count;
    }

    private static unsafe byte[] Copy(int x, int y, int width, int height, uint how)
    {
        var screen = Native.GetDC(0);
        var memory = Native.CreateCompatibleDC(screen);
        var header = new Native.BitmapHeader { Size = (uint)sizeof(Native.BitmapHeader), Width = width, Height = -height, Planes = 1, BitCount = 32 };
        var bitmap = Native.CreateDIBSection(screen, &header, 0, out var bits, 0, 0);
        var before = Native.SelectObject(memory, bitmap);
        Native.BitBlt(memory, 0, 0, width, height, screen, x, y, how);
        var bytes = new byte[width * height * 4];
        Marshal.Copy(bits, bytes, 0, bytes.Length);
        for (var i = 3; i < bytes.Length; i += 4) bytes[i] = 255;
        Native.SelectObject(memory, before);
        Native.DeleteObject(bitmap);
        Native.DeleteDC(memory);
        Native.ReleaseDC(0, screen);
        return bytes;
    }
}

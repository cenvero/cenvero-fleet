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
    internal static string Scene { get; private set; } = "";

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
            var scenes = new (string Name, bool Dark, Func<Task> Prepare)[]
            {
                ("1-overview", true, () => Do(() => window.Go("home"))),
                ("1b-overview-picked", true, () => Do(() => Pick("home", "db-01"))),
                ("1c-overview-lost", true, () => Do(() => Pick("home", "backup-01"))),
                ("1d-servers", true, () => Do(() => Pick("servers", "db-01"))),
                ("1d2-next", true, async () =>
                {
                    // The ground of the picked row on its way to the next one.
                    model.Mark(["queue-01"]);
                    await Task.Delay(1);
                    await Shoot(window.Handle, Path.Combine(folder, $"1d1-gliding{again}.png"));
                }),
                ("1e-servers-filter", true, () => Do(() => { model.Mark([]); (window.Page as ServersPage)?.Filter("web"); })),
                ("1f-servers-sorted", true, () => Do(() => { (window.Page as ServersPage)?.Filter(""); (window.Page as ServersPage)?.Servers.Head.Sort("disk"); })),
                ("1g-servers-several", true, () => Do(() => { (window.Page as ServersPage)?.Servers.Head.Sort("name"); model.Mark(["web-01", "web-02", "web-03"]); })),
                ("1h-servers-problems", true, () => Do(() => window.Go("servers:problems"))),
                ("1i-group", true, () => Do(() => window.Go("group:Staging"))),
                ("1k-there", true, async () =>
                {
                    // The page before is gone at once, and only the new one fades in.
                    window.Go("activity");
                    await Task.Delay(900);
                    window.Go("updates");
                    await Task.Delay(130);
                    await Shoot(window.Handle, Path.Combine(folder, $"1j-between{again}.png"));
                }),
                ("2-server", true, () => Server(window, "db-01")),
                ("2b-files", true, () => Server(window, "db-01", Part.Files)),
                ("2c-network", true, () => Server(window, "db-01", Part.Network)),
                ("2d-services", true, () => Server(window, "db-01", Part.Services)),
                ("2e-logs", true, () => Server(window, "db-01", Part.Logs)),
                ("2f-windows-server", true, () => Server(window, "stage-win")),
                ("3-activity", true, () => Do(() => window.Go("activity"))),
                ("4-updates", true, () => Do(() => window.Go("updates"))),
                ("4b-compare", true, () => Do(() => window.Go("compare"))),
                ("4c-run", true, () => Do(() => window.Go("run"))),
                ("4d-answers", true, () => Do(() => model.Runner.Pretend("uname -r", new(["web-01", "web-02"], "ok", 0, "6.14.0"), new(["web-03"], "ok", 0, "6.12.0"), new(["db-01"], "failed", 127, "sh: uname: not found")))),
                ("4e-files", true, () => Do(() => window.Go("files:build-01"))),
                ("4f-files-both", true, () => Do(() => (window.Page as FilesPage)?.Put("web-01", isLeft: false))),
                ("5-books", true, () => Do(() => { window.Preferences.Playbooks = "fleet"; window.Go("playbooks"); })),
                ("5b-new", true, () => Do(() => ((window.Page as AutomationPage)?.Now as PlaybooksPage)?.Make())),
                ("5c-book", true, () => Do(() => window.OpenBook(model.Books, "/fleet/playbooks/a-web-server.yaml"))),
                ("5d-asking", true, () => Do(() => window.OpenRun("ask"))),
                ("5e-run", true, () => Do(() => { if (model.Books.Run is { } run) model.Books.Answer(run, true); })),
                ("5f-editor", true, () => Do(() => { model.Books.Create("My web server", ""); window.ShowBook(model.Books); })),
                ("5g-step", true, () => Do(() => Fill(window))),
                ("5g2-settings", true, () => Do(() => (window.Page as BookPage)?.Editor?.Settle(own: true))),
                ("5h-problem", true, () => Do(() => { var editor = (window.Page as BookPage)?.Editor; editor?.Add("wait"); editor?.ShowProblems(); })),
                ("5i-ansible", true, () => Do(() => { model.Books.Discard(); model.Books.Delete(); window.Preferences.Playbooks = "ansible"; window.Go("playbooks"); })),
                ("5j-ansible-run", true, () => Do(() => window.OpenBook(model.Playbooks, "/a/patch-debian.yml"))),
                ("5k-run-of-many", true, () => Do(() => { model.Playbooks.Show(Demo.Library, Demo.RunOn(14)); })),
                ("5l-run-of-one", true, () => Do(() => { model.Playbooks.Show(Demo.Library, Demo.RunOn(1)); })),
                ("30-tunnels", true, () => Do(() => window.Go("tunnels"))),
                ("30b-new-tunnel", true, () => Do(() => window.Go("tunnel:db-01"))),
                ("30d-no-tunnel", true, () => Do(() => { model.Pretend([.. Demo.Servers.Select(s => s.Name == "stage-01" ? s with { CallsHome = true } : s)]); window.Go("tunnel:stage-01"); })),
                ("30e-critical", true, () => Do(() => { model.Judge(new(new(50, 80), new(50, 70), new(80, 90), 6)); window.Go("servers"); })),
                ("31-schedules", true, () => Do(() => { model.Pretend(Demo.Servers); model.Judge(Demo.Limits); window.Go("schedules"); })),
                ("31b-new-schedule", true, () => Do(() => ((window.Page as TabsPage)?.Now as IPart)?.Make())),
                ("31c-jobs", true, () => Do(() => window.Go("jobs"))),
                ("31d-new-job", true, () => Do(() => ((window.Page as TabsPage)?.Now as IPart)?.Make())),
                ("32-access", true, () => Do(() => window.Go("access"))),
                ("32b-new-access", true, () => Do(() => ((window.Page as TabsPage)?.Now as IPart)?.Make())),
                ("32c-token", true, () => Do(() => (window.open as NewAccessDialog)?.Pretend("Mira"))),
                ("33-secrets", true, async () => { await Closed(window); window.Go("secrets"); }),
                ("33b-new-secret", true, () => Do(() => ((window.Page as TabsPage)?.Now as IPart)?.Make())),
                ("33c-rules", true, () => Do(() => window.Go("rules"))),
                ("33d-keys", true, () => Do(() => window.Go("keys"))),
                ("33e-new-key", true, () => Do(() => _ = window.Present(new KeyDialog(isMove: false)))),
                ("33f-log", true, async () => { await Closed(window); window.Go("log"); }),
                ("34-guard", true, () => Do(() => { window.Go("home"); model.Features.Show(withGuards: true); })),
                ("34b-new-guard", true, () => Do(() => _ = window.Present(new GuardDialog("db-01")))),
                ("34c-guard-light", false, async () => { await Closed(window); }),
                ("35-network", true, async () => { await Closed(window); model.Features.Show(withGuards: false); await Server(window, "db-01", Part.Network); }),
                ("35b-open-port", true, () => Do(() => _ = window.Present(new PortDialog("db-01", true, () => { })))),
                ("35c-health", true, async () => { await Closed(window); await Server(window, "db-01", Part.Health); }),
                ("35d-changed", true, () => Server(window, "web-01", Part.Changes)),
                ("35e-watch", true, () => Do(() => _ = window.Present(new WatchDialog("web-01", ["/etc/nginx/conf.d/shop.conf"])))),
                ("36-machines", true, async () => { await Closed(window); window.Go("servers"); (window.Page as ServersPage)?.AsMachines(true); }),
                ("36b-same", true, () => Do(() => { (window.Page as ServersPage)?.AsMachines(false); window.Go("files"); (window.Page as FilesPage)?.Same(true); })),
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
                ("37b-new-script", true, () => Do(() => ((window.Page as TabsPage)?.Now as IPart)?.Make())),
                ("37c-templates", true, () => Do(() => window.Go("templates"))),
                ("37d-template-plan", true, () => Do(() => { window.Go("templates"); ((window.Page as TabsPage)?.Now as TemplatesView)?.Pretend("stage-01"); })),
                ("37e-change-template", true, () => Do(() => ((window.Page as TabsPage)?.Now as TemplatesView)?.Edit("web"))),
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
                ("7c-servers-light", false, () => Do(() => Pick("servers", "db-01"))),
                ("8-updates-light", false, () => Do(() => window.Go("updates"))),
                ("8b-marked", false, () => Do(() => Pick("home", "web-01", "web-02", "web-03"))),
                ("8c-question", false, () => Do(() => jobs.Ask("service", ["web-01", "web-02", "web-03"], ("action", "restart")))),
                ("8d-jobs", true, () => Do(() => { window.open?.Hide(); model.Mark([]); window.ShowJobs(); })),
                ("8e-restart", true, () => Do(() => { window.HideJobs(); jobs.Ask("restart", ["db-01"]); })),
                ("8e2-command", true, async () => { await Task.Delay(500); (window.open as JobDialog)?.Unfold(); }),
                ("9-server-light", false, () => { window.open?.Hide(); return Server(window, "db-01"); }),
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
                ("20b-smallest", true, () => Do(() => Stand(window, 820, 560))),
                ("21-small-server", true, () => { Stand(window, 1000, 700); return Server(window, "db-01"); }),
                ("22-add-server", true, () => Do(() => { Stand(window, 1440, 940); window.Go("home"); window.AddServer(); })),
                ("22b-adding", true, () => Do(() => (window.open as AddServerDialog)?.Pretend())),
            };
            // A few of them again with other settings of the display, see scripts/pictures.ps1.
            if (again is not null)
            {
                Stand(window, 1240, 690);
                scenes = [.. scenes.Where(s => s.Name is "1-overview" or "1b-overview-picked" or "1d-servers" or "2-server" or "2b-files" or "2d-services" or "3-activity" or "4-updates" or "4b-compare" or "4d-answers" or "5-books" or "5d-asking" or "5e-run" or "5g-step" or "12b-approvals" or "13-settings" or "30-tunnels" or "31-schedules" or "32-access" or "33c-rules" or "34-guard" or "35-network" or "35d-changed" or "37-scripts" or "37d-template-plan" or "38-notifications" or "38b-new-place" or "38c-warnings" or "38d-backup" or "38g-fleet" or "39-firewall" or "39b-code" or "39d-agents" or "7-overview-light" or "8b-marked" or "8c-question" or "9-server-light")];
            }
            var silent = new SortedSet<string>();
            await Quick(window, silent);
            foreach (var (name, dark, prepare) in scenes)
            {
                Scene = $"before {name}";
                window.Preferences.Theme = dark ? "dark" : "light";
                window.ApplyTheme();
                await prepare();
                Scene = $"at {name}";
                await Task.Delay(900);
                // On a busy machine a dialog takes longer.
                var isLate = false;
                for (var i = 0; i < 50 && window.open is { } dialog && !(dialog.IsLoaded && dialog.ActualHeight > 0); i++) { isLate = true; await Task.Delay(100); }
                if (isLate || window.open is not null) await Task.Delay(500);
                await Shoot(window.Handle, Path.Combine(folder, name + again + ".png"));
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
            await Alive(window, silent);
            Console.WriteLine(silent.Count == 0 ? "ok   a screen reader has a name for everything one can reach" : $"BAD  not as it should be: {string.Join("; ", silent)}");
            if (again is not null) Native.End(silent.Count > 0 ? 1 : 0);
            foreach (var light in new[] { false, true })
            {
                window.Preferences.Theme = light ? "light" : "dark";
                window.ApplyTheme();
                if (!light) { window.OpenTerminal("web-01"); window.OpenTerminal("db-01"); }
                await window.Terminals!.Panel("db-01")!.Size().WaitAsync(TimeSpan.FromSeconds(90));
                await Task.Delay(1200);
                await Shoot(window.Handle, Path.Combine(folder, light ? "15b-terminal-light.png" : "15-terminal.png"));
            }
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

    /// <summary>After all the pictures, so that no frame of the focus is in them.</summary>
    private static async Task Alive(MainWindow window, SortedSet<string> wrong)
    {
        var model = window.Model;
        window.Zoom(0);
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
            Stand(window, 1000, 700);
            await Task.Delay(500);
            Stand(window, 1440, 940);
            await Task.Delay(400);
        }
        Scene = "with the keyboard";
        window.Go("activity");
        window.Go("home");
        await Task.Delay(400);
        // The tree has a circle for everything, and its signals run only while somebody can see them.
        void Check(bool right, string what) { if (!right) { wrong.Add(what); Console.WriteLine($"BAD  {what}"); } }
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
        check(!InTree() && Focused() is Button, $"after the tree come the problems, but the focus is on {Name()}");
        for (var i = 0; i < 24 && Focused() is not ListViewItem; i++) await Press(tab);
        check(Focused() is ListViewItem, $"Tab reaches the servers, but the focus is on {Name()}");
        await Press(down);
        check(model.Marked.Count == 1, $"an arrow picks a server, but {model.Marked.Count} are picked and the focus is on {Name()}");
        var picked = model.Marked.FirstOrDefault();
        await Press(enter);
        check((window.Page as ServerPage)?.Server == picked && picked is not null, $"Return opens {picked}, but the page is {window.Page}");
        for (var i = 0; i < 20 && !InPage(); i++) await Task.Delay(80);
        check(InPage(), $"the focus goes along to the server, but it is on {Name()}");
        await Press(left, alt);
        check(window.Page is OverviewPage && model.Marked.Count == 1 && model.Marked.Contains(picked ?? ""), $"Alt and left goes back to what was picked, but the page is {window.Page} with {model.Marked.Count}");
        for (var i = 0; i < 20 && Focused() is not ListViewItem; i++) await Task.Delay(80);
        check(Focused() is ListViewItem && Name().Contains(picked ?? "-", StringComparison.Ordinal), $"the focus is back on {picked}, but it is on {Name()}");
        await Press((byte)'2', control);
        check(window.Page is ServersPage, $"Ctrl+2 are the servers, but the page is {window.Page}");
        foreach (var (at, page) in new[] { typeof(OverviewPage), typeof(ServersPage), typeof(ActivityPage), typeof(UpdatesPage), typeof(ApprovalsPage), typeof(TerminalPage), typeof(FilesPage), typeof(TunnelsPage), typeof(AutomationPage) }.Index())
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
        for (var i = 0; i < 12 && Focused() is not ListViewItem; i++) await Press(tab);
        await Press(down);
        check(Focused() is ListViewItem && Name().Contains("renew-certificates", StringComparison.Ordinal), $"an arrow goes to the next script, but the focus is on {Name()}");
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
        window.Preferences.Theme = dark ? "light" : "dark";
        window.ApplyTheme();
        await Task.Delay(260);
        // On a busy machine some colors are still on their way; what stays wrong is wrong.
        var before = wrong.ToList();
        See(window.Content, Controls.Paint.Color("Canvas"), "page");
        if (wrong.Count > before.Count)
        {
            await Task.Delay(900);
            wrong.Clear();
            wrong.UnionWith(before);
            See(window.Content, Controls.Paint.Color("Canvas"), "page");
        }
        IEnumerable<DependencyObject> Popups() => VisualTreeHelper.GetOpenPopupsForXamlRoot(window.Content.XamlRoot).Select(p => p.Child).OfType<DependencyObject>();
        foreach (var popup in Popups()) See(popup, Controls.Paint.Color("Raise"), "what is open");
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

    private static Task Do(Action work) { work(); return Task.CompletedTask; }

    private static async Task Server(MainWindow window, string name, Part part = Part.Summary)
    {
        if ((window.Page as ServerPage)?.Server != name) window.Go("home");
        await Task.Delay(100);
        window.Open(name, part);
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
    public static async Task Shoot(nint window, string file)
    {
        const uint copyWithLayers = 0x40CC0020, frame = 9;
        Native.DwmGetWindowAttribute(window, frame, out var at, 16);
        int width = at.Right - at.Left, height = at.Bottom - at.Top;
        var bytes = Copy(at.Left, at.Top, width, height, copyWithLayers);
        using var picture = CanvasBitmap.CreateFromBytes(CanvasDevice.GetSharedDevice(), bytes, width, height, DirectXPixelFormat.B8G8R8A8UIntNormalized);
        await picture.SaveAsync(file, CanvasBitmapFileFormat.Png);
        Console.WriteLine($"{Path.GetFileName(file)}: {width}x{height}");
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

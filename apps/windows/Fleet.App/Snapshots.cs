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
                ("2-server", true, () => Server(window, "db-01")),
                ("2b-files", true, () => Server(window, "db-01", Part.Files)),
                ("2c-network", true, () => Server(window, "db-01", Part.Network)),
                ("2d-services", true, () => Server(window, "db-01", Part.Services)),
                ("2e-logs", true, () => Server(window, "db-01", Part.Logs)),
                ("2f-windows-server", true, () => Server(window, "stage-win")),
                ("3-activity", true, () => Do(() => window.Go("activity"))),
                ("4-updates", true, () => Do(() => window.Go("updates"))),
                ("4b-compare", true, () => Do(() => window.Go("compare"))),
                ("5-books", true, () => Do(() => window.Go("playbooks"))),
                ("5b-book", true, () => Do(() => window.OpenBook(model.Books, "/fleet/playbooks/a-web-server.yaml"))),
                ("5c-asking", true, () => Do(() => window.OpenRun("ask"))),
                ("5d-run", true, () => Do(() => { if (model.Books.Run is { } run) model.Books.Answer(run, true); })),
                ("5e-new", true, () => Do(() => { model.Books.Create("My web server", ""); window.ShowBook(model.Books); })),
                ("5f-step", true, () => Do(() => Fill(window))),
                ("5g-problem", true, () => Do(() => { var editor = (window.Page as BookPage)?.Editor; editor?.Add("wait"); editor?.ShowProblems(); })),
                ("5h-ansible", true, () => Do(() => { model.Books.Discard(); model.Books.Delete(); window.Preferences.Playbooks = "ansible"; window.Go("playbooks"); })),
                ("5i-ansible-run", true, () => Do(() => window.OpenBook(model.Playbooks, "/a/patch-debian.yml"))),
                ("6-search", true, () => Do(() => { window.Go("home"); window.Find("db"); })),
                ("7-overview-light", false, () => Do(() => { window.EndSearch(); window.Go("home"); })),
                ("7b-overview-picked-light", false, () => Do(() => model.Mark(["db-01"]))),
                ("7c-servers-light", false, () => Do(() => Pick("servers", "db-01"))),
                ("8-updates-light", false, () => Do(() => window.Go("updates"))),
                ("8b-marked", false, () => Do(() => Pick("home", "web-01", "web-02", "web-03"))),
                ("8c-question", false, () => Do(() => jobs.Ask("service", ["web-01", "web-02", "web-03"], ("action", "restart")))),
                ("8d-jobs", true, () => Do(() => { window.open?.Hide(); model.Mark([]); window.ShowJobs(); })),
                ("8e-restart", true, () => Do(() => { window.HideJobs(); jobs.Ask("restart", ["db-01"]); })),
                ("9-server-light", false, () => { window.open?.Hide(); return Server(window, "db-01"); }),
                ("9b-compare-light", false, () => Do(() => window.Go("compare"))),
                ("10-welcome", true, () => Do(() => model.Setup = new(SetupKind.Missing))),
                ("11-installing", true, () => Do(() => model.Setup = new(SetupKind.Installing, "", 1))),
                ("11b-ready", true, () => Do(() => model.Setup = new(SetupKind.Fresh))),
                ("12-approvals", false, () => Do(() => { model.Setup = new(SetupKind.Ready); window.Go("approvals"); })),
                ("13-settings", true, () => Do(() => window.Go("settings"))),
                ("16-activity-light", false, () => Do(() => window.Go("activity"))),
                ("17-books-light", false, () => Do(() => { window.Preferences.Playbooks = "fleet"; window.Go("playbooks"); })),
                ("17b-book-light", false, () => Do(() => window.OpenBook(model.Books, "/fleet/playbooks/release-the-shop.yaml"))),
                ("17c-editor-light", false, () => Do(() => { model.Books.Edit(); (window.Page as BookPage)?.Editor?.Open(1); })),
                ("18-zoomed", true, () => Do(() => { model.Books.Discard(); window.Go("home"); window.Zoom(1); window.Zoom(1); window.Zoom(1); })),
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
                scenes = [.. scenes.Where(s => s.Name is "1-overview" or "1b-overview-picked" or "1d-servers" or "2-server" or "2b-files" or "2d-services" or "3-activity" or "4-updates" or "4b-compare" or "5-books" or "5b-book" or "5c-asking" or "5e-new" or "5f-step" or "7-overview-light" or "8b-marked" or "8c-question" or "9-server-light")];
            }
            var silent = new SortedSet<string>();
            await Quick(window, silent);
            foreach (var (name, dark, prepare) in scenes)
            {
                window.Preferences.Theme = dark ? "dark" : "light";
                window.ApplyTheme();
                await prepare();
                await Task.Delay(900);
                await Shoot(window.Handle, Path.Combine(folder, name + again + ".png"));
                Listen(window.Content, name, silent);
            }
            Console.WriteLine(silent.Count == 0 ? "ok   a screen reader has a name for everything one can reach" : $"BAD  no name for a screen reader: {string.Join("; ", silent)}");
            if (again is not null) Native.End(silent.Count > 0 ? 1 : 0);
            window.open?.Hide();
            window.OpenTerminal("db-01");
            await window.Terminal("db-01")!.Panel.Size().WaitAsync(TimeSpan.FromSeconds(30));
            await Task.Delay(1200);
            Front(window.Terminal("db-01")!);
            await Task.Delay(300);
            await Shoot(WinRT.Interop.WindowNative.GetWindowHandle(window.Terminal("db-01")!), Path.Combine(folder, "15-terminal.png"));
            window.Terminal("db-01")!.Close();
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
        await Measure("filtering 300", () => (window.Page as ServersPage)?.Filter("db"));
        await Measure("sorting 300", () => { (window.Page as ServersPage)?.Filter(""); (window.Page as ServersPage)?.Servers.Head.Sort("cpu"); });
        await Measure("the overview of 300", () => window.Go("home"));
        (window.Page as ServersPage)?.Servers.Head.Sort("cpu");
        model.Pretend(Demo.Servers);
        await Measure("the overview", () => window.Go("activity"));
        await Measure("back to it", () => window.Go("home"));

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
            for (DependencyObject? item = Focused(); item is not null; item = VisualTreeHelper.GetParent(item)) if (ReferenceEquals(item, window.Page)) return true;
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
        check(InPage(), $"the focus goes along to the server, but it is on {Name()}");
        await Press(left, alt);
        check(window.Page is OverviewPage && model.Marked.Count == 1 && model.Marked.Contains(picked ?? ""), $"Alt and left goes back to what was picked, but the page is {window.Page} with {model.Marked.Count}");
        check(Focused() is ListViewItem && Name().Contains(picked ?? "-", StringComparison.Ordinal), $"the focus is back on {picked}, but it is on {Name()}");
        await Press((byte)'2', control);
        check(window.Page is ServersPage, $"Ctrl+2 are the servers, but the page is {window.Page}");
        await Press((byte)'F', control);
        check(Focused() is TextBox, $"Ctrl+F is the filter, but the focus is on {Name()}");
        await Press(down);
        check(model.Marked.Count == 1, $"down from the filter picks the first server, but {model.Marked.Count} are picked and the focus is on {Name()}");
        await Press(escape);
        check(model.Marked.Count == 0, "Escape picks none");
        Console.WriteLine("ok   the first pages can be used with the keyboard alone");
        window.Go("home");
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
        row.IsOpen = false;
        row.IsOpen = true;
    }

    private static Task Do(Action work) { work(); return Task.CompletedTask; }

    private static async Task Server(MainWindow window, string name, Part part = Part.Summary)
    {
        if ((window.Page as ServerPage)?.Server != name) window.Go("home");
        await Task.Delay(100);
        window.Open(name, part);
    }

    /// <summary>The main window is always on top for its pictures; another one has to be, too.</summary>
    public static void Front(Window window)
    {
        if (window.AppWindow.Presenter is OverlappedPresenter presenter) presenter.IsAlwaysOnTop = true;
        window.Activate();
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

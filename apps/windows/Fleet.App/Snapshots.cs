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
            void Marked(params string[] servers) { window.Go("home"); model.Mark(servers); }
            var scenes = new (string Name, bool Dark, Func<Task> Prepare)[]
            {
                ("1-fleet", true, () => Do(() => window.Go("home"))),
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
                ("7-fleet-light", false, () => Do(() => { window.EndSearch(); window.Go("home"); })),
                ("8-updates-light", false, () => Do(() => window.Go("updates"))),
                ("8b-marked", false, () => Do(() => Marked("web-01", "web-02", "web-03"))),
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
                ("17d-lines", true, () => Do(() => { model.Books.Discard(); window.Preferences.Lines = true; window.Go("home"); })),
                ("19-group-problem", true, () => Do(() => { window.Preferences.Lines = null; window.Go("group:Staging"); model.Notice = new("backup-01 did not answer: connection refused", "Check that it is switched on and that its agent runs.", IsProblem: true); })),
                ("20-small", true, () => Do(() => { model.Notice = null; window.Go("home"); Stand(window, 1000, 700); })),
                ("21-small-server", true, () => Server(window, "db-01")),
                ("22-add-server", true, () => Do(() => { Stand(window, 1440, 940); window.Go("home"); window.AddServer(); })),
                ("22b-adding", true, () => Do(() => (window.open as AddServerDialog)?.Pretend())),
            };
            // A few of them again with other settings of the display, see scripts/pictures.ps1.
            var again = Environment.GetEnvironmentVariable("FLEET_SNAPSHOTS_AGAIN");
            if (again is not null)
            {
                Stand(window, 1240, 690);
                scenes = [.. scenes.Where(s => s.Name is "1-fleet" or "2-server" or "2b-files" or "2d-services" or "3-activity" or "4-updates" or "4b-compare" or "5-books" or "5b-book" or "5c-asking" or "5e-new" or "5f-step" or "7-fleet-light" or "8b-marked" or "8c-question" or "9-server-light")];
            }
            var silent = new SortedSet<string>();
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

    /// <summary>What the keyboard can reach and a screen reader would only call "button" or "edit".</summary>
    private static void Listen(DependencyObject item, string scene, SortedSet<string> silent)
    {
        if (item is UIElement { Visibility: Visibility.Collapsed }) return;
        if (item is Control { IsTabStop: true, IsEnabled: true } control && control is (ButtonBase or TextBox or PasswordBox or ComboBox or ListViewBase or ToggleSwitch or NumberBox or CheckBox or SelectorBar or Controls.Timeline)
            && string.IsNullOrEmpty(FrameworkElementAutomationPeer.CreatePeerForElement(control)?.GetName())) silent.Add($"{scene} {control.GetType().Name} {control.Name}");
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

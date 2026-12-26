// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Runtime.InteropServices;
using Fleet.App.Views;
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
            var scenes = new (string Name, bool Dark, Func<Task> Prepare)[]
            {
                ("1-fleet", true, () => Do(() => window.Go("home"))),
                ("2-server", true, () => Server(window)),
                ("3-activity", true, () => Do(() => window.Go("activity"))),
                ("4-run", true, () => Do(() => window.Go("run"))),
                ("5-playbooks", true, () => Do(() => window.Go("playbooks"))),
                ("6-search", true, () => Do(() => { window.Go("home"); window.Find("db"); })),
                ("7-fleet-light", false, () => Do(() => { window.EndSearch(); window.Go("home"); })),
                ("8-run-light", false, () => Do(() => window.Go("run"))),
                ("9-server-light", false, () => Server(window)),
                ("10-welcome", true, () => Do(() => model.Setup = new(SetupKind.Missing))),
                ("11-installing", true, () => Do(() => model.Setup = new(SetupKind.Installing, "", 1))),
                ("11b-ready", true, () => Do(() => model.Setup = new(SetupKind.Fresh))),
                ("12-approvals", false, () => Do(() => { model.Setup = new(SetupKind.Ready); window.Go("approvals"); })),
                ("13-settings", true, () => Do(() => window.Go("settings"))),
                ("13-settings-light", false, () => Do(() => { })),
                ("14-services", false, () => Tool(window, 1)),
                ("15-logs", true, () => Tool(window, 2)),
                ("16-activity-light", false, () => Do(() => window.Go("activity"))),
                ("17-playbooks-light", false, () => Do(() => window.Go("playbooks"))),
                ("18-group", true, () => Do(() => { window.Go("group:Staging"); model.Notice = new("stage-01 answers again"); })),
                ("19-problem", true, () => Do(() => model.Notice = new("backup-01 did not answer: connection refused", "Check that it is switched on and that its agent runs.", IsProblem: true))),
                ("24-windows-server", true, () => Do(() => { model.Notice = null; window.Go("home"); window.Open("stage-win"); })),
                ("20-small", true, () => Do(() => { model.Notice = null; window.Go("home"); Stand(window, 1000, 700); })),
                ("21-small-server", true, () => Server(window)),
                ("22-add-server", true, () => Do(() => { Stand(window, 1440, 940); window.Go("home"); window.AddServer(); })),
            };
            // A few of them again with other settings of the display, see scripts/pictures.ps1.
            var again = Environment.GetEnvironmentVariable("FLEET_SNAPSHOTS_AGAIN");
            if (again is not null)
            {
                Stand(window, 1240, 690);
                scenes = [.. scenes.Where(s => s.Name is "1-fleet" or "2-server" or "3-activity" or "4-run" or "5-playbooks" or "7-fleet-light" or "9-server-light" or "12-approvals" or "13-settings")];
            }
            var silent = new SortedSet<string>();
            foreach (var (name, dark, prepare) in scenes)
            {
                window.Preferences.Theme = dark ? "dark" : "light";
                window.ApplyTheme();
                await prepare();
                await Task.Delay(1400);
                await Shoot(window.Handle, Path.Combine(folder, name + again + ".png"));
                Listen(window.Content, name, silent);
            }
            Console.WriteLine(silent.Count == 0 ? "ok   a screen reader has a name for everything one can reach" : $"BAD  no name for a screen reader: {string.Join("; ", silent)}");
            if (again is not null) Native.End(silent.Count > 0 ? 1 : 0);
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
        if (item is Control { IsTabStop: true, IsEnabled: true } control && control is (ButtonBase or TextBox or PasswordBox or ComboBox or ListViewBase or ToggleSwitch or NumberBox or Controls.Timeline)
            && string.IsNullOrEmpty(FrameworkElementAutomationPeer.CreatePeerForElement(control)?.GetName())) silent.Add($"{scene} {control.GetType().Name} {control.Name}");
        for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) Listen(VisualTreeHelper.GetChild(item, i), scene, silent);
    }

    private static Task Do(Action work) { work(); return Task.CompletedTask; }

    private static async Task Server(MainWindow window)
    {
        window.Go("home");
        await Task.Delay(200);
        window.Open("db-01");
        await Task.Delay(500);
        // Edge starts its processes the first time.
        if ((window.Page as ServerPage)?.Terminal is { } terminal) await terminal.Size().WaitAsync(TimeSpan.FromSeconds(30));
    }

    private static async Task Tool(MainWindow window, int number)
    {
        await Server(window);
        (window.Page as ServerPage)?.Choose(number);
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

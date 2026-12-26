// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Views;
using Microsoft.UI.Windowing;
using Windows.Graphics;

namespace Fleet.App;

/// <summary>The terminal on one server, in a window that is opened on purpose.</summary>
public sealed partial class TerminalWindow : Window
{
    public TerminalWindow(MainWindow main, string server)
    {
        InitializeComponent();
        ExtendsContentIntoTitleBar = true;
        SetTitleBar(Bar);
        AppWindow.SetIcon(Path.Combine(AppContext.BaseDirectory, "Assets", "Fleet.ico"));
        AppWindow.TitleBar.PreferredTheme = TitleBarTheme.Dark;
        Title = Bar.Title = server;
        Bar.Subtitle = main.Model.Server(server)?.Platform ?? "Terminal";

        // Beside the main window's corner, so that both can be seen; every next one a little further.
        var scale = Native.GetDpiForWindow(WinRT.Interop.WindowNative.GetWindowHandle(this)) / 96.0;
        int width = (int)(860 * scale), height = (int)(560 * scale), step = (int)(32 * scale);
        var (at, size) = (main.AppWindow.Position, main.AppWindow.Size);
        var area = DisplayArea.GetFromWindowId(main.AppWindow.Id, DisplayAreaFallback.Nearest).WorkArea;
        int x = at.X + (size.Width - width) / 2 + step * (opened % 5), y = at.Y + (size.Height - height) / 2 + step * (opened % 5);
        opened++;
        AppWindow.MoveAndResize(new RectInt32(Math.Clamp(x, area.X, Math.Max(area.X, area.X + area.Width - width)), Math.Clamp(y, area.Y, Math.Max(area.Y, area.Y + area.Height - height)), width, height));
        if (AppWindow.Presenter is OverlappedPresenter presenter) (presenter.PreferredMinimumWidth, presenter.PreferredMinimumHeight) = ((int)(420 * scale), (int)(260 * scale));

        Terminal.TakesFocus = true;
        var started = false;
        Terminal.Loaded += (_, _) => { if (!started) { started = true; Terminal.Open(server, main.Model.Client); } };
        Closed += (_, _) => Terminal.Shut();
    }

    private static int opened;

    internal TerminalPanel Panel => Terminal;
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Fleet.App.Views;
using Microsoft.UI.Windowing;
using Microsoft.UI.Xaml.Controls.Primitives;
using Microsoft.UI.Xaml.Input;
using Windows.Graphics;

namespace Fleet.App;

/// <summary>A floating terminal: a shell on a server in a window of its own, which stays while somebody works on in the main window. It has this name and this sign wherever it can be opened.</summary>
public sealed partial class TerminalWindow : Window
{
    public const string Called = "Floating terminal", Glyph = "\uE78B", Keys = "Ctrl+Shift+T", About = "In a window of its own. It stays while you do something else";
    private readonly MainWindow main;
    private readonly Grid root = new() { RowDefinitions = { new() { Height = GridLength.Auto }, new() } };
    private readonly TitleBar bar = new();
    /// <summary>With its words: a sign alone is not found.</summary>
    private readonly ToggleButton pin = new() { Height = 32, Padding = new(10, 0, 10, 0), VerticalAlignment = VerticalAlignment.Center, Content = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 7, Children = { new FontIcon { Glyph = "\uE718", FontSize = 13 }, new TextBlock { Text = "Keep in front" } } } };

    public TerminalWindow(MainWindow main, string server, int at)
    {
        (this.main, Server) = (main, server);
        Panel = new() { TakesFocus = true };
        Grid.SetRow(Panel, 1);
        root.Children.Add(bar);
        root.Children.Add(Panel);
        Content = root;
        ExtendsContentIntoTitleBar = true;
        SetTitleBar(bar);
        AppWindow.SetIcon(Path.Combine(AppContext.BaseDirectory, "Assets", "Fleet.ico"));
        AutomationProperties.SetName(pin, "Keep in front");
        pin.Click += (_, _) => Hold(pin.IsChecked == true);
        bar.RightHeader = pin;
        KeyboardAccelerator close = new() { Key = Windows.System.VirtualKey.W, Modifiers = Windows.System.VirtualKeyModifiers.Control | Windows.System.VirtualKeyModifiers.Shift };
        close.Invoked += (_, args) => { args.Handled = true; Close(); };
        root.KeyboardAccelerators.Add(close);
        root.KeyboardAcceleratorPlacementMode = KeyboardAcceleratorPlacementMode.Hidden;
        var scale = Native.GetDpiForWindow(WinRT.Interop.WindowNative.GetWindowHandle(this)) / 96.0;
        if (AppWindow.Presenter is OverlappedPresenter presenter) (presenter.PreferredMinimumWidth, presenter.PreferredMinimumHeight) = ((int)(420 * scale), (int)(240 * scale));
        // At the lower right of the main window, each a little beside the one before, and all of it on the display.
        var area = DisplayArea.GetFromWindowId(main.AppWindow.Id, DisplayAreaFallback.Primary).WorkArea;
        var (from, size) = (main.AppWindow.Position, main.AppWindow.Size);
        int width = Math.Min((int)(720 * scale), area.Width), height = Math.Min((int)(440 * scale), area.Height), step = (int)(28 * scale) * (at % 6);
        AppWindow.MoveAndResize(new RectInt32(Math.Clamp(from.X + size.Width - width - (int)(24 * scale) - step, area.X, area.X + area.Width - width), Math.Clamp(from.Y + size.Height - height - (int)(48 * scale) - step, area.Y, area.Y + area.Height - height), width, height));
        Panel.Changed += Show;
        Panel.Loaded += Begin;
        // Its shell ends with it, however it is closed.
        Closed += (_, _) => { main.Model.PropertyChanged -= Changed; _ = Panel.Shut(); main.Forget(this); };
        main.Model.PropertyChanged += Changed;
        Redraw();
        Show();
        Rise();
    }

    public string Server { get; }
    /// <summary>For the test.</summary>
    internal TerminalPanel Panel { get; }
    /// <summary>Closes it. Done once the shell is closed on the server, too.</summary>
    internal Task Finish()
    {
        var end = Panel.Shut();
        Close();
        return end;
    }

    /// <summary>What the window is called, for the test.</summary>
    internal string Words => bar.Title;

    private void Begin(object sender, RoutedEventArgs args)
    {
        Panel.Loaded -= Begin;
        Panel.Open(Server, main.Model.Client);
    }

    /// <summary>In front of everything, also when it was made small.</summary>
    public void Reveal()
    {
        if (AppWindow.Presenter is OverlappedPresenter { State: OverlappedPresenterState.Minimized } presenter) presenter.Restore();
        AppWindow.MoveInZOrderAtTop();
        Activate();
        Native.SetForegroundWindow(WinRT.Interop.WindowNative.GetWindowHandle(this));
        Panel.Land();
    }

    /// <summary>Whether this one, and no other, stays above all windows, also those of other programs. It is remembered for the server.</summary>
    internal void Hold(bool inFront)
    {
        main.Preferences.InFront.Remove(Server);
        if (inFront) main.Preferences.InFront.Add(Server);
        if (!Script.Active) main.Preferences.Save();
        Rise();
    }

    /// <summary>For the test: whether it is this window that one sees where it is.</summary>
    internal bool IsSeen => Native.GetAncestor(Native.WindowFromPoint(new() { X = AppWindow.Position.X + AppWindow.Size.Width / 2, Y = AppWindow.Position.Y + AppWindow.Size.Height / 2 }), 2) == WinRT.Interop.WindowNative.GetWindowHandle(this);
    internal bool IsInFront => AppWindow.Presenter is OverlappedPresenter { IsAlwaysOnTop: true };

    private void Rise()
    {
        var inFront = main.Preferences.InFront.Contains(Server);
        if (AppWindow.Presenter is OverlappedPresenter presenter) presenter.IsAlwaysOnTop = inFront;
        pin.IsChecked = inFront;
        ToolTipService.SetToolTip(pin, inFront ? "It stays above all other windows. Click to let it go behind them" : "Stays above all other windows, also those of other programs");
    }

    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) { if (args.PropertyName is nameof(AppModel.Servers)) Show(); }

    /// <summary>Whoever types has to know where: the name of the server and its group.</summary>
    private void Show()
    {
        var group = main.Model.Server(Server)?.Group ?? "";
        var ended = Panel.EndedBecause is not null;
        // The bar gives its title to the window, which shows it where one changes between windows.
        (bar.Title, bar.Subtitle) = (group.Length > 0 ? $"{Server}, {group}" : Server, ended ? "ended" : "");
    }

    /// <summary>In the colors that hold now.</summary>
    public void Redraw()
    {
        root.RequestedTheme = Paint.Theme;
        root.Background = Paint.Brush("Frame");
        AppWindow.TitleBar.PreferredTheme = Paint.Theme == ElementTheme.Light ? TitleBarTheme.Light : TitleBarTheme.Dark;
        Paint.Redraw(root);
    }
}

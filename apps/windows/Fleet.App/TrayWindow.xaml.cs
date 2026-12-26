// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Windowing;
using Windows.Graphics;

namespace Fleet.App;

/// <summary>The fleet at a glance, next to the notification area. It is dark like the rack.</summary>
public sealed partial class TrayWindow : Window
{
    private const int WindowWidth = 344;
    private readonly MainWindow main;
    private DateTime hidden;

    public TrayWindow(MainWindow main)
    {
        this.main = main;
        InitializeComponent();
        Root.RequestedTheme = ElementTheme.Dark;
        AppWindow.IsShownInSwitchers = false;
        var presenter = OverlappedPresenter.CreateForDialog();
        presenter.SetBorderAndTitleBar(true, false);
        (presenter.IsResizable, presenter.IsAlwaysOnTop) = (false, true);
        AppWindow.SetPresenter(presenter);
        Activated += (_, args) => { if (args.WindowActivationState == WindowActivationState.Deactivated && !Script.Active) Vanish(); };
        AppWindow.Closing += (_, args) => { args.Cancel = true; Vanish(); };
        main.Model.PropertyChanged += (_, _) => { if (AppWindow.IsVisible) Show(); };
    }

    /// <summary>A click on the icon while it is open first takes the focus away, and so closes it.</summary>
    public void Toggle()
    {
        if (AppWindow.IsVisible || DateTime.UtcNow - hidden < TimeSpan.FromMilliseconds(250)) { Vanish(); return; }
        Show();
        Activate();
        Native.SetForegroundWindow(WinRT.Interop.WindowNative.GetWindowHandle(this));
    }

    private void Vanish()
    {
        hidden = DateTime.UtcNow;
        AppWindow.Hide();
    }

    private void Show()
    {
        var model = main.Model;
        var ready = model.Setup.Kind == SetupKind.Ready;
        (TitleText.Text, MoreText.Text) = ready ? model.Headline : (model.Setup.Title, model.Setup.Text);
        MoreText.Visibility = MoreText.Text.Trim().Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        Items.Children.Clear();
        void Add(StatusSign sign, string title, string more, Action go)
        {
            var words = new StackPanel { Children = { new TextBlock { Text = title, Style = Paint.Style("RowName"), TextWrapping = TextWrapping.Wrap } } };
            if (more.Length > 0) words.Children.Add(new TextBlock { Text = more, Style = Paint.Style("Reading"), MaxLines = 2, TextTrimming = TextTrimming.CharacterEllipsis });
            (sign.VerticalAlignment, sign.Margin) = (VerticalAlignment.Top, new Thickness(0, 5, 0, 0));
            Grid.SetColumn(words, 1);
            var line = new Grid { ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { sign, words } };
            var row = new Button { Content = line, Style = Paint.Style("QuietButton"), HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Stretch, Padding = new Thickness(10, 6, 10, 7) };
            AutomationProperties.SetName(row, $"{title}. {more}");
            row.Click += (_, _) => { Vanish(); main.Reveal(); go(); };
            Items.Children.Add(row);
        }
        if (ready)
        {
            foreach (var insight in model.Insights.Where(i => i.Kind == InsightKind.Question).Take(2)) Add(new StatusSign { Health = Health.Attention }, insight.Title, insight.Detail, () => main.OpenRun(insight.Steps[0].Run!));
            foreach (var problem in model.Problems.Take(4)) Add(new StatusSign { Health = problem.IsLost ? Health.Offline : Health.Attention }, $"{problem.Name}: {char.ToLowerInvariant(problem.Text[0])}{problem.Text[1..]}", problem.Why, () => { if (problem.Servers is [var one]) main.Open(one); else main.Go("servers:problems"); });
            if (model.Waiting > 0) Add(new StatusSign { Health = Health.Attention }, model.Waiting == 1 ? "One request waits for you" : $"{Wording.Spelled(model.Waiting)} requests wait for you", "", () => main.Go("approvals"));
        }
        Items.Visibility = Items.Children.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        List<double> loads = [.. model.Servers.Select(s => s.Cpu).OfType<double>()];
        LoadText.Visibility = ready && loads.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        if (loads.Count > 0) LoadText.Text = $"CPU {loads.Average().Percent()} on average";
        Place();
    }

    /// <summary>As high as its content, in the corner where the notification area is.</summary>
    private void Place()
    {
        Native.GetCursorPos(out var at);
        var area = DisplayArea.GetFromPoint(new PointInt32(at.X, at.Y), DisplayAreaFallback.Primary).WorkArea;
        AppWindow.Move(new PointInt32(area.X + area.Width / 2, area.Y + area.Height / 2)); // on that display, for its scale
        var scale = Native.GetDpiForWindow(WinRT.Interop.WindowNative.GetWindowHandle(this)) / 96.0;
        Root.Measure(new Windows.Foundation.Size(WindowWidth, double.PositiveInfinity));
        int width = (int)(WindowWidth * scale), height = (int)Math.Ceiling(Root.DesiredSize.Height * scale) + 2, gap = (int)(12 * scale);
        AppWindow.MoveAndResize(new RectInt32(area.X + area.Width - width - gap, area.Y + area.Height - height - gap, width, height));
    }

    private void Open(object sender, RoutedEventArgs args) { Vanish(); main.Reveal(); }
    private void Quit(object sender, RoutedEventArgs args) => main.Quit();
    private void Escape(Microsoft.UI.Xaml.Input.KeyboardAccelerator sender, Microsoft.UI.Xaml.Input.KeyboardAcceleratorInvokedEventArgs args) { args.Handled = true; Vanish(); }
}

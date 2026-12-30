// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Input;
using Microsoft.UI.Xaml.Input;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>
/// The files as the file manager of Windows shows them: where one is above, what one can do below
/// it, the places at the side, and one folder or two beside each other.
/// </summary>
public sealed partial class FilesView : UserControl, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly CancellationToken left;
    private readonly FileColumns columns;
    private readonly PlacesTree? tree;
    private readonly FilePreview preview = new();
    private FilesPanel first, active;
    private FilesPanel? second;
    private FrameworkElement? instead;
    private readonly List<(Button Button, TextBlock? Words, Func<bool> Can)> acts = [];
    private readonly Dictionary<string, Button> views = [];
    private Button secondButton = null!, previewButton = null!;
    private bool isTight;

    /// <summary>A server's own files have no list of places: they are about this server.</summary>
    public FilesView(string server, CancellationToken left, string? folder, bool hasTree)
    {
        this.left = left;
        InitializeComponent();
        columns = new(Preferences.FilesColumns);
        first = active = Make(server, folder, isFixed: !hasTree);
        Sides.Children.Add(first);
        if (hasTree)
        {
            tree = new();
            TreePlace.Child = tree;
            tree.Went += (to, path) => { Files?.Invoke(); active.Go(to, path); };
            tree.WentSame += () => Same?.Invoke();
        }
        else (TreeColumn.Width, TreePlace.Visibility) = (new(0), Visibility.Collapsed);
        PreviewPlace.Child = preview;
        Going.ItemsSource = main.Model.Moving.Jobs;
        Fill();
        Activate(first);
        ShowPreview();
    }

    private Preferences Preferences => main.Preferences;
    private void Keep() { if (!Script.Active) Preferences.Save(); }

    /// <summary>The folders that are kept the same are wanted.</summary>
    public event Action? Same;
    /// <summary>The files are wanted again.</summary>
    public event Action? Files;
    /// <summary>What both folders can be used for together, when this Fleet knows it.</summary>
    internal Action? Compares { get; set; }
    internal Action? Keeps { get; set; }

    /// <summary>For the test, and for what is about both.</summary>
    internal (FilesPanel First, FilesPanel? Second, FilesPanel Active) Panels => (first, second, active);
    internal PlacesTree? Places => tree;
    internal string Folder => first.Folder;
    internal bool IsRead => first.IsRead;
    public void Open(string folder) => first.Open(folder);

    private FilesPanel Make(string server, string? folder, bool isFixed = false)
    {
        var panel = new FilesPanel(server, left, folder, columns) { IsFixed = isFixed };
        panel.Told += () => { if (panel == active) ShowState(); };
        panel.Entered += () => Activate(panel);
        panel.Closed += () => Close(panel);
        return panel;
    }

    private void Activate(FilesPanel panel)
    {
        if (panel == active && NavPlace.Content is not null) return;
        active = panel;
        NavPlace.Content = panel.Nav;
        first.IsActive = panel == first;
        second?.IsActive = panel == second;
        ShowState();
    }

    /// <summary>Another folder beside the first one, for copying between two places.</summary>
    internal void Beside(string server, string? folder)
    {
        if (second is null)
        {
            second = Make(server, folder);
            Grid.SetColumn(second, 1);
            second.Margin = new(1, 0, 0, 0);
            Sides.Children.Add(second);
            Split.Visibility = Visibility.Visible;
            SecondColumn.Width = new(1, GridUnitType.Star);
            (first.Beside, second.Beside) = (second, first);
            (first.IsActive, second.IsActive) = (active == first, active == second);
        }
        else second.Go(server, folder);
        ShowState();
        Fit();
    }

    private void Close(FilesPanel panel)
    {
        if (second is null) return;
        // What stays is the first one.
        if (panel == first) { (first, second) = (second, first); Grid.SetColumn(first, 0); first.Margin = default; }
        Sides.Children.Remove(second);
        (second, first.Beside, SecondColumn.Width, Split.Visibility) = (null, null, new(0), Visibility.Collapsed);
        active = first;
        NavPlace.Content = first.Nav;
        ShowState();
        Fit();
    }

    internal void Toggle()
    {
        if (second is not null) { Close(second); return; }
        // Beside a server the one that belongs to it, as long as it answers, and beside this PC a server.
        var other = first.Server.Length > 0 ? main.Partner(first.Server) : main.Model.Servers.FirstOrDefault(s => s.Health != Health.Offline)?.Name;
        Beside(other is not null && main.Model.Server(other)?.Health != Health.Offline ? other : "", null);
    }

    /// <summary>Something else in place of the files, such as the folders that are kept the same.</summary>
    internal void Instead(FrameworkElement? what)
    {
        if (ReferenceEquals(what, instead)) return;
        instead = what;
        Else.Content = what;
        (Else.Visibility, Sides.Visibility) = what is null ? (Visibility.Collapsed, Visibility.Visible) : (Visibility.Visible, Visibility.Collapsed);
        ShowPreview();
        ShowState();
    }

    // The bar

    private Button Act(Panel to, string glyph, string words, string tip, Action? act, Func<bool>? can = null, bool isMenu = false, bool isShort = false)
    {
        var text = isShort ? null : new TextBlock { Text = words, FontSize = 12, VerticalAlignment = VerticalAlignment.Center };
        var inside = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 7, Children = { new FontIcon { Glyph = glyph, FontSize = 15 } } };
        if (text is not null) inside.Children.Add(text);
        if (isMenu && !isShort) inside.Children.Add(new FontIcon { Glyph = "\uE70D", FontSize = 8, Margin = new(0, 2, 0, 0) });
        var button = new Button { Style = Paint.Style("FileButton"), Content = inside };
        AutomationProperties.SetName(button, words);
        ToolTipService.SetToolTip(button, tip);
        if (act is not null) button.Click += (_, _) => { act(); };
        acts.Add((button, text, can ?? (() => true)));
        to.Children.Add(button);
        return button;
    }

    /// <summary>What is in a menu depends on what is chosen in the moment in which it opens.</summary>
    private static void Opens(Button button, Func<MenuFlyout> menu) => button.Click += (_, _) => menu().ShowAt(button);

    private static void Line(Panel to) => to.Children.Add(new Border { Width = 1, Height = 18, Margin = new(5, 0, 5, 0), Style = Paint.Style("FileLine") });

    private void Fill()
    {
        bool Some() => !active.IsTop && instead is null && active.Chosen.Count > 0;
        bool One() => !active.IsTop && instead is null && active.Chosen.Count == 1;
        bool Here() => !active.IsTop && instead is null;
        Opens(Act(Acts, "\uE710", "New", "Something new in this folder", null, Here, isMenu: true), Additions);
        Line(Acts);
        Act(Acts, "\uE8C6", "Cut", "Cut (Ctrl+X)", () => active.Cut(), Some);
        Act(Acts, "\uE8C8", "Copy", "Copy (Ctrl+C)", () => active.Copy(), Some);
        Act(Acts, "\uE77F", "Paste", "Paste (Ctrl+V)", () => active.Paste(), () => Here() && FileClip.IsThere);
        Act(Acts, "\uE8AC", "Rename", "Rename (F2)", () => active.Rename(), One);
        Act(Acts, "\uE74D", "Delete", "Delete (Del)", () => active.Delete(), Some);
        Line(Acts);
        Opens(Act(Acts, "\uE8CB", "Sort", "In which order", null, () => instead is null, isMenu: true), Sorts);
        Opens(Act(Acts, "\uE8A9", "View", "How the files are shown", null, () => instead is null, isMenu: true), Shapes);
        Line(Acts);
        Opens(Act(Acts, "\uE712", "More", "Pack, download, compare and more", null, () => instead is null, isShort: true), Others);
        secondButton = Act(Looks, "\uF57C", "Second folder", "Another folder beside this one", Toggle, () => instead is null);
        previewButton = Act(Looks, "\uE8A1", "Preview", "What is in a file, beside the list (Alt+P)", TogglePreview, () => instead is null);
        foreach (var (id, glyph, words) in new[] { ("details", "\uE8FD", "Details"), ("icons", "\uE8A9", "Large icons") })
        {
            var button = new Button { Style = Paint.Style("FileButton"), Width = 28, MinWidth = 0, Height = 22, Padding = default, Content = new FontIcon { Glyph = glyph, FontSize = 12 } };
            AutomationProperties.SetName(button, words);
            ToolTipService.SetToolTip(button, words);
            button.Click += (_, _) => Look(id);
            Views.Children.Add(button);
            views[id] = button;
        }
    }

    private static MenuFlyout Menu(Action<Action<string, string, Action, bool, string, bool>, Action> fill)
    {
        var menu = new MenuFlyout { Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.BottomEdgeAlignedLeft };
        fill((words, glyph, act, isThere, key, can) =>
        {
            if (!isThere) return;
            var item = new MenuFlyoutItem { Text = words, KeyboardAcceleratorTextOverride = key, IsEnabled = can };
            if (glyph.Length > 0) item.Icon = new FontIcon { Glyph = glyph };
            item.Click += (_, _) => act();
            menu.Items.Add(item);
        }, () => menu.Items.Add(new MenuFlyoutSeparator()));
        return menu;
    }

    private MenuFlyout Additions() => Menu((add, line) =>
    {
        add("Folder", "\uE8B7", () => active.New(true), true, "Ctrl+Shift+N", true);
        add("Text file", "\uE8A5", () => active.New(false), true, "", true);
        line();
        add("Upload…", "\uE898", () => active.Upload(), true, "", true);
    });

    private static void Choices(MenuFlyout menu, string group, IEnumerable<(string Words, bool IsNow, Action Choose)> choices)
    {
        foreach (var (words, isNow, choose) in choices)
        {
            var item = new RadioMenuFlyoutItem { Text = words, GroupName = group, IsChecked = isNow };
            item.Click += (_, _) => choose();
            menu.Items.Add(item);
        }
    }

    private MenuFlyout Sorts()
    {
        var menu = new MenuFlyout { Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.BottomEdgeAlignedLeft };
        var order = active.Order;
        Choices(menu, "by", FileColumns.All.Select(c => (c.Title, order.By == c.Column, (Action)(() => Sort(order with { By = c.Column })))));
        menu.Items.Add(new MenuFlyoutSeparator());
        Choices(menu, "way", [("Ascending", !order.IsDown, () => Sort(order with { IsDown = false })), ("Descending", order.IsDown, () => Sort(order with { IsDown = true }))]);
        return menu;
    }

    private MenuFlyout Shapes()
    {
        var menu = new MenuFlyout { Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.BottomEdgeAlignedLeft };
        Choices(menu, "view", new[] { ("Large icons", "icons"), ("List", "list"), ("Details", "details") }.Select(v => (v.Item1, Preferences.FilesView == v.Item2, (Action)(() => Look(v.Item2)))));
        menu.Items.Add(new MenuFlyoutSeparator());
        void Switch(string words, bool isOn, Action act, string key = "")
        {
            var item = new ToggleMenuFlyoutItem { Text = words, IsChecked = isOn, KeyboardAcceleratorTextOverride = key };
            item.Click += (_, _) => act();
            menu.Items.Add(item);
        }
        Switch("Preview", Preferences.FilesPreview, TogglePreview, "Alt+P");
        Switch("Second folder", second is not null, Toggle);
        Switch("Hidden files", Preferences.FilesHidden, () => { Preferences.FilesHidden = !Preferences.FilesHidden; Settle(reads: true); });
        return menu;
    }

    private MenuFlyout Others() => Menu((add, line) =>
    {
        var chosen = active.Chosen;
        var here = !active.IsTop;
        add("Select all", "\uE8B3", () => active.All(), true, "Ctrl+A", active.Count > 0);
        // What has no room in the bar.
        add("Cut", "\uE8C6", () => active.Cut(), isTight, "Ctrl+X", here && chosen.Count > 0);
        add("Rename", "\uE8AC", () => active.Rename(), isTight, "F2", here && chosen.Count == 1);
        add(Preferences.FilesDown ? "Sort ascending" : "Sort descending", "\uE8CB", () => Sort(active.Order with { IsDown = !Preferences.FilesDown }), isTight, "", true);
        add(Preferences.FilesView == "icons" ? "Details" : "Large icons", "\uE8A9", () => Look(Preferences.FilesView == "icons" ? "details" : "icons"), isTight, "", true);
        line();
        add("Download", "\uE896", () => active.Download(), active.Server.Length > 0, "", chosen.Count > 0);
        add("Upload…", "\uE898", () => active.Upload(), true, "", here);
        add("Pack into an archive", "\uE7B8", () => active.Compress(), true, "", here && chosen.Count > 0);
        add("Unpack here", "\uE8B7", () => active.Unpack(), true, "", chosen is [{ IsArchive: true }]);
        add("Copy path", "\uE71B", () => active.CopyPath(), true, "Ctrl+Shift+C", chosen.Count > 0);
        line();
        var isPair = second is { IsTop: false } && !first.IsTop;
        add("Compare both folders", "\uF57C", () => Compares?.Invoke(), Compares is not null, "", isPair);
        add(isPair && Keeps is not null ? "Keep both folders the same" : "Keep a folder the same", "\uE895", () => Keeps?.Invoke(), Keeps is not null, "", true);
        line();
        add("Properties", "\uE946", () => active.ShowProperties(), true, "Alt+Enter", here || chosen.Count > 0);
    });

    private void Sort(FileOrder order) { active.SortBy(order); Settle(reads: false); }
    internal void Look(string view) { Preferences.FilesView = view; Settle(reads: false); }

    private void Settle(bool reads)
    {
        Keep();
        foreach (var panel in new[] { first, second }) panel?.Settle(reads);
        ShowState();
    }

    internal void TogglePreview()
    {
        Preferences.FilesPreview = !Preferences.FilesPreview;
        Keep();
        ShowPreview();
        ShowState();
    }

    private void ShowPreview()
    {
        PreviewPlace.Visibility = Preferences.FilesPreview && instead is null ? Visibility.Visible : Visibility.Collapsed;
        ShowState();
    }

    /// <summary>What can be done now, and how much there is.</summary>
    private void ShowState()
    {
        if (previewButton is null) return;
        foreach (var (button, _, can) in acts) button.IsEnabled = can();
        foreach (var (button, isOn) in new[] { (secondButton, second is not null), (previewButton, Preferences.FilesPreview), (views["details"], Preferences.FilesView is not ("icons" or "list")), (views["icons"], Preferences.FilesView == "icons") })
        {
            if (isOn) button.Background = Paint.Brush("FileChosen"); else button.ClearValue(BackgroundProperty);
            AutomationProperties.SetItemStatus(button, isOn ? "On" : "Off");
        }
        var chosen = active.Chosen;
        var count = (active.Count == 1 ? "1 item" : $"{active.Count} items") + (active.LeftOut > 0 ? $", {active.LeftOut} not shown: the server sends names that a file can’t have" : "");
        Summary.Text = instead is not null ? "" : chosen.Count == 0 ? count : $"{count}    |    {(chosen.Count == 1 ? "1 item" : $"{chosen.Count} items")} selected{(chosen.Exists(f => f.IsFolder) ? "" : $"  {Numbers.Bytes(chosen.Sum(f => f.Size))}")}";
        if (instead is null) tree?.Mark(active.Server, active.Folder); else tree?.Mark("", null);
        if (PreviewPlace.Visibility == Visibility.Visible) preview.Show(active.Server, chosen is [var one] && !active.IsTop ? one : null, chosen.Count, active.Sharp);
    }

    /// <summary>With less room the words go first, then the places.</summary>
    private void Fit(object sender, SizeChangedEventArgs args) => Fit();
    private void Fit()
    {
        var width = ActualWidth;
        if (width == 0) return;
        isTight = width < 500;
        foreach (var (button, words, _) in acts)
        {
            // The way to a second folder keeps its words the longest: as a sign alone nobody has found it.
            if (words is not null) words.Visibility = width >= 960 || words.Text is "New" or "Sort" or "View" or "Second folder" && width >= 600 ? Visibility.Visible : Visibility.Collapsed;
            if (AutomationProperties.GetName(button) is "Cut" or "Rename" or "Sort" or "View") button.Visibility = isTight ? Visibility.Collapsed : Visibility.Visible;
        }
        foreach (var mark in Acts.Children.OfType<Border>()) mark.Visibility = isTight ? Visibility.Collapsed : Visibility.Visible;
        if (tree is not null) (TreeColumn.Width, TreePlace.Visibility) = width >= 660 ? (new GridLength(width >= 1000 ? 206 : 176), Visibility.Visible) : (new GridLength(0), Visibility.Collapsed);
        first.NeedsPlaces = tree is not null && width < 660;
        PreviewPlace.Width = width >= 1000 ? 300 : Math.Min(230, width * 0.45);
    }

    // Keys

    private static bool Down(VirtualKey key) => InputKeyboardSource.GetKeyStateForCurrentThread(key).HasFlag(global::Windows.UI.Core.CoreVirtualKeyStates.Down);

    /// <summary>All keys of the system's file manager. They come here first, as some of them mean something else in the window.</summary>
    private void Key(object sender, KeyRoutedEventArgs args)
    {
        bool control = Down(VirtualKey.Control), shift = Down(VirtualKey.Shift), alt = Down(VirtualKey.Menu);
        if (instead is not null) return;
        if (args.OriginalSource is TextBox && !(alt && args.Key is VirtualKey.Up or VirtualKey.Left or VirtualKey.Right) && args.Key != VirtualKey.F5) return;
        var isInList = args.OriginalSource is ListViewItem or ListView && !IsInTree(args.OriginalSource);
        Action? act = (args.Key, control, shift, alt) switch
        {
            (VirtualKey.Left, false, false, true) => active.Back,
            (VirtualKey.Right, false, false, true) => active.Ahead,
            (VirtualKey.Up, false, false, true) => active.Up,
            (VirtualKey.F5, false, false, false) or (VirtualKey.R, true, false, false) => () => _ = active.Refresh(),
            (VirtualKey.L, true, false, false) or (VirtualKey.D, false, false, true) or (VirtualKey.F4, false, false, false) => active.EditAddress,
            (VirtualKey.F, true, false, false) or (VirtualKey.E, true, false, false) or (VirtualKey.F3, false, false, false) => active.Find,
            (VirtualKey.N, true, true, false) => () => active.New(true),
            (VirtualKey.P, false, false, true) => TogglePreview,
            _ when !isInList => null,
            (VirtualKey.Enter, false, false, true) => active.ShowProperties,
            (VirtualKey.Enter, false, false, false) => active.OpenChosen,
            (VirtualKey.Back, false, false, false) => active.Back,
            (VirtualKey.Delete, false, _, false) => active.Delete,
            (VirtualKey.F2, false, false, false) => active.Rename,
            (VirtualKey.X, true, false, false) => active.Cut,
            (VirtualKey.C, true, false, false) => active.Copy,
            (VirtualKey.C, true, true, false) => active.CopyPath,
            (VirtualKey.V, true, false, false) => active.Paste,
            (VirtualKey.A, true, false, false) => active.All,
            (VirtualKey.Space, false, false, false) when !active.IsTyping => TogglePreview,
            _ => null,
        };
        if (act is null) return;
        args.Handled = true;
        act();
    }

    private bool IsInTree(object item) { for (var at = item as DependencyObject; at is not null; at = Microsoft.UI.Xaml.Media.VisualTreeHelper.GetParent(at)) if (ReferenceEquals(at, tree)) return true; return false; }

    public bool Land() => active.Land();
    public void Redraw() => ShowState();
    /// <summary>Somebody comes back, and much can have happened in the folder meanwhile.</summary>
    public void Come() { if (first.IsRead) _ = first.Refresh(); if (second is { IsRead: true }) _ = second.Refresh(); }
}

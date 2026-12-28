// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Collections.ObjectModel;
using Microsoft.UI.Xaml.Controls.Primitives;
using Microsoft.UI.Xaml.Documents;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Media;
using Windows.System;

namespace Fleet.App.Controls;

/// <summary>
/// A line of a table. What it says is only made when the line comes into sight, and made again
/// when its print, which is all that it says as a text, is another one.
/// </summary>
public sealed partial class SheetRow(string id, string print, string spoken, Func<IReadOnlyList<FrameworkElement>> make) : Observable
{
    public string Id { get; } = id;
    public string Print { get; private set; } = print;
    public string Spoken { get; private set; } = spoken;
    public Func<IReadOnlyList<FrameworkElement>> Make { get; private set; } = make;
    /// <summary>The section it is in; the first one of a table has its name above the columns.</summary>
    public string Section { get; init; } = "";
    public string SectionMore { get; init; } = "";
    /// <summary>Over how many columns its second cell goes.</summary>
    public int Reach { get; private set; } = 1;
    public int Over { init => Reach = value; }
    internal Columns? Columns { get; set; }
    internal double High { get; set; } = 54;

    internal void Become(SheetRow now)
    {
        var isSame = now.Print == Print && ReferenceEquals(now.Columns, Columns) && now.High == High;
        (Make, Spoken, Reach, Columns, High) = (now.Make, now.Spoken, now.Reach, now.Columns, now.High);
        if (isSame) return;
        Print = now.Print;
        Tell("");
    }
}

/// <summary>The lines of a section.</summary>
public sealed partial class SheetGroup(string title, string words, double high) : ObservableCollection<SheetRow>
{
    public string Title { get; } = title;
    public string Words { get; } = words;
    public double High { get; } = high;
}

/// <summary>The cells of a line, made from what its row says now.</summary>
public sealed partial class SheetCells : Cells, IDrawn
{
    public SheetRow? Row
    {
        get;
        set
        {
            if (field is { } old) old.PropertyChanged -= Changed;
            field = value;
            if (value is null) return;
            value.PropertyChanged += Changed;
            Fill();
        }
    }

    public void Redraw() => Fill();
    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) => Fill();

    private void Fill()
    {
        if (Row is not { } row) return;
        (Columns, Reach, Height) = (row.Columns, row.Reach, row.High);
        Children.Clear();
        foreach (var cell in row.Make()) Children.Add(cell);
        AutomationProperties.SetName(this, row.Spoken);
        // The line itself has another name now, too.
        for (var outer = VisualTreeHelper.GetParent(this); outer is not null; outer = VisualTreeHelper.GetParent(outer)) if (outer is SelectorItem line) { AutomationProperties.SetName(line, row.Spoken); break; }
    }
}

/// <summary>
/// The table of every page: columns that stand exactly below each other, sections, one line that
/// is picked, and Return or a double-click that opens it.
/// </summary>
public sealed partial class Sheet : UserControl
{
    private readonly TableHead head = new();
    private readonly StackPanel above = new();
    private readonly ContentControl nothing = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false, Visibility = Visibility.Collapsed };
    private readonly ObservableCollection<SheetGroup> groups = [];
    private readonly ObservableCollection<SheetRow> flat = [];
    private readonly ListKeys keys;
    private Columns columns = new();
    private bool filling;

    public Sheet()
    {
        InitializeComponent();
        Source.Source = groups;
        keys = new(List, above);
        Motion.Follow(List);
        Spoken.Follow(List);
        head.Sorted += () => Sorted?.Invoke();
        Above = null;
    }

    public string Called { set => AutomationProperties.SetName(List, value); }
    public Columns Columns { get => columns; set { columns = value; head.Columns = value; } }
    public TableHead Head => head;
    public double RowHeight { get; set; } = 54;
    public event Action? Sorted;
    /// <summary>Another line was picked, by whatever means.</summary>
    public event Action? Picks;
    /// <summary>Return or a double-click.</summary>
    public event Action<string>? Opened;
    public Func<string, MenuFlyout?>? Menu { get; set; }
    /// <summary>One click or Return is enough: the lines are choices and nothing to look at.</summary>
    public Action<string>? Clicked
    {
        set
        {
            List.IsItemClickEnabled = true;
            List.ItemClick += (_, args) => { if (args.ClickedItem is SheetRow row) value?.Invoke(row.Id); };
        }
    }
    /// <summary>What stands there without any line.</summary>
    public UIElement? Empty { get; set; }

    /// <summary>What stands above the names of the columns and scrolls away with the lines.</summary>
    public UIElement? Above
    {
        set
        {
            above.Children.Clear();
            (Fixed.Content, List.Header) = (null, null);
            if (value is not null) above.Children.Add(value);
            above.Children.Add(head);
            // Without lines the words stand where the first one would be.
            above.Children.Add(nothing);
            if (value is null) Fixed.Content = above; else List.Header = above;
        }
    }

    /// <summary>The line that is picked.</summary>
    public string? Picked
    {
        get => (List.SelectedItem as SheetRow)?.Id;
        set
        {
            if (value == Picked) return;
            filling = true;
            List.SelectedItem = value is null ? null : Lines.FirstOrDefault(r => r.Id == value);
            filling = false;
        }
    }

    private IEnumerable<SheetRow> Lines => ReferenceEquals(List.ItemsSource, flat) ? flat : groups.SelectMany(g => g);
    internal int Count => Lines.Count();

    public void Show(IReadOnlyList<SheetRow> rows)
    {
        filling = true;
        var picked = Picked;
        foreach (var row in rows) (row.Columns, row.High) = (columns, RowHeight);
        List<(string Title, string More)> sections = [.. rows.Select(r => (r.Section, r.SectionMore)).Distinct()];
        if (sections.Count > 1)
        {
            // The first section has its name above the columns, so here it has none.
            List<SheetGroup> now = [.. sections.Select((s, i) => new SheetGroup(s.Title, s.More, i == 0 ? 0 : 48))];
            if (!groups.Select(g => (g.Title, g.Words, g.High)).SequenceEqual(now.Select(g => (g.Title, g.Words, g.High))))
            {
                groups.Clear();
                foreach (var group in now) groups.Add(group);
            }
            foreach (var group in groups) Seat(group, [.. rows.Where(r => r.Section == group.Title)]);
            if (!ReferenceEquals(List.ItemsSource, Source.View)) List.ItemsSource = Source.View;
        }
        else
        {
            Seat(flat, rows);
            if (!ReferenceEquals(List.ItemsSource, flat)) List.ItemsSource = flat;
        }
        head.Visibility = rows.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        nothing.Content = rows.Count == 0 ? Empty : null;
        nothing.Visibility = nothing.Content is null ? Visibility.Collapsed : Visibility.Visible;
        var again = picked is null ? null : Lines.FirstOrDefault(r => r.Id == picked);
        if (!ReferenceEquals(List.SelectedItem, again)) List.SelectedItem = again;
        filling = false;
        if (picked is not null && again is null) Picks?.Invoke();
    }

    /// <summary>What stays keeps its place and its focus, and is only made anew when it says something else.</summary>
    private static void Seat(ObservableCollection<SheetRow> shown, IReadOnlyList<SheetRow> now) => shown.Become(now, r => r.Id, r => r.Id, r => r, (old, row) => old.Become(row));

    /// <summary>For the test and the pictures: picks a line as a click does, the first without a name.</summary>
    internal bool Choose(string? id)
    {
        if (Lines.FirstOrDefault(r => id is null || r.Id == id) is not { } row) return false;
        List.SelectedItem = row;
        return true;
    }

    /// <summary>Takes the focus into the lines.</summary>
    public bool Enter() => keys.Enter(FocusState.Programmatic);

    private void Chosen(object sender, SelectionChangedEventArgs args) { if (!filling) Picks?.Invoke(); }
    private static SheetRow? At(object source) => (source as FrameworkElement)?.DataContext as SheetRow ?? (source as ListViewItem)?.Content as SheetRow;
    private void OpenTapped(object sender, DoubleTappedRoutedEventArgs args) { if (At(args.OriginalSource) is { } row) Opened?.Invoke(row.Id); }

    private void Key(object sender, KeyRoutedEventArgs args)
    {
        switch (args.Key)
        {
            case VirtualKey.Enter when args.OriginalSource is ListViewItem && At(args.OriginalSource) is { } row && Opened is not null: Opened(row.Id); break;
            case VirtualKey.Escape when List.SelectedItem is not null: List.SelectedItem = null; break;
            case VirtualKey.Tab when keys.Step(args.OriginalSource): break;
            default: return;
        }
        args.Handled = true;
    }

    private void ShowMenu(UIElement sender, ContextRequestedEventArgs args)
    {
        if (At(args.OriginalSource) is not { } row || Menu?.Invoke(row.Id) is not { } menu) return;
        List.SelectedItem = row;
        Bars.Open(menu, List, args);
    }
}

/// <summary>The cells a table is made of.</summary>
internal static class Cell
{
    public static TextBlock Text(string text, string ink = "InkText2", bool right = false, bool strong = false, bool code = false)
    {
        var words = new TextBlock { Text = text, Style = Paint.Style(strong ? "RowName" : "Plain"), Foreground = Paint.Brush(ink), VerticalAlignment = VerticalAlignment.Center, HorizontalTextAlignment = right ? TextAlignment.Right : TextAlignment.Left, TextTrimming = TextTrimming.CharacterEllipsis, TextWrapping = TextWrapping.NoWrap };
        if (code) (words.FontFamily, words.FontSize, words.FontWeight) = ((FontFamily)Application.Current.Resources["Mono"], 12.5, Microsoft.UI.Text.FontWeights.SemiLight);
        if (right) Typography.SetNumeralAlignment(words, FontNumeralAlignment.Tabular);
        if (text.Length > 0) ToolTipService.SetToolTip(words, text);
        return words;
    }

    /// <summary>A cell that says more to the pointer: the exact value, or what has no column of its own.</summary>
    public static T Tip<T>(T cell, string more) where T : FrameworkElement
    {
        if (more.Length > 0) ToolTipService.SetToolTip(cell, more);
        return cell;
    }

    /// <summary>A sign and what it is about.</summary>
    public static Grid Named(StatusSign? sign, string text, string more = "", bool code = false)
    {
        var words = Text(text, "InkText", strong: !code, code: code);
        if (more.Length > 0)
        {
            words.Inlines.Clear();
            words.Inlines.Add(new Run { Text = text });
            words.Inlines.Add(new Run { Text = "  " + more, Foreground = Paint.Brush("InkText2"), FontWeight = code ? Microsoft.UI.Text.FontWeights.SemiLight : Microsoft.UI.Text.FontWeights.Normal });
            ToolTipService.SetToolTip(words, $"{text} {more}");
        }
        if (sign is not null) sign.Margin = new Thickness(0, 2, 0, 0);
        Grid.SetColumn(words, 1);
        var cell = new Grid { ColumnSpacing = sign is null ? 0 : 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() } };
        if (sign is not null) cell.Children.Add(sign);
        cell.Children.Add(words);
        return cell;
    }
}

/// <summary>What pages have above their tables, and what they say without anything in them.</summary>
internal static class Bars
{
    /// <summary>The name of what follows and how much of it there is; at the end what can be done.</summary>
    public static Grid Head(string title, string more = "", params IReadOnlyList<FrameworkElement> acts)
    {
        var bar = new Grid { Height = 60, Padding = new Thickness(32, 0, 24, 0), ColumnSpacing = 12, ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } } };
        bar.Children.Add(new SectionTitle { Title = title, More = more, VerticalAlignment = VerticalAlignment.Center });
        if (acts.Count == 0) return bar;
        var all = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 6, VerticalAlignment = VerticalAlignment.Center };
        foreach (var act in acts) all.Children.Add(act);
        Grid.SetColumn(all, 1);
        bar.Children.Add(all);
        return bar;
    }

    /// <summary>Above a list: what the page is for, in a sentence, and what can be made here.</summary>
    public static Border Intro(string text, params IReadOnlyList<FrameworkElement> acts)
    {
        var words = new TextBlock { Text = text, Style = Paint.Style("Reading"), VerticalAlignment = VerticalAlignment.Center, MaxLines = 2, TextTrimming = TextTrimming.CharacterEllipsis };
        ToolTipService.SetToolTip(words, text);
        var all = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 6, VerticalAlignment = VerticalAlignment.Center };
        foreach (var act in acts) all.Children.Add(act);
        Grid.SetColumn(all, 1);
        return new Border
        {
            MinHeight = 66, Padding = new Thickness(32, 8, 24, 8), BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, 0, 0, 1),
            Child = new Grid { ColumnSpacing = 16, ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { words, all } },
        };
    }

    /// <summary>
    /// Gives a button what it opens, a new one each time: Windows does not take the first click in a
    /// menu that was open before.
    /// </summary>
    public static Button Opens(Button button, Func<FlyoutBase> make)
    {
        var next = make();
        next.Closed += (_, _) => Opens(button, make);
        button.Flyout = next;
        return button;
    }

    /// <summary>Opens a menu where somebody has right-clicked, or below what has the focus.</summary>
    public static void Open(MenuFlyout menu, UIElement on, ContextRequestedEventArgs args)
    {
        if (args.TryGetPosition(on, out var at)) menu.ShowAt(on, new FlyoutShowOptions { Position = at }); else menu.ShowAt((FrameworkElement)args.OriginalSource);
        args.Handled = true;
    }

    /// <summary>A button with a word that opens a menu.</summary>
    public static Button Menu(string word, string about, Func<MenuFlyout> menu)
    {
        var button = new Button
        {
            Style = Paint.Style("SoftButton"), VerticalAlignment = VerticalAlignment.Center,
            Content = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 7, Children = { new TextBlock { Text = word }, new FontIcon { Glyph = "\uE70D", FontSize = 9, Margin = new Thickness(0, 2, 0, 0) } } },
        };
        AutomationProperties.SetName(button, word);
        ToolTipService.SetToolTip(button, about);
        button.Click += (_, _) => menu().ShowAt(button);
        return button;
    }

    /// <summary>What something is for, and the one thing with which it begins.</summary>
    public static StackPanel Beginning(string title, string text, FrameworkElement? act = null)
    {
        var all = new StackPanel { Margin = new Thickness(32, 16, 32, 0), MaxWidth = 460, HorizontalAlignment = HorizontalAlignment.Left, Spacing = 2, Children = { new TextBlock { Text = title, Style = Paint.Style("Section") }, new TextBlock { Text = text, Style = Paint.Style("Reading") } } };
        if (act is null) return all;
        act.Margin = new Thickness(0, 12, 0, 0);
        act.HorizontalAlignment = HorizontalAlignment.Left;
        all.Children.Add(act);
        return all;
    }

    /// <summary>Something that waits for a person, over the whole width.</summary>
    public static Border Banner(string title, string more, params IReadOnlyList<FrameworkElement> acts)
    {
        var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Children = { new TextBlock { Text = title, Style = Paint.Style("RowName"), TextWrapping = TextWrapping.Wrap } } };
        if (more.Length > 0) words.Children.Add(new TextBlock { Text = more, Style = Paint.Style("Reading") });
        var all = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 6, VerticalAlignment = VerticalAlignment.Center };
        foreach (var act in acts) all.Children.Add(act);
        Grid.SetColumn(words, 1);
        Grid.SetColumn(all, 2);
        var line = new Grid { ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { new StatusSign { Health = Health.Attention }, words, all } };
        var banner = new Border { MinHeight = 44, Padding = new Thickness(32, 7, 24, 8), Background = Paint.Brush("AmberWash"), BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, 0, 0, 1), Child = line };
        AutomationProperties.SetName(banner, $"{title}. {more}");
        return banner;
    }
}

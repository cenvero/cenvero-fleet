// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Xaml.Automation.Peers;

namespace Fleet.App.Views;

/// <summary>Something to do, large enough to be read at a glance: a sign, a name, one sentence, and how it stands.</summary>
public sealed partial class Tile : Button
{
    private readonly TextBlock state = new() { Style = Paint.Style("TileState"), VerticalAlignment = VerticalAlignment.Top, Margin = new(0, 3, 0, 0) };
    private readonly string title, about;
    private readonly Border sign;
    private readonly bool isSmall;

    /// <summary>A small one has its sign beside its name, and no sentence.</summary>
    public Tile(string glyph, string title, string about, Action go, bool isSmall = false)
    {
        (this.title, this.about, this.isSmall) = (title, about, isSmall);
        Style = Paint.Style("TileButton");
        sign = new() { Width = 40, Height = 40, CornerRadius = new(8), Style = Paint.Style("TileSign"), Child = MainWindow.Sign(title == "Servers" ? "servers" : "", glyph, 17), HorizontalAlignment = HorizontalAlignment.Left };
        var name = new TextBlock { Text = title, Style = Paint.Style("TileTitle") };
        if (isSmall)
        {
            state.Margin = new(0, 1, 0, 0);
            var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Children = { name, state } };
            name.FontSize = 14;
            Grid.SetColumn(words, 1);
            Padding = new(14, 0, 12, 0);
            Height = 66;
            Content = new Grid { ColumnSpacing = 13, ColumnDefinitions = { new() { Width = GridLength.Auto }, new() }, Children = { sign, words } };
        }
        else
        {
            MinHeight = 144;
            var top = new Grid { ColumnDefinitions = { new(), new() { Width = GridLength.Auto } }, Children = { sign, state } };
            Grid.SetColumn(state, 1);
            // The sentences of tiles beside each other begin on one line, whether they have one line or two.
            var words = new StackPanel { Spacing = 4, VerticalAlignment = VerticalAlignment.Bottom, Children = { name, new TextBlock { Text = about, Style = Paint.Style("Reading"), FontSize = 14, MinHeight = 38, MaxLines = 3, TextTrimming = TextTrimming.CharacterEllipsis } } };
            Grid.SetRow(words, 1);
            Content = new Grid { RowSpacing = 14, RowDefinitions = { new() { Height = GridLength.Auto }, new() }, Children = { top, words } };
        }
        Say("", false);
        Click += (_, _) => go();
    }

    /// <summary>With little room a small one has only its glyph, without a ground.</summary>
    public bool IsTight
    {
        get;
        set
        {
            if (field == value || !isSmall) return;
            field = value;
            (sign.Width, Height, Padding) = value ? (20.0, 52.0, new Thickness(10, 0, 8, 0)) : (40.0, 66.0, new Thickness(14, 0, 12, 0));
            if (value) sign.Background = null; else sign.ClearValue(Border.BackgroundProperty);
            ((Grid)Content).ColumnSpacing = value ? 9 : 13;
        }
    }

    /// <summary>How it stands there now.</summary>
    public void Say(string words, bool asks)
    {
        state.Text = words;
        state.Style = Paint.Style(asks ? "TileAsks" : "TileState");
        state.Visibility = words.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        AutomationProperties.SetName(this, string.Join(", ", new[] { title, about, words }.Where(t => t.Length > 0)));
    }
}

/// <summary>A place as one enters it: what it is for, and a large tile for each page inside. Without a place it shows all there is.</summary>
public sealed partial class RoomPage : UserControl, IPlace
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly StackPanel all = new() { MaxWidth = 1080 };
    private readonly Dictionary<string, Tile> tiles = [];
    private readonly ScrollViewer scroller;
    private Room? room;
    private string shown = "-";

    public RoomPage() => Content = scroller = new ScrollViewer { Style = Paint.Style("PageScroller"), Padding = new(24, 24, 24, 32), Content = all };

    /// <summary>For the test.</summary>
    internal IReadOnlyCollection<string> Pages => tiles.Keys;

    public bool Land() => tiles.Values.FirstOrDefault()?.Focus(FocusState.Programmatic) == true;

    public void Come(object? what, bool isNew)
    {
        main.Model.PropertyChanged += Changed;
        main.Model.Jobs.PropertyChanged += Changed;
        main.Model.Books.PropertyChanged += Changed;
        main.Model.Features.PropertyChanged += Changed;
        room = what as Room;
        if (isNew) scroller.ChangeView(null, 0, null, disableAnimation: true);
        Show();
    }

    public void Leave()
    {
        main.Model.PropertyChanged -= Changed;
        main.Model.Jobs.PropertyChanged -= Changed;
        main.Model.Books.PropertyChanged -= Changed;
        main.Model.Features.PropertyChanged -= Changed;
    }

    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) => Show();

    private void Show()
    {
        var model = main.Model;
        var rooms = room is { } one ? [one] : Places.Open;
        var now = string.Join(' ', rooms.SelectMany(r => r.Pages.Where(p => p.IsOffered(model)).Select(p => p.Id)));
        if (now != shown)
        {
            shown = now;
            tiles.Clear();
            all.Children.Clear();
            if (room is null) all.Children.Add(Head("Everything Fleet can do", "", true));
            foreach (var each in rooms)
            {
                var head = Head(each.Title, each.About, room is not null);
                if (room is null) head.Margin = new(0, 34, 0, 0);
                all.Children.Add(head);
                var some = new EvenPanel { Least = 212, Most = 5, Gap = 12, RowGap = 12, Margin = new(0, room is null ? 16 : 26, 0, 0) };
                foreach (var page in each.Pages.Where(p => p.IsOffered(model))) some.Children.Add(tiles[page.Id] = new(page.Glyph, page.Title, page.About, () => main.Go(page.Id)));
                all.Children.Add(some);
            }
        }
        foreach (var (id, tile) in tiles) { var (words, asks) = Places.Stands(main, id); tile.Say(words, asks); }
    }

    private static StackPanel Head(string title, string about, bool isFirst)
    {
        var name = new TextBlock { Text = title, Style = Paint.Style(isFirst ? "PageTitle" : "PartTitle") };
        AutomationProperties.SetHeadingLevel(name, isFirst ? AutomationHeadingLevel.Level1 : AutomationHeadingLevel.Level2);
        var words = new StackPanel { Spacing = 4, Children = { name } };
        if (about.Length > 0) words.Children.Add(new TextBlock { Text = about, Style = Paint.Style("Reading"), FontSize = isFirst ? 16 : 15 });
        return words;
    }
}

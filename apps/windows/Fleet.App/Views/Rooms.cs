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

    /// <summary>A small one has its sign beside its name, and no sentence.</summary>
    public Tile(string glyph, string title, string about, Action go, bool isSmall = false)
    {
        (this.title, this.about) = (title, about);
        Style = Paint.Style("TileButton");
        FrameworkElement sign = new Border { Width = 40, Height = 40, CornerRadius = new(10), Style = Paint.Style("TileSign"), Child = MainWindow.Sign(title == "Servers" ? "servers" : "", glyph, 17), HorizontalAlignment = HorizontalAlignment.Left };
        var name = new TextBlock { Text = title, Style = Paint.Style("TileTitle") };
        if (isSmall)
        {
            state.Margin = new(0, 1, 0, 0);
            var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Children = { name, state } };
            name.FontSize = 15;
            Grid.SetColumn(words, 1);
            Padding = new(14, 0, 12, 0);
            Height = 66;
            Content = new Grid { ColumnSpacing = 13, ColumnDefinitions = { new() { Width = GridLength.Auto }, new() }, Children = { sign, words } };
        }
        else
        {
            MinHeight = 158;
            var top = new Grid { ColumnDefinitions = { new(), new() { Width = GridLength.Auto } }, Children = { sign, state } };
            Grid.SetColumn(state, 1);
            // The sentences of tiles beside each other begin on one line, whether they have one line or two.
            var words = new StackPanel { Spacing = 4, VerticalAlignment = VerticalAlignment.Bottom, Children = { name, new TextBlock { Text = about, Style = Paint.Style("Reading"), FontSize = 14, MinHeight = 38, MaxLines = 2, TextTrimming = TextTrimming.CharacterEllipsis } } };
            Grid.SetRow(words, 1);
            Content = new Grid { RowSpacing = 14, RowDefinitions = { new() { Height = GridLength.Auto }, new() }, Children = { top, words } };
        }
        Say("", false);
        Click += (_, _) => go();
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

    public RoomPage() => Content = scroller = new ScrollViewer { Style = Paint.Style("PageScroller"), Padding = new(44, 34, 44, 40), Content = all };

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
                var some = new EvenPanel { Least = 262, Most = 3, Gap = 16, RowGap = 16, Margin = new(0, room is null ? 16 : 26, 0, 0) };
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

/// <summary>
/// The side bar, and the only way to get around: seven places, each with what is inside. Only the
/// one where one is stands open and shows its pages below it.
/// </summary>
public sealed partial class SideBar : UserControl
{
    private const string NewGroup = "new-group", Settings = "settings";
    private readonly MainWindow main = MainWindow.Current;
    private readonly StackPanel lines = new() { Spacing = 4, Padding = new(10, 6, 10, 12) };
    private readonly Dictionary<string, (Button Button, TextBlock Inside, InfoBadge Badge, StackPanel Words)> rooms = [];
    private readonly Dictionary<string, StackPanel> inside = [];
    private readonly Dictionary<string, Button> pages = [];
    private readonly Button settings;
    private readonly InfoBadge news = new() { Style = Paint.Style("AttentionDotInfoBadgeStyle"), HorizontalAlignment = HorizontalAlignment.Right, VerticalAlignment = VerticalAlignment.Center, Visibility = Visibility.Collapsed };
    private string groups = "-";
    private string here = "home";

    public SideBar()
    {
        AutomationProperties.SetName(this, "Places");
        AutomationProperties.SetLandmarkType(this, AutomationLandmarkType.Navigation);
        // Arrows go through it, and Tab goes on to the page.
        (TabFocusNavigation, XYFocusKeyboardNavigation) = (Microsoft.UI.Xaml.Input.KeyboardNavigationMode.Once, Microsoft.UI.Xaml.Input.XYFocusKeyboardNavigationMode.Enabled);
        foreach (var room in Places.Rooms)
        {
            lines.Children.Add(Line(room));
            var below = inside[room.Id] = new() { Spacing = 1, Margin = new(0, 0, 0, 8), Visibility = Visibility.Collapsed };
            foreach (var page in room.Pages) below.Children.Add(Page(page.Id, page.Title, () => main.Go(page.Id)));
            lines.Children.Add(below);
        }
        settings = Page(Settings, "Settings", () => main.Go(Settings));
        settings.Height = 42;
        settings.Padding = new(10, 0, 12, 0);
        settings.Content = new Grid { ColumnSpacing = 12, ColumnDefinitions = { new() { Width = new(34) }, new() }, Children = { new FontIcon { Glyph = "\uE713", FontSize = 15 }, Second(new TextBlock { Text = "Settings", VerticalAlignment = VerticalAlignment.Center }), Second(news) } };
        var foot = new Border { Padding = new(10, 4, 10, 10), Child = settings };
        Grid.SetRow(foot, 1);
        Content = new Grid { RowDefinitions = { new(), new() { Height = GridLength.Auto } }, Children = { new ScrollViewer { Style = Paint.Style("PageScroller"), VerticalScrollBarVisibility = ScrollBarVisibility.Hidden, Content = lines }, foot } };
    }

    private static T Second<T>(T item) where T : FrameworkElement { Grid.SetColumn(item, 1); return item; }

    private Button Line(Room room)
    {
        var about = new TextBlock { Text = room.Inside, Style = Paint.Style("SideAbout") };
        var words = Second(new StackPanel { VerticalAlignment = VerticalAlignment.Center, Spacing = 1, Children = { new TextBlock { Text = room.Title, Style = Paint.Style("SideTitle") }, about } });
        var badge = new InfoBadge { Style = Paint.Style("AskBadge"), HorizontalAlignment = HorizontalAlignment.Right, VerticalAlignment = VerticalAlignment.Center, Visibility = Visibility.Collapsed };
        Grid.SetColumn(badge, 2);
        var button = new Button
        {
            Style = Paint.Style("SideButton"), Height = 56, Padding = new(10, 0, 12, 0),
            Content = new Grid { ColumnSpacing = 12, ColumnDefinitions = { new() { Width = new(34) }, new(), new() { Width = GridLength.Auto } }, Children = { new Border { Width = 34, Height = 34, CornerRadius = new(8), Style = Paint.Style("TileSign"), Child = MainWindow.Sign(room.Id, room.Glyph, 15) }, words, badge } },
        };
        button.Click += (_, _) => main.Go(room.Id);
        rooms[room.Id] = (button, about, badge, words);
        return button;
    }

    private Button Page(string id, string title, Action go, string? glyph = null)
    {
        var words = new TextBlock { Text = title, VerticalAlignment = VerticalAlignment.Center, TextTrimming = TextTrimming.CharacterEllipsis };
        var state = new TextBlock { Style = Paint.Style("TileState"), VerticalAlignment = VerticalAlignment.Center, Tag = "state" };
        var line = new Grid { ColumnSpacing = 8, ColumnDefinitions = { new() { Width = GridLength.Auto }, new(), new() { Width = GridLength.Auto } }, Children = { Second(words) } };
        if (glyph is not null) line.Children.Add(new FontIcon { Glyph = glyph, FontSize = 11 });
        Grid.SetColumn(state, 2);
        line.Children.Add(state);
        var button = new Button { Style = Paint.Style("SideButton"), Height = 32, Padding = new(56, 0, 14, 0), CornerRadius = new(8), Content = line };
        AutomationProperties.SetName(button, title);
        button.Click += (_, _) => go();
        return pages[id] = button;
    }

    private static void Say(Button page, string words, bool asks)
    {
        if ((page.Content as Grid)?.Children.OfType<TextBlock>().FirstOrDefault(t => t.Tag as string == "state") is not { } state) return;
        (state.Text, state.Style) = (words, Paint.Style(asks ? "TileAsks" : "TileState"));
    }

    /// <summary>Whether there is a new version of the app.</summary>
    public bool HasNews { set => news.Visibility = value ? Visibility.Visible : Visibility.Collapsed; }

    /// <summary>Only the signs, for a narrow window.</summary>
    public bool IsNarrow
    {
        get;
        set
        {
            if (field == value) return;
            field = value;
            foreach (var (button, _, _, words) in rooms.Values) { words.Visibility = value ? Visibility.Collapsed : Visibility.Visible; button.Padding = new(value ? 4 : 10, 0, value ? 4 : 12, 0); }
            settings.Padding = new(value ? 4 : 10, 0, value ? 4 : 12, 0);
            Width = value ? 62 : double.NaN;
            Show();
        }
    }

    /// <summary>Marks where one is: the page, or the place when it is the place itself.</summary>
    public void Mark(string place)
    {
        if (here == place) { Show(); return; }
        var before = RoomOf(here);
        here = place;
        Show();
        if (RoomOf(here) is { } now && now != before && inside[now].Visibility == Visibility.Visible) Motion.Enter(inside[now], 0, -6, Motion.Side);
        if (pages.TryGetValue(here, out var page) && page != settings) page.StartBringIntoView(new() { AnimationDesired = false });
    }

    private static string? RoomOf(string id) => id == Settings ? null : id.StartsWith("group:", StringComparison.Ordinal) || id == NewGroup ? "servers" : id == "everything" ? "home" : Places.RoomOf(id)?.Id;

    /// <summary>What is there, how it stands, and where one is.</summary>
    public void Show()
    {
        var model = main.Model;
        var room = RoomOf(here);
        ShowGroups(model);
        foreach (var (id, below) in inside)
        {
            below.Visibility = id == room && !IsNarrow && below.Children.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
            foreach (var page in Places.Rooms.First(r => r.Id == id).Pages)
            {
                pages[page.Id].Visibility = page.IsOffered(model) ? Visibility.Visible : Visibility.Collapsed;
                Say(pages[page.Id], Places.Stands(main, page.Id).Asks ? "•" : "", true);
            }
        }
        // In a narrow window the place stands for its pages.
        var marked = IsNarrow && room is not null ? room : rooms.ContainsKey(here) || pages.ContainsKey(here) ? here : room;
        foreach (var (id, line) in rooms)
        {
            var asks = Places.Rooms.First(r => r.Id == id).Asking(model);
            (line.Badge.Value, line.Badge.Visibility) = (asks, asks > 0 && !IsNarrow ? Visibility.Visible : Visibility.Collapsed);
            Choose(line.Button, id == marked);
            var title = Places.Rooms.First(r => r.Id == id).Title;
            AutomationProperties.SetName(line.Button, $"{title}, {line.Inside.Text}{(asks > 0 ? $", {asks} waiting for you" : "")}");
            ToolTipService.SetToolTip(line.Button, IsNarrow ? title : null);
        }
        foreach (var (id, page) in pages) Choose(page, id == marked);
    }

    private static void Choose(Button button, bool isChosen)
    {
        button.Style = Paint.Style(isChosen ? "SideButtonOn" : "SideButton");
        AutomationProperties.SetItemStatus(button, isChosen ? "You are here" : "");
    }

    /// <summary>The groups below the servers, with how many each has.</summary>
    private void ShowGroups(AppModel model)
    {
        int count = model.Servers.Count, some = model.Grouped.Count;
        rooms["servers"].Inside.Text = count == 0 ? "Add your first one" : (count == 1 ? "1 server" : $"{count} servers") + (some == 0 ? "" : some == 1 ? ", 1 group" : $", {some} groups");
        var now = string.Join('\n', model.Grouped.Select(g => $"{g.Name} {g.Servers.Count}")) + model.Has("tags");
        if (now == groups) return;
        groups = now;
        var below = inside["servers"];
        foreach (var old in pages.Keys.Where(k => k.StartsWith("group:", StringComparison.Ordinal) || k == NewGroup).ToList()) pages.Remove(old);
        below.Children.Clear();
        foreach (var group in model.Grouped)
        {
            var name = group.Name;
            var line = Page("group:" + name, name, () => main.Go("group:" + name));
            Say(line, $"{group.Servers.Count}", false);
            AutomationProperties.SetName(line, $"{name}, group with {(group.Servers.Count == 1 ? "1 server" : $"{group.Servers.Count} servers")}");
            line.Tag = "group:" + name;
            line.ContextRequested += (_, args) => Bars.Open(GroupMenu.For(main, name), line, args);
            below.Children.Add(line);
        }
        if (!model.Has("tags")) return;
        var make = Page(NewGroup, "New group", () => main.NewGroup(main.Model.Marked), "\uE710");
        ToolTipService.SetToolTip(make, "Put servers together that belong together (Ctrl+Shift+N)");
        below.Children.Add(make);
    }

    /// <summary>For the test: what stands in it now from top to bottom, and what is marked.</summary>
    internal List<string> Entries => [.. Places.Rooms.SelectMany(r => (IEnumerable<string>)[r.Id, .. inside[r.Id].Visibility == Visibility.Visible ? pages.Where(p => inside[r.Id].Children.Contains(p.Value) && p.Value.Visibility == Visibility.Visible).OrderBy(p => inside[r.Id].Children.IndexOf(p.Value)).Select(p => p.Key) : []])];
    internal string? Chosen => rooms.Where(r => AutomationProperties.GetItemStatus(r.Value.Button).Length > 0).Select(r => r.Key).Concat(pages.Where(p => AutomationProperties.GetItemStatus(p.Value).Length > 0).Select(p => p.Key)).SingleOrDefault();
}

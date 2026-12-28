// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>
/// The side bar, and the only way to get around: seven places, each with what is inside. Only the
/// one where one is stands open and shows its pages below it. In a narrow window only the signs
/// are left, in a very narrow one nothing until it is asked for.
/// </summary>
public sealed partial class SideBar : NavigationView
{
    private const string NewGroup = "new-group", Settings = "settings", Group = "group:";
    private const int Slots = 12;
    private readonly MainWindow main = MainWindow.Current;
    private readonly Dictionary<string, (NavigationViewItem Item, TextBlock Inside)> rooms = [];
    private readonly Dictionary<string, NavigationViewItem> pages = [];
    /// <summary>One entry for each group. Those that are not needed are hidden and not taken away.</summary>
    private readonly List<NavigationViewItem> slots = [];
    private readonly NavigationViewItem newGroup;
    private string here = "home";

    public SideBar()
    {
        (IsBackButtonVisible, IsPaneToggleButtonVisible, IsTitleBarAutoPaddingEnabled) = (NavigationViewBackButtonVisible.Collapsed, false, false);
        (OpenPaneLength, CompactModeThresholdWidth, ExpandedModeThresholdWidth) = (260, 640, 860);
        AutomationProperties.SetName(this, "Places");
        foreach (var room in Places.Rooms)
        {
            var item = Room(room);
            foreach (var page in room.Pages) item.MenuItems.Add(pages[page.Id] = Page(page.Id, page.Title));
            MenuItems.Add(item);
        }
        for (var i = 0; i < Slots; i++) AddSlot();
        newGroup = Page(NewGroup, "New group");
        newGroup.Icon = new FontIcon { Glyph = "\uE710" };
        newGroup.SelectsOnInvoked = false;
        ToolTipService.SetToolTip(newGroup, "Put servers together that belong together (Ctrl+Shift+N)");
        rooms["servers"].Item.MenuItems.Add(newGroup);
        ItemInvoked += Go;
        PaneOpening += (_, _) => DispatcherQueue.TryEnqueue(() => Show());
        PaneClosing += (_, _) => { foreach (var (item, _) in rooms.Values) item.IsExpanded = false; };
        DisplayModeChanged += (_, _) => DispatcherQueue.TryEnqueue(() => Show());
        Loaded += (_, _) => { HasNews = HasNews; Show(); };
    }

    private NavigationViewItem Room(Room room)
    {
        var inside = new TextBlock { Text = room.Inside, Style = Paint.Style("SideAbout") };
        var item = new NavigationViewItem
        {
            Tag = room.Id, MinHeight = 52, Icon = MainWindow.Sign(room.Id, room.Glyph, 16), InfoBadge = Badge("AskBadge"),
            Content = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Spacing = 1, Children = { new TextBlock { Text = room.Title, Style = Paint.Style("SideTitle") }, inside } },
        };
        rooms[room.Id] = (item, inside);
        return item;
    }

    private static NavigationViewItem Page(string id, string title)
    {
        var item = new NavigationViewItem { Tag = id, Content = title, InfoBadge = Badge("AskBadge") };
        AutomationProperties.SetName(item, title);
        return item;
    }

    /// <summary>Its place is there from the start: an entry that gets one while it is chosen forgets to look chosen.</summary>
    private static InfoBadge Badge(string style) => new() { Style = Paint.Style(style), Visibility = Visibility.Collapsed };

    private void AddSlot()
    {
        var item = new NavigationViewItem { Tag = "", InfoBadge = Badge("CountBadge"), Visibility = Visibility.Collapsed };
        item.ContextRequested += (_, args) => { if (item.Tag is string { Length: > 6 } tag) Bars.Open(GroupMenu.For(main, tag[6..]), item, args); };
        rooms["servers"].Item.MenuItems.Insert(slots.Count, item);
        slots.Add(item);
    }

    private void Go(NavigationView sender, NavigationViewItemInvokedEventArgs args)
    {
        var tag = args.IsSettingsInvoked ? Settings : args.InvokedItemContainer?.Tag as string;
        if (tag is not { Length: > 0 }) return;
        // Only once the click is over: until then the view is at work on the same entries, and fails when they fold.
        DispatcherQueue.TryEnqueue(() =>
        {
            if (tag == NewGroup) { main.NewGroup(main.Model.Marked); return; }
            main.Go(tag);
            // A click also folds what is open and unfolds what is not. Where one is stays open.
            Show();
            // What lies over the page goes when somebody has chosen.
            if (DisplayMode != NavigationViewDisplayMode.Expanded && !rooms.ContainsKey(tag)) IsPaneOpen = false;
        });
    }

    /// <summary>Whether there is a new version of the app.</summary>
    public bool HasNews
    {
        get;
        set
        {
            field = value;
            if (SettingsItem is not NavigationViewItem item) return;
            item.InfoBadge ??= new InfoBadge { Style = Paint.Style("AttentionDotInfoBadgeStyle") };
            item.InfoBadge.Visibility = value ? Visibility.Visible : Visibility.Collapsed;
        }
    }

    private static string? RoomOf(string id) => id == Settings ? null : id.StartsWith(Group, StringComparison.Ordinal) ? "servers" : id == "everything" ? "home" : Places.RoomOf(id)?.Id;

    /// <summary>Marks where one is: the page, or the place when it is the place itself.</summary>
    public void Mark(string place)
    {
        here = place;
        Show();
    }

    private NavigationViewItem? Chosen => here == Settings ? SettingsItem as NavigationViewItem
        : pages.GetValueOrDefault(here) ?? slots.Find(s => (string)s.Tag == here) ?? (RoomOf(here) is { } room ? rooms[room].Item : null);

    /// <summary>What is there, how it stands, and where one is.</summary>
    public void Show()
    {
        var model = main.Model;
        var room = RoomOf(here);
        ShowGroups(model);
        foreach (var each in Places.Rooms)
        {
            var (item, inside) = rooms[each.Id];
            foreach (var page in each.Pages)
            {
                var line = pages[page.Id];
                line.Visibility = page.IsOffered(model) ? Visibility.Visible : Visibility.Collapsed;
                line.InfoBadge.Visibility = IsPaneOpen && Places.Stands(main, page.Id).Asks ? Visibility.Visible : Visibility.Collapsed;
            }
            var asks = each.Asking(model);
            (item.InfoBadge.Value, item.InfoBadge.Visibility) = (asks > 0 ? asks : -1, asks > 0 ? Visibility.Visible : Visibility.Collapsed);
            AutomationProperties.SetName(item, $"{each.Title}, {inside.Text}{(asks > 0 ? $", {asks} waiting for you" : "")}");
        }
        // Without words the pages would open as a menu.
        bool Opens(string id) => id == room && IsPaneOpen && rooms[id].Item.MenuItems.Count > 0;
        if (ReferenceEquals(SelectedItem, Chosen) && rooms.All(r => r.Value.Item.IsExpanded == Opens(r.Key))) return;
        // The mark would stay at a place that folds while it is on its way, so it goes first and comes back where one is.
        SelectedItem = null;
        foreach (var (id, (item, _)) in rooms) if (item.IsExpanded != Opens(id)) item.IsExpanded = Opens(id);
        UpdateLayout();
        SelectedItem = Chosen;
    }

    /// <summary>
    /// The groups with how many servers each has. Windows moves the mark from the entry that was
    /// chosen to the next one, and can end the app when either is not there. So nothing is chosen
    /// while groups come, go or change their places.
    /// </summary>
    private void ShowGroups(AppModel model)
    {
        var groups = model.Grouped;
        int count = model.Servers.Count, some = groups.Count;
        rooms["servers"].Inside.Text = count == 0 ? "Add your first one" : (count == 1 ? "1 server" : $"{count} servers") + (some == 0 ? "" : some == 1 ? ", 1 group" : $", {some} groups");
        newGroup.Visibility = model.Has("tags") ? Visibility.Visible : Visibility.Collapsed;
        List<string> tags = [.. groups.Select(g => Group + g.Name)];
        var isSame = slots.Count >= tags.Count && slots.Index().All(s => s.Index < tags.Count ? (string)s.Item.Tag == tags[s.Index] : s.Item.Visibility == Visibility.Collapsed);
        if (!isSame)
        {
            if (SelectedItem is NavigationViewItem now && slots.Contains(now) || slots.Count < tags.Count) SelectedItem = null;
            while (slots.Count < tags.Count) AddSlot();
            foreach (var (at, slot) in slots.Index())
            {
                var isThere = at < tags.Count;
                (slot.Tag, slot.Content, slot.Visibility) = isThere ? (tags[at], groups[at].Name, Visibility.Visible) : ("", "", Visibility.Collapsed);
            }
        }
        foreach (var (slot, group) in slots.Zip(groups))
        {
            (slot.InfoBadge.Value, slot.InfoBadge.Visibility) = (group.Servers.Count, IsPaneOpen ? Visibility.Visible : Visibility.Collapsed);
            AutomationProperties.SetName(slot, $"{group.Name}, group with {(group.Servers.Count == 1 ? "1 server" : $"{group.Servers.Count} servers")}");
        }
    }

    /// <summary>For the test: what stands in it now from top to bottom, and what is marked.</summary>
    internal List<string> Entries =>
    [
        .. MenuItems.OfType<NavigationViewItem>().SelectMany(r => (IEnumerable<NavigationViewItem>)[r, .. r.IsExpanded ? r.MenuItems.OfType<NavigationViewItem>().Where(p => p.Visibility == Visibility.Visible) : []]).Select(i => (string)i.Tag),
    ];
    internal string? Marked => ReferenceEquals(SelectedItem, SettingsItem) ? Settings : (SelectedItem as NavigationViewItem)?.Tag as string;
    /// <summary>For the test: the entry, as somebody presses it.</summary>
    internal NavigationViewItem? Entry(string id) => rooms.TryGetValue(id, out var room) ? room.Item : pages.GetValueOrDefault(id) ?? slots.Find(s => (string)s.Tag == id) ?? (id == NewGroup ? newGroup : id == Settings ? SettingsItem as NavigationViewItem : null);
}

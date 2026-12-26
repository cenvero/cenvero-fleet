// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Collections.ObjectModel;
using Microsoft.UI.Input;
using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Input;
using Windows.Foundation;
using Windows.System;

namespace Fleet.App.Controls;

/// <summary>A server's place, which can be marked. The box is there while the pointer is, or while any is marked.</summary>
public partial class ServerSlot(Server server) : Observable
{
    public string Name { get; } = server.Name;
    public string MarkName { get; } = "Mark " + server.Name;
    public Server Server { get; private set; } = server;
    public bool Marked { get; private set; }
    public bool Marking { get; private set; }
    public bool Hovered { get; set { field = value; Tell(nameof(ShowsBox)); Tell(nameof(ShowsLight)); Tell(nameof(Doing)); } }
    public bool ShowsBox => Marked || Marking || Hovered;
    public bool ShowsLight => !ShowsBox;

    public bool IsRunning => Server.Health is Health.Ok or Health.Attention;
    public double Load => Server.Cpu ?? 0;
    public string Busy => Server.Cpu is { } share ? $"{Math.Round(share * 100, MidpointRounding.AwayFromZero):0}" : "–";
    public string BusyWords => $"{Busy}% busy";
    /// <summary>What it does; while somebody points at it, how it is.</summary>
    public string Doing => Hovered && IsRunning ? $"Memory {Server.Memory.Percent()}, disk {Server.Disk.Percent()}, running for {Server.Uptime}" : Server.Doing;
    public virtual string Spoken => Marked ? $"{Server.Sentence}, marked" : Server.Sentence;

    public void SetMark(bool marked, bool marking)
    {
        if ((marked, marking) == (Marked, Marking)) return;
        (Marked, Marking) = (marked, marking);
        Tell("");
    }

    public void Update(Server now)
    {
        if (now == Server) return;
        Server = now;
        Tell(""); // everything
    }
}

/// <summary>A server that needs somebody, with what can be done about it.</summary>
public sealed partial class NeedSlot : ServerSlot
{
    private readonly Action<Insight, InsightStep> act;
    private readonly Action open;

    public NeedSlot(Server server, Insight insight, Action<Insight, InsightStep> act, Action open) : base(server)
    {
        (this.act, this.open, Insight) = (act, open, insight);
        Steps = Buttons();
    }

    public Insight Insight { get; private set; }
    public List<StepButton> Steps { get; private set; }

    public void Update(Insight insight)
    {
        if (insight.Id == Insight.Id && insight.Title == Insight.Title && insight.Detail == Insight.Detail && insight.Series.SequenceEqual(Insight.Series) && insight.Steps.SequenceEqual(Insight.Steps)) return;
        Insight = insight;
        Steps = Buttons();
        Tell("");
    }

    /// <summary>What can be done, two at most. A click on the card itself opens the server.</summary>
    private List<StepButton> Buttons()
    {
        List<StepButton> buttons = [.. Insight.Steps.Take(2).Select((step, i) => new StepButton(step.Title, Paint.Style(i == 0 ? "NeedAction" : "NeedSoftButton"), () => act(Insight, step)))];
        if (buttons.Count < 2) buttons.Add(new StepButton($"Open {Name}", Paint.Style(buttons.Count == 0 ? "NeedAction" : "NeedSoftButton"), open));
        return buttons;
    }
}

public sealed partial class StepButton(string title, Style look, Action action)
{
    public string Title { get; } = title;
    public Style Look { get; } = look;
    public void Do() => action();
}

/// <summary>
/// The whole fleet: one sentence, the computer that everything is wired to, what
/// needs somebody, and every server as a tile, or as a line in a large fleet.
/// </summary>
public sealed partial class Gallery : UserControl
{
    /// <summary>From here on tiles would be a wall.</summary>
    public const int ManyServers = 40;
    private const int FewNeeds = 4;
    private readonly List<(string Name, SectionTitle Title, ItemsRepeater Tiles, ObservableCollection<ServerSlot> Slots)> groups = [];
    private IReadOnlyCollection<string> marks = [];
    private bool showsAll, asLines;
    /// <summary>Where a range begins that is marked with the Shift key.</summary>
    private string? anchor;

    /// <summary>A server was chosen; the element, if any, is its tile.</summary>
    public event Action<string, UIElement?>? Opened;
    /// <summary>The user marked other servers than before.</summary>
    public event Action<IReadOnlyCollection<string>>? Marked;
    /// <summary>The user wants the menu of a server.</summary>
    public event Action<string, UIElement, Point?>? MenuWanted;
    /// <summary>The user wants lines instead of tiles, or tiles again.</summary>
    public event Action<bool>? LinesWanted;
    public Action<Insight, InsightStep>? Act { get; set; }
    public bool Running { set => Wires.Running = value; }
    /// <summary>What is about the fleet itself, below the sentence.</summary>
    public StackPanel General => Notes;

    public Gallery()
    {
        InitializeComponent();
        LayoutUpdated += (_, _) => Wire();
        SizeChanged += (_, args) =>
        {
            Computer.Visibility = args.NewSize.Width < 720 ? Visibility.Collapsed : Visibility.Visible;
            SentenceText.FontSize = args.NewSize.Width < 860 ? 46 : (double)Application.Current.Resources["TypeSentence"];
            SentenceText.LineHeight = SentenceText.FontSize * 1.08;
        };
    }

    public void Say((string Title, string More) words) => (SentenceText.Text, MoreText.Text) = (Wording.InTwo(words.Title), words.More);

    /// <summary>Servers with a problem first, then the rest by group.</summary>
    public void Show(IReadOnlyList<Server> servers, IReadOnlyList<Insight> insights, bool lines)
    {
        var byName = servers.ToDictionary(s => s.Name);
        ShowNeeds([.. insights.Where(i => byName.ContainsKey(i.Server))], byName);
        var troubled = insights.Select(i => i.Server).ToHashSet();
        var wanted = servers.Where(s => !troubled.Contains(s.Name)).GroupBy(s => s.Group).ToList();
        if (lines != asLines || !groups.Select(g => g.Name).SequenceEqual(wanted.Select(g => g.Key)))
        {
            asLines = lines;
            groups.Clear();
            Groups.Children.Clear();
            foreach (var group in wanted) Add(group.Key);
        }
        foreach (var (shown, group) in groups.Zip(wanted))
        {
            var all = servers.Count(s => s.Group == group.Key);
            shown.Title.More = all == 1 ? "1 server" : $"{all} servers";
            shown.Slots.Become([.. group], s => s.Name, s => s.Name, s => new ServerSlot(s), (slot, server) => slot.Update(server));
        }
        Mark(marks);
    }

    private void Add(string name)
    {
        var title = new SectionTitle { Title = name, Margin = (Thickness)Application.Current.Resources["SpaceHeading"] };
        if (groups.Count == 0)
        {
            title.Link = asLines ? "As tiles" : "As a list";
            title.Followed += () => LinesWanted?.Invoke(!asLines);
        }
        ObservableCollection<ServerSlot> list = [];
        var tiles = new ItemsRepeater
        {
            ItemsSource = list, ItemTemplate = (DataTemplate)Resources[asLines ? "LineTemplate" : "TileTemplate"], TabFocusNavigation = KeyboardNavigationMode.Local,
            Layout = asLines ? new StackLayout() : new UniformGridLayout { MinItemWidth = 280, MinItemHeight = 186, MinColumnSpacing = 22, MinRowSpacing = 22, ItemsStretch = UniformGridLayoutItemsStretch.Fill },
        };
        AutomationProperties.SetName(tiles, name);
        groups.Add((name, title, tiles, list));
        Groups.Children.Add(title);
        Groups.Children.Add(tiles);
    }

    private void ShowNeeds(List<Insight> insights, Dictionary<string, Server> byName)
    {
        var shown = showsAll ? insights : [.. insights.Take(FewNeeds)];
        Needs.Visibility = shown.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        MoreNeeds.Visibility = insights.Count > FewNeeds ? Visibility.Visible : Visibility.Collapsed;
        MoreNeeds.Content = showsAll ? "Show fewer" : $"Show all {insights.Count}";
        var cards = Needs.Children.OfType<ContentControl>().ToList();
        if (cards.Select(c => ((NeedSlot)c.Content).Name).SequenceEqual(shown.Select(i => i.Server)))
        {
            foreach (var (card, insight) in cards.Zip(shown))
            {
                ((NeedSlot)card.Content).Update(byName[insight.Server]);
                ((NeedSlot)card.Content).Update(insight);
            }
            return;
        }
        Needs.Children.Clear();
        foreach (var insight in shown)
        {
            var slot = new NeedSlot(byName[insight.Server], insight, (i, step) => Act?.Invoke(i, step), () => Opened?.Invoke(insight.Server, null));
            Needs.Children.Add(new ContentControl { Content = slot, ContentTemplate = (DataTemplate)Resources["NeedTemplate"], HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false });
        }
    }

    private void ShowAll(object sender, RoutedEventArgs args)
    {
        showsAll = !showsAll;
        AllWanted?.Invoke();
    }

    /// <summary>More or fewer of those that need somebody are to be shown.</summary>
    public event Action? AllWanted;

    // The cables

    /// <summary>To the cards of what needs somebody, else to the first row of tiles.</summary>
    private void Wire()
    {
        if (!IsLoaded || ActualWidth < 1) return;
        List<WireEnd> ends = [];
        if (Computer.Visibility == Visibility.Visible && (Needs.Children.Count > 0 || Notes.Visibility == Visibility.Collapsed))
        {
            foreach (var (element, slot, inset) in Row())
            {
                var at = element.TransformToVisual(Wires).TransformPoint(new Point(element.ActualWidth - inset, 0));
                ends.Add(new WireEnd(slot.Name, new Point(Math.Round(at.X), Math.Round(at.Y)), slot.Server.Health != Health.Offline));
            }
        }
        if (groups.Count > 0) groups[0].Title.Aside = Needs.Children.Count == 0 && ends.Exists(e => e.At.X > ActualWidth - 100) ? 48 : 0;
        var (left, right) = Computer.Feet;
        var origin = Computer.TransformToVisual(Wires).TransformPoint(default);
        Wires.Show(new Point(origin.X + left.X, origin.Y + left.Y), new Point(origin.X + right.X, origin.Y + right.Y), ends);
    }

    private IEnumerable<(FrameworkElement Element, ServerSlot Slot, double Inset)> Row()
    {
        if (Needs.Children.Count > 0)
        {
            var top = Needs.Children[0].ActualOffset.Y;
            foreach (var card in Needs.Children.OfType<ContentControl>()) if (card.ActualOffset.Y == top) yield return (card, (NeedSlot)card.Content, 62);
            yield break;
        }
        if (asLines || groups.Count == 0) yield break;
        var (_, _, tiles, list) = groups[0];
        float? first = null;
        for (var i = 0; i < list.Count; i++)
        {
            if (tiles.TryGetElement(i) is not FrameworkElement tile) yield break;
            first ??= tile.ActualOffset.Y;
            if (tile.ActualOffset.Y != first) yield break;
            yield return (tile, list[i], 32);
        }
    }

    // Marking

    private IEnumerable<ServerSlot> All => Needs.Children.OfType<ContentControl>().Select(c => (ServerSlot)c.Content).Concat(groups.SelectMany(g => g.Slots));

    /// <summary>Shows which servers are marked.</summary>
    public void Mark(IReadOnlyCollection<string> servers)
    {
        marks = servers;
        foreach (var slot in All) slot.SetMark(servers.Contains(slot.Name), servers.Count > 0);
    }

    /// <summary>As in Explorer: a click opens, with Ctrl it marks, with Shift it marks all up to here.</summary>
    private void OnTile(object sender, RoutedEventArgs args)
    {
        if (sender is not Button { Tag: ServerSlot slot } button) return;
        if (IsDown(VirtualKey.Shift)) Range(slot.Name);
        else if (IsDown(VirtualKey.Control)) Toggle(slot.Name);
        else Opened?.Invoke(slot.Name, button);
    }

    private void OnNeed(object sender, TappedRoutedEventArgs args)
    {
        if (sender is not Grid { Tag: NeedSlot slot }) return;
        if (IsDown(VirtualKey.Shift)) Range(slot.Name); else if (IsDown(VirtualKey.Control)) Toggle(slot.Name); else Opened?.Invoke(slot.Name, null);
    }

    private void OnMark(object sender, RoutedEventArgs args)
    {
        if (sender is not CheckBox { Tag: ServerSlot slot }) return;
        if (IsDown(VirtualKey.Shift)) Range(slot.Name); else Toggle(slot.Name);
    }

    private static bool IsDown(VirtualKey key) => InputKeyboardSource.GetKeyStateForCurrentThread(key).HasFlag(global::Windows.UI.Core.CoreVirtualKeyStates.Down);

    private void Toggle(string server)
    {
        anchor = server;
        Marked?.Invoke(marks.Contains(server) ? [.. marks.Where(m => m != server)] : [.. marks, server]);
    }

    private void Range(string server)
    {
        var names = All.Select(s => s.Name).ToList();
        int from = names.IndexOf(anchor ?? server), to = names.IndexOf(server);
        if (from < 0) from = to;
        Marked?.Invoke([.. marks.Union(names.GetRange(Math.Min(from, to), Math.Abs(to - from) + 1))]);
    }

    private void Settle(object sender, RoutedEventArgs args) => Tiles.Settle(((Grid)sender).Children[0]);
    private void Over(object sender, PointerRoutedEventArgs args) => Hover(sender, true);
    private void Out(object sender, PointerRoutedEventArgs args) => Hover(sender, false);

    private static void Hover(object sender, bool over)
    {
        if (sender is not Grid { Tag: ServerSlot slot } grid) return;
        slot.Hovered = over;
        if (grid.Children[0] is Button tile && slot is not NeedSlot) Tiles.Lift(tile, over);
    }

    // The keyboard sees what the pointer sees.
    private void Reached(object sender, RoutedEventArgs args) { if (sender is Button { Tag: ServerSlot slot, FocusState: FocusState.Keyboard }) slot.Hovered = true; }
    private void Parted(object sender, RoutedEventArgs args) { if (sender is Button { Tag: ServerSlot slot }) slot.Hovered = false; }

    private void Menu(UIElement sender, ContextRequestedEventArgs args)
    {
        if (sender is not Grid { Tag: ServerSlot slot }) return;
        MenuWanted?.Invoke(slot.Name, sender, args.TryGetPosition(sender, out var at) ? at : null);
        args.Handled = true;
    }
}

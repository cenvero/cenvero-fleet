// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Collections.ObjectModel;
using Microsoft.UI.Input;
using Microsoft.UI.Xaml.Input;
using Windows.System;

namespace Fleet.App.Controls;

/// <summary>One place in the rack: a server, one that needs help, or the name of a group.</summary>
public abstract class Slot(string key, double height) : Observable
{
    public string Key { get; } = key;
    public double Height { get; } = height;
}

/// <summary>A server's place, which can be marked. The box is there while the pointer is, or while any is marked.</summary>
public abstract class ServerSlot(string key, string name, double height) : Slot(key, height)
{
    public string Name { get; } = name;
    public string MarkName { get; } = "Mark " + name;
    public bool Marked { get; private set; }
    public bool Marking { get; private set; }
    public bool Hovered { get; set { field = value; Tell(nameof(ShowsBox)); Tell(nameof(ShowsLight)); } }
    public bool ShowsBox => Marked || Marking || Hovered;
    public bool ShowsLight => !ShowsBox;

    public void SetMark(bool marked, bool marking)
    {
        if ((marked, marking) == (Marked, Marking)) return;
        (Marked, Marking) = (marked, marking);
        Tell("");
    }
}

public sealed partial class GroupSlot(string name) : Slot("group " + name, 30)
{
    public string Name { get; } = name;
}

/// <summary>What fits next to each other; the same for all units.</summary>
public sealed partial class RackFrame : Observable
{
    public bool More { get; set => Set(ref field, value); } = true;
}

public sealed partial class UnitSlot(Server server, RackFrame frame) : ServerSlot(server.Name, server.Name, 44)
{
    public RackFrame Frame { get; } = frame;
    public Server Server { get; private set; } = server;
    public double Load => Server.Cpu ?? 0;
    public string Spoken => Marked ? $"{Server.Sentence}, marked" : Server.Sentence;
    public string Cpu => Server.Cpu.Percent();
    public string Memory => Server.Memory.Percent();
    public string Disk => Server.Disk.Percent();

    public void Update(Server now)
    {
        if (now == Server) return;
        Server = now;
        Tell(""); // everything
    }
}

public sealed partial class AlarmSlot : ServerSlot
{
    private readonly Action<Insight, InsightStep> act;
    private readonly Action open;

    public AlarmSlot(Server server, Insight insight, RackFrame frame, Action<Insight, InsightStep> act, Action open) : base("alarm " + server.Name, server.Name, 118)
    {
        (this.act, this.open, Frame, Server, Insight) = (act, open, frame, server, insight);
        Steps = Buttons();
    }

    public RackFrame Frame { get; }
    public Server Server { get; private set; }
    public Insight Insight { get; private set; }
    public List<StepButton> Steps { get; private set; }
    public bool HasSeries => Insight.Series.Count > 1;
    public bool HasLimit => Insight.Kind == InsightKind.DiskFull;

    public void Update(Server server, Insight insight)
    {
        Server = server;
        if (insight.Id == Insight.Id && insight.Title == Insight.Title && insight.Detail == Insight.Detail && insight.Series.SequenceEqual(Insight.Series)) return;
        Insight = insight;
        Steps = Buttons();
        Tell("");
    }

    /// <summary>What can be done, and always a way to the server.</summary>
    private List<StepButton> Buttons()
    {
        List<StepButton> buttons = [.. Insight.Steps.Select((step, i) => new StepButton(step.Title, Paint.Style(i == 0 ? "AlarmButton" : "StageButton"), () => act(Insight, step)))];
        if (!Insight.Steps.Any(s => s.Id is "open-files" or "open-terminal" or "view-logs")) buttons.Add(new StepButton($"Open {Server.Name}", Paint.Style("StageButton"), open));
        return buttons;
    }
}

public sealed partial class StepButton(string title, Style look, Action action)
{
    public string Title { get; } = title;
    public Style Look { get; } = look;
    public void Do() => action();
}

public sealed partial class SlotTemplates : DataTemplateSelector
{
    public DataTemplate? Group { get; set; }
    public DataTemplate? Unit { get; set; }
    public DataTemplate? Alarm { get; set; }
    protected override DataTemplate? SelectTemplateCore(object item) => item switch { GroupSlot => Group, UnitSlot => Unit, _ => Alarm };
    protected override DataTemplate? SelectTemplateCore(object item, DependencyObject container) => SelectTemplateCore(item);
}

/// <summary>The whole fleet as a rack: every server is a unit, wired to this computer.</summary>
public sealed partial class Rack : UserControl
{
    private const double Gap = 6;
    private readonly ObservableCollection<Slot> slots = [];
    private readonly RackFrame frame = new();

    /// <summary>A server was chosen; the element, if any, is its unit.</summary>
    public event Action<string, UIElement?>? Opened;
    public Action<Insight, InsightStep>? Act { get; set; }
    /// <summary>The user marked other servers than before.</summary>
    public event Action<IReadOnlyCollection<string>>? Marked;
    /// <summary>The user wants the menu of a server.</summary>
    public event Action<string, UIElement, Windows.Foundation.Point?>? MenuWanted;
    private IReadOnlyCollection<string> marks = [];
    /// <summary>Where a range begins that is marked with the Shift key.</summary>
    private string? anchor;
    public bool Running { set => Harness.Running = value; }

    public Rack()
    {
        InitializeComponent();
        SizeChanged += (_, args) =>
        {
            CableColumn.Width = new GridLength(args.NewSize.Width < 860 ? 170 : 264);
            frame.More = args.NewSize.Width >= 940;
        };
    }

    /// <summary>Servers with a problem first, then the rest by group.</summary>
    public void Show(IReadOnlyList<Server> servers, IReadOnlyList<Insight> insights)
    {
        var byName = servers.ToDictionary(s => s.Name);
        var troubled = insights.Select(i => i.Server).ToHashSet();
        List<(string Key, Server? Server, Insight? Insight, string Group)> wanted = [];
        foreach (var insight in insights) if (byName.TryGetValue(insight.Server, out var server)) wanted.Add(("alarm " + server.Name, server, insight, ""));
        foreach (var group in servers.Where(s => !troubled.Contains(s.Name)).GroupBy(s => s.Group))
        {
            wanted.Add(("group " + group.Key, null, null, group.Key));
            wanted.AddRange(group.Select(s => (s.Name, (Server?)s, (Insight?)null, "")));
        }
        slots.Become(wanted, s => s.Key, w => w.Key,
            w => w.Insight is { } insight ? new AlarmSlot(w.Server!, insight, frame, (i, step) => Act?.Invoke(i, step), () => Opened?.Invoke(insight.Server, null)) : w.Server is { } server ? new UnitSlot(server, frame) : new GroupSlot(w.Group),
            (slot, w) =>
            {
                if (slot is UnitSlot unit) unit.Update(w.Server!);
                if (slot is AlarmSlot alarm) alarm.Update(w.Server!, w.Insight!);
            });

        Mark(marks);
        List<CableEnd> ends = [];
        var y = 0.0;
        foreach (var slot in slots)
        {
            var server = slot switch { UnitSlot unit => unit.Server, AlarmSlot alarm => alarm.Server, _ => null };
            if (server is not null) ends.Add(new CableEnd(server.Name, y + slot.Height / 2, server.Health != Health.Offline, server.Cpu ?? 0));
            y += slot.Height + Gap;
        }
        Harness.Show(ends, Math.Max(0, y - Gap));
    }

    /// <summary>Shows which servers are marked.</summary>
    public void Mark(IReadOnlyCollection<string> servers)
    {
        marks = servers;
        foreach (var slot in slots.OfType<ServerSlot>()) slot.SetMark(servers.Contains(slot.Name), servers.Count > 0);
    }

    /// <summary>As in Explorer: a click opens, with Ctrl it marks, with Shift it marks all up to here.</summary>
    private void OnUnit(object sender, RoutedEventArgs args)
    {
        if (sender is not Button { Tag: UnitSlot slot } button) return;
        if (IsDown(VirtualKey.Shift)) Range(slot.Name);
        else if (IsDown(VirtualKey.Control)) Toggle(slot.Name);
        else Opened?.Invoke(slot.Name, button);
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
        var names = slots.OfType<ServerSlot>().Select(s => s.Name).ToList();
        int from = names.IndexOf(anchor ?? server), to = names.IndexOf(server);
        if (from < 0) from = to;
        Marked?.Invoke([.. marks.Union(names.GetRange(Math.Min(from, to), Math.Abs(to - from) + 1))]);
    }

    private void Over(object sender, PointerRoutedEventArgs args) { if (sender is Grid { Tag: ServerSlot slot }) slot.Hovered = true; }
    private void Out(object sender, PointerRoutedEventArgs args) { if (sender is Grid { Tag: ServerSlot slot }) slot.Hovered = false; }

    private void Menu(UIElement sender, ContextRequestedEventArgs args)
    {
        if (sender is not Grid { Tag: ServerSlot slot }) return;
        MenuWanted?.Invoke(slot.Name, sender, args.TryGetPosition(sender, out var at) ? at : null);
        args.Handled = true;
    }
}

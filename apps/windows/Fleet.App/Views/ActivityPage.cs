// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;
using Microsoft.UI.Xaml.Shapes;

namespace Fleet.App.Views;

/// <summary>What happened, as a table, and above it how busy every server was meanwhile.</summary>
public sealed partial class ActivityPage : UserControl, IPlace, IDrawn
{
    private const double Reach = 0.03;
    private const int Most = 300;
    private readonly MainWindow main = MainWindow.Current;
    private readonly Timeline line = new() { Margin = new Thickness(20, 0, 20, 0) };
    private readonly Grid legend = new() { Height = 38, Padding = new Thickness(20, 0, 20, 0) };
    private readonly ComboBox kinds = new() { MinWidth = 130, VerticalAlignment = VerticalAlignment.Center }, places = new() { MinWidth = 140, VerticalAlignment = VerticalAlignment.Center };
    private readonly Sheet sheet = new() { Called = "Events" };
    private readonly FreePane pane;
    private double? focus;
    private string kind = "", place = "";
    private bool filling;
    private List<Told> told = [];

    public ActivityPage()
    {
        pane = new(ShowDetails);
        var spans = Fields.Switch([Choice("1", "Hour"), Choice("24", "Day"), Choice("168", "Week"), Choice("720", "Month")], $"{main.Model.Hours}", hours => { focus = null; main.Model.ShowHours(int.Parse(hours, null)); }, "Time");
        AutomationProperties.SetName(kinds, "Kind");
        AutomationProperties.SetName(places, "Server");
        kinds.SelectionChanged += (_, _) => { if (!filling && kinds.SelectedItem is ComboBoxItem { Tag: string now }) { kind = now; ShowEvents(); } };
        places.SelectionChanged += (_, _) => { if (!filling && places.SelectedItem is ComboBoxItem { Tag: string now }) { place = now; ShowEvents(); } };
        var filters = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 8, Height = 48, Padding = new Thickness(20, 0, 20, 0), Children = { spans, kinds, places } };
        line.FocusMoved += to => { focus = to; ShowEvents(); };
        sheet.Columns = new(new("time", "Time", 128, sorts: false), new("event", "Event", 200, 1, sorts: false), new("kind", "Kind", 90, leaves: 2, sorts: false), new("server", "Server", 150, 0.25, leaves: 1, sorts: false));
        sheet.Above = new StackPanel { Children = { line, legend } };
        sheet.Empty = Bars.Beginning("No events", "Nothing was recorded for this selection", Pane.Act("Show all", null, () => { (focus, kind, place) = (null, "", ""); Show(); }));
        sheet.Picks += pane.Show;
        sheet.Opened += id => { if (told.Find(t => Id(t) == id) is { Servers: [var one] } && main.Model.Server(one) is not null) main.Open(one); };
        Content = new Grid { RowDefinitions = { new RowDefinition { Height = GridLength.Auto }, new RowDefinition() }, Children = { filters, sheet } };
        Grid.SetRow(sheet, 1);
    }

    public FrameworkElement Details => pane;
    public bool Land() => sheet.Enter();

    public void Come(object? what, bool isNew)
    {
        main.Model.PropertyChanged += Changed;
        Show();
    }

    public void Leave() => main.Model.PropertyChanged -= Changed;
    public void Redraw() => Show();
    private void Changed(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName is nameof(AppModel.Past)) Show(); }

    private static OfferChoice Choice(string id, string title) => new() { Id = id, Title = title };
    private static string Id(Told told) => $"{told.At.UtcTicks} {told.Event.Kind} {told.Event.Title} {told.Event.Detail}";

    private void Show()
    {
        var past = main.Model.Past;
        Fill(kinds, [("", "All kinds"), .. past.Events.Select(e => e.Kind).Distinct().Select(k => (k.ToString(), Words(k))).OrderBy(k => k.Item2, StringComparer.CurrentCultureIgnoreCase)], ref kind);
        Fill(places, [("", "All servers"), .. past.Rows.Select(r => r.Server).Union(past.Events.Select(e => e.Server).OfType<string>()).Order(StringComparer.OrdinalIgnoreCase).Select(s => (s, s))], ref place);
        line.Show(past, main.Model.Hours, focus);
        ShowEvents();
    }

    private void Fill(ComboBox box, List<(string Id, string Words)> all, ref string now)
    {
        var wanted = now;
        if (!all.Exists(a => a.Id == wanted)) now = wanted = "";
        if (box.Items.OfType<ComboBoxItem>().Select(i => (string)i.Tag).SequenceEqual(all.Select(a => a.Id)) && (box.SelectedItem as ComboBoxItem)?.Tag as string == wanted) return;
        filling = true;
        box.Items.Clear();
        foreach (var (id, words) in all) box.Items.Add(new ComboBoxItem { Content = words, Tag = id, IsSelected = id == wanted });
        filling = false;
    }

    private void ShowEvents()
    {
        var past = main.Model.Past;
        told = [.. Told.All(past.Events.Where(e => (kind.Length == 0 || e.Kind.ToString() == kind) && (place.Length == 0 || e.Server == place) && (focus is not { } at || Math.Abs(past.Position(e.At) - at) < Reach))).AsEnumerable().Reverse().Take(Most)];
        ShowLegend(past);
        sheet.Show([.. told.Select(Row)]);
        sheet.Picked ??= told.Count > 0 ? Id(told[0]) : null;
        pane.Show();
    }

    private SheetRow Row(Told told)
    {
        var (item, time, words, servers) = (told.Event, Wording.Moment(told.At, main.Model.Now), Words(told.Event.Kind), string.Join(", ", told.Servers));
        // Whole paths and the text of commands are in the details.
        var detail = item.IsCommand ? "" : item.Brief;
        FrameworkElement Named()
        {
            var cell = Cell.Named(new StatusSign { Health = item.Kind == ActivityKind.Offline ? Health.Offline : item.Kind == ActivityKind.Alert ? Health.Attention : Health.Ok }, item.Title, detail);
            if (item.Detail.Length > 0) ToolTipService.SetToolTip(cell, $"{item.Title} {item.Detail}");
            return cell;
        }
        return new(Id(told), $"{time} {servers}", $"{time}, {item.Title} {detail}, {servers}", () =>
        [
            Cell.Text(time, "InkText3"), Named(), Cell.Text(words), Cell.Text(servers),
        ]);
    }

    private static string Words(ActivityKind kind) => kind switch { ActivityKind.Exec => "Command", ActivityKind.Offline => "Lost", ActivityKind.Online => "Back", ActivityKind.Reboot => "Restart", ActivityKind.Config => "Setting", var other => other.ToString() };

    private void ShowLegend(Past past)
    {
        legend.Children.Clear();
        var scale = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 4, VerticalAlignment = VerticalAlignment.Center };
        TextBlock Say(string text) => new() { Text = text, Style = Paint.Style("Quiet"), FontSize = 12, VerticalAlignment = VerticalAlignment.Center, Margin = new Thickness(0, 0, 3, 0) };
        scale.Children.Add(Say("Idle"));
        for (var i = 0; i < 5; i++) scale.Children.Add(new Rectangle { Width = 12, Height = 10, Fill = Paint.Solid(Paint.Heat(i / 5.0 + 0.05)) });
        scale.Children.Add(Say(" Busy"));
        legend.Children.Add(scale);
        if (focus is not { } at) return;
        var all = Pane.Act("All times", null, () => { focus = null; Show(); }, "BareButton");
        legend.Children.Add(new StackPanel { Orientation = Orientation.Horizontal, Spacing = 4, HorizontalAlignment = HorizontalAlignment.Right, VerticalAlignment = VerticalAlignment.Center, Children = { Say($"Around {Wording.Moment(past.At(at), main.Model.Now)}"), all } });
    }

    private void ShowDetails()
    {
        if (told.Find(t => Id(t) == sheet.Picked) is not { } now) { pane.Say("", "none", () => [Pane.Words("Pick an event to see all of it", "InkText3")]); return; }
        var item = now.Event;
        pane.Say(Id(now), Id(now) + string.Join(',', now.Servers), () =>
        [
            Pane.Title(item.Title),
            new TextBlock { Text = item.At.ToLocalTime().ToString("G", System.Globalization.CultureInfo.CurrentCulture), Style = Paint.Style("Quiet"), Margin = new Thickness(0, 0, 0, 16) },
            item.Detail.Length == 0 ? null : Pane.Part(item.Kind == ActivityKind.Exec ? "What ran" : "What happened", item.Kind is ActivityKind.Exec or ActivityKind.Transfer ? Pane.Code(item.Detail) : Pane.Words(item.Detail, "InkText")),
            now.Servers.Count == 0 ? null : Pane.Part(now.Servers.Count == 1 ? "Server" : "Servers",
            [
                .. now.Servers.Take(12).Select(name => Pane.Line(name, "", main.Model.Server(name)?.Group ?? "", go: () => main.Open(name))),
                now.Servers.Count > 12 ? Pane.Words($"and {now.Servers.Count - 12} more") : null,
                item.Kind == ActivityKind.Offline && now.Servers is [var lost] && main.Model.Server(lost) is { Health: Health.Offline } ? Pane.Acts(Pane.Act("Reconnect", null, () => main.Model.Reconnect(lost))) : null,
            ]),
        ]);
    }
}

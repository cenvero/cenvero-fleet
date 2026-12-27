// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;
using Microsoft.UI.Xaml.Shapes;

namespace Fleet.App.Views;

/// <summary>What happened, as a list, and for those who want it how busy every server was meanwhile.</summary>
public sealed partial class ActivityPage : UserControl, IPlace, IDrawn
{
    private const double Reach = 0.03;
    private const int Most = 300;
    private readonly MainWindow main = MainWindow.Current;
    private readonly Timeline line = new() { Margin = new Thickness(20, 0, 20, 0) };
    private readonly Grid legend = new() { Height = 38, Padding = new Thickness(20, 0, 20, 0) };
    private readonly StackPanel load, chosen = new() { Orientation = Orientation.Horizontal, Spacing = 6, VerticalAlignment = VerticalAlignment.Center };
    private readonly Button filter, busy;
    private string BusyWords => main.Preferences.ActivityLoad ? "Hide how busy they were" : "How busy they were";
    private readonly Sheet sheet = new() { Called = "Events" };
    private readonly FreePane pane;
    private double? focus;
    private string kind = "", place = "";
    private List<Told> told = [];

    public ActivityPage()
    {
        pane = new(ShowDetails);
        var spans = Fields.Switch([Choice("1", "Hour"), Choice("24", "Day"), Choice("168", "Week"), Choice("720", "Month")], $"{main.Model.Hours}", hours => { focus = null; main.Model.ShowHours(int.Parse(hours, null)); }, "Time");
        filter = Bars.Menu("Filter", "Only some kinds, or one server", Choices);
        busy = Pane.Act(BusyWords, null, () => ShowLoad(!main.Preferences.ActivityLoad), "BareButton");
        ToolTipService.SetToolTip(busy, "Every server over the time shown");
        foreach (var (column, item) in new FrameworkElement[] { spans, filter, chosen, busy }.Index()) Grid.SetColumn(item, column);
        var filters = new Grid { ColumnSpacing = 10, Height = 48, Padding = new Thickness(20, 0, 12, 0), ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { spans, filter, chosen, busy } };
        load = new StackPanel { Children = { line, legend } };
        line.FocusMoved += to => { focus = to; ShowEvents(); };
        sheet.Columns = new(new("when", "When", 128, sorts: false), new("event", "Event", 260, 1, sorts: false), new("server", "Server", 150, 0.25, leaves: 1, sorts: false));
        sheet.Above = load;
        sheet.Empty = Bars.Beginning("No events", "Nothing was recorded for this selection", Pane.Act("Show all", null, () => { (focus, kind, place) = (null, "", ""); Show(); }));
        sheet.Picks += pane.Show;
        sheet.Opened += id => { if (told.Find(t => Id(t) == id) is { Servers: [var one] } && main.Model.Server(one) is not null) main.Open(one); };
        Content = new Grid { RowDefinitions = { new RowDefinition { Height = GridLength.Auto }, new RowDefinition() }, Children = { filters, sheet } };
        Grid.SetRow(sheet, 1);
    }

    public FrameworkElement Details => pane;
    public bool HasDetails => told.Exists(t => Id(t) == sheet.Picked);
    public void LetGo() { sheet.Picked = null; pane.Show(); }
    public bool Land() => sheet.Enter();

    public void Come(object? what, bool isNew)
    {
        main.Model.PropertyChanged += Changed;
        if (isNew) sheet.Picked = null;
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
        if (!past.Events.Any(e => e.Kind.ToString() == kind)) kind = "";
        if (!Places(past).Contains(place)) place = "";
        load.Visibility = main.Preferences.ActivityLoad ? Visibility.Visible : Visibility.Collapsed;
        if (main.Preferences.ActivityLoad) line.Show(past, main.Model.Hours, focus);
        ShowEvents();
    }

    private static List<string> Places(Past past) => [.. past.Rows.Select(r => r.Server).Union(past.Events.Select(e => e.Server).OfType<string>()).Order(StringComparer.OrdinalIgnoreCase)];

    /// <summary>Shows how busy the servers were above the events, or not.</summary>
    internal void ShowLoad(bool now)
    {
        main.Preferences.ActivityLoad = now;
        if (!Script.Active) main.Preferences.Save();
        focus = null;
        (busy.Content as TextBlock)!.Text = BusyWords;
        AutomationProperties.SetName(busy, BusyWords);
        Show();
    }

    /// <summary>For the pictures.</summary>
    internal void Only(string kind, string place) { (this.kind, this.place) = (kind, place); Show(); }

    private MenuFlyout Choices()
    {
        var past = main.Model.Past;
        var menu = new MenuFlyout { Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.BottomEdgeAlignedRight };
        void Add(IList<MenuFlyoutItemBase> to, string group, string words, bool isNow, Action choose)
        {
            var item = new RadioMenuFlyoutItem { Text = words, GroupName = group, IsChecked = isNow };
            item.Click += (_, _) => { choose(); Show(); };
            to.Add(item);
        }
        Add(menu.Items, "kind", "Everything", kind.Length == 0, () => kind = "");
        foreach (var (id, words) in past.Events.Select(e => e.Kind).Distinct().Select(k => (k.ToString(), Words(k))).OrderBy(k => k.Item2, StringComparer.CurrentCultureIgnoreCase)) Add(menu.Items, "kind", words, kind == id, () => kind = id);
        menu.Items.Add(new MenuFlyoutSeparator());
        var places = new MenuFlyoutSubItem { Text = "Server" };
        Add(places.Items, "place", "All servers", place.Length == 0, () => place = "");
        foreach (var name in Places(past)) Add(places.Items, "place", name, place == name, () => place = name);
        menu.Items.Add(places);
        return menu;
    }

    /// <summary>What the list leaves out has to be seen, and one click shows it again.</summary>
    private void ShowChosen()
    {
        chosen.Children.Clear();
        void Add(string words, string spoken, Action again)
        {
            var chip = Pane.Act(words, null, () => { again(); Show(); });
            chip.Content = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 7, Children = { new TextBlock { Text = words }, new FontIcon { Glyph = "\uE711", FontSize = 9, Margin = new Thickness(0, 1, 0, 0) } } };
            AutomationProperties.SetName(chip, spoken);
            ToolTipService.SetToolTip(chip, spoken);
            chosen.Children.Add(chip);
        }
        if (kind.Length > 0) Add(Words(Enum.Parse<ActivityKind>(kind)), "Show all kinds again", () => kind = "");
        if (place.Length > 0) Add(place, "Show all servers again", () => place = "");
    }

    private void ShowEvents()
    {
        var past = main.Model.Past;
        told = [.. Told.All(past.Events.Where(e => (kind.Length == 0 || e.Kind.ToString() == kind) && (place.Length == 0 || e.Server == place) && (focus is not { } at || Math.Abs(past.Position(e.At) - at) < Reach))).AsEnumerable().Reverse().Take(Most)];
        ShowLegend(past);
        ShowChosen();
        sheet.Show([.. told.Select(Row)]);
        pane.Show();
    }

    private SheetRow Row(Told told)
    {
        var (item, time, servers) = (told.Event, Wording.Moment(told.At, main.Model.Now), string.Join(", ", told.Servers));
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
            Cell.Tip(Cell.Text(time, "InkText3"), told.At.ToLocalTime().ToString("F", System.Globalization.CultureInfo.CurrentCulture)), Named(), Cell.Text(servers),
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
        if (told.Find(t => Id(t) == sheet.Picked) is not { } now) { pane.Say("", "none", () => []); return; }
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

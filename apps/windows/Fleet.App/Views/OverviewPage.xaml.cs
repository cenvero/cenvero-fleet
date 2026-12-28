// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>The first page: how things are in one sentence, the fleet as a tree, and the one thing that matters most now. Below it is what people come for.</summary>
public sealed partial class OverviewPage : UserControl, IPlace, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly OverviewDetails news = new();
    private readonly ServerDetails picked = new();
    private readonly Grid beside = new();
    private readonly Dictionary<string, Tile> wishes = [];
    private string shownThings = "", shownWishes = "", shownHint = "-";
    private bool showsAll;

    public OverviewPage()
    {
        InitializeComponent();
        beside.Children.Add(news);
        beside.Children.Add(picked);
    }

    public FrameworkElement Details => beside;
    public bool HasDetails => main.Model.Servers.Count > 0 && (main.Model.Marked.Count > 0 || main.Preferences.OverviewMore);
    public void LetGo() { if (main.Model.Marked.Count > 0) main.Model.Mark([]); else TellElse(false); }
    public bool Land() => Tree.Stop?.Focus(FocusState.Programmatic) == true;

    public void Redraw()
    {
        (shownThings, shownHint) = ("", "-");
        Show();
    }

    public void Come(object? what, bool isNew)
    {
        main.Model.PropertyChanged += Changed;
        main.Model.Jobs.PropertyChanged += OtherChanged;
        main.Model.Books.PropertyChanged += OtherChanged;
        main.Model.Features.PropertyChanged += FeaturesChanged;
        Tree.Rests = false;
        if (isNew) showsAll = false;
        Show();
    }

    public void Leave()
    {
        main.Model.PropertyChanged -= Changed;
        main.Model.Jobs.PropertyChanged -= OtherChanged;
        main.Model.Books.PropertyChanged -= OtherChanged;
        main.Model.Features.PropertyChanged -= FeaturesChanged;
        Tree.Rests = true;
    }

    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        if (args.PropertyName is nameof(AppModel.Servers) or nameof(AppModel.Insights) or nameof(AppModel.Approvals) or nameof(AppModel.Past) or nameof(AppModel.Looked) or nameof(AppModel.Online)) Show();
        if (args.PropertyName is nameof(AppModel.Marked)) { Tree.Show(); ShowBeside(); }
    }

    private void FeaturesChanged(object? sender, PropertyChangedEventArgs args) { ShowWishes(); if (args.PropertyName is "now" or "tunnels" or "schedules") ShowBeside(); }
    private void OtherChanged(object? sender, PropertyChangedEventArgs args) => Show();
    private void AddServer(object sender, RoutedEventArgs args) => main.AddServer();
    private void ShowElse(object sender, RoutedEventArgs args) { main.Model.Mark([]); TellElse(true); }

    /// <summary>Shows what runs, what comes next and what happened, or puts it away again.</summary>
    internal void TellElse(bool now)
    {
        main.Preferences.OverviewMore = now;
        if (!Script.Active) main.Preferences.Save();
        ShowBeside();
    }

    private void Show()
    {
        var model = main.Model;
        var none = model.Servers.Count == 0;
        (Whole.Visibility, First.Visibility) = none ? (Visibility.Collapsed, Visibility.Visible) : (Visibility.Visible, Visibility.Collapsed);
        if (none) { ShowBeside(); return; }
        Hello.Text = model.Headline.Title;
        var problems = model.Problems;
        // The cards tell what is with these, so the second sentence is about the others.
        var told = problems.SelectMany(p => p.Servers).ToHashSet(StringComparer.Ordinal);
        List<Server> others = [.. model.Servers.Where(s => s.Health != Health.Ok && !told.Contains(s.Name))];
        var isQuiet = ShowThings(problems) && others.Count == 0;
        More.Text = isQuiet ? "Nothing needs you right now" : others.Count > 0 ? Plainly.Fleet(others, []).More : "";
        More.Visibility = More.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        Tree.Show();
        ShowBeside();
        ShowWishes();
    }

    private void ShowBeside()
    {
        var isPicked = main.Model.Marked.Count > 0;
        (news.Visibility, picked.Visibility) = isPicked ? (Visibility.Collapsed, Visibility.Visible) : (Visibility.Visible, Visibility.Collapsed);
        if (isPicked) picked.Show(); else if (main.Preferences.OverviewMore) news.Show();
        Else.Visibility = !isPicked && main.Preferences.OverviewMore ? Visibility.Collapsed : Visibility.Visible;
        main.FitDetails();
    }

    private void ShowEverything(object sender, RoutedEventArgs args) => main.Go("everything");
    internal void ShowRest(object? sender, RoutedEventArgs? args) { showsAll = !showsAll; Show(); }

    // What people come for

    private void ShowWishes()
    {
        var model = main.Model;
        if (model.Servers.Count == 0) return;
        var now = $"{model.Has("tokens")}";
        if (now != shownWishes)
        {
            shownWishes = now;
            wishes.Clear();
            Wishes.Children.Clear();
            void Add(string id, string glyph, string title, string about, Action go, bool isThere = true) { if (isThere) Wishes.Children.Add(wishes[id] = new(glyph, title, about, go)); }
            Add("updates", "\uE896", "Update my servers", "One after the other. Fleet stops if something goes wrong", () => main.Go("updates"));
            Add("terminal", "\uE756", "Work on a server", "Open a terminal, look at its logs, restart a service", () => main.Go("terminal"));
            Add("files", "\uE8B7", "Copy files", "From this PC to a server and back, or between two servers", () => main.Go("files"));
            Add("automate", "\uE945", "Let it happen by itself", "Every night, or the same steps on many servers", () => main.Go("automate"));
            Add("access", "\uE77B", "Let someone in", "A colleague, a script or an AI agent, with limits you set", () => main.Go("access"), model.Has("tokens"));
            Add("add", "\uE710", "Add a server", "Fleet needs its address and a way to sign in once", main.AddServer);
        }
        var updates = Places.Updates(model).All;
        wishes["updates"].Say(updates > 0 ? $"{updates} ready" : "", false);
        ShowHint();
    }

    /// <summary>One thing at a time that this fleet does not use yet and would gain from. Nobody reads a tour; a word at the right place is read.</summary>
    private void ShowHint()
    {
        var (model, features) = (main.Model, main.Model.Features);
        List<(string Id, bool IsThere, string Title, string Text, string Button, Action Go)> all =
        [
            ("backup", model.Has("backups") && features.Backups is { } known && (known.Backups?.Count ?? 0) == 0, "Fleet itself has no backup yet", "If this PC breaks, you would have to add every server again", "Set it up", () => main.Go("backups")),
            ("floating", model.Servers.Any(s => model.CanOpenShell(s.Name)), "Keep a terminal in sight", "A floating terminal has a window of its own. It stays while you do something else in Fleet", "Open one", () => main.OpenFloating(model.Servers.First(s => model.CanOpenShell(s.Name)).Name)),
            ("notices", model.Has("notify") && features.Notices is { } notices && (notices.Targets?.Count ?? 0) == 0, "Hear about it when this PC is asleep", "Fleet can write to a chat when a server stops answering", "Choose a chat", () => main.Go("notices")),
            ("groups", model.Has("tags") && model.Servers.Count > 3 && model.Grouped.Count == 0, "Put servers into groups", "Then you can update them, or run something on them, all at once", "Make a group", () => main.NewGroup()),
            ("schedules", model.Has("schedules") && !features.Schedules.Refreshing && (features.Schedules.Schedules?.Count ?? 0) == 0, "Let a server do something every night", "Such as a backup of its database. It also works while this PC is off", "Make a schedule", () => main.Go("schedules")),
            ("watched", model.Has("drift") && (features.Watched.Servers?.Count ?? 0) == 0, "Know when a configuration changes", "Fleet watches the files you choose, and can put the old one back", "Choose files", () => main.Go("watched")),
            ("guards", model.Has("guards") && model.Servers.Any(s => s is { Health: Health.Ok, IsWindows: false }), "Try something risky without fear", "Say how to undo it. The server does that by itself unless you keep the change", "Show me", () => { if (model.Servers.FirstOrDefault(s => s is { Health: Health.Ok, IsWindows: false }) is { } one) _ = main.Present(new GuardDialog(one.Name)); }),
            ("rules", model.Has("rules") && features.Rules.Never.Count + features.Rules.Ask.Count == 0, "Keep a dangerous command from ever running", "Whoever wants it to run: you, a script or an AI agent", "Make a rule", () => main.Go("rules")),
        ];
        var hint = all.FirstOrDefault(h => h.IsThere && !main.Preferences.HintsGone.Contains(h.Id));
        if (shownHint == (hint.Id ?? "")) return;
        shownHint = hint.Id ?? "";
        if (hint.Id is null) { Hint.Content = null; return; }
        var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Spacing = 2, Children = { new TextBlock { Text = hint.Title, Style = Paint.Style("RowName"), TextWrapping = TextWrapping.Wrap }, new TextBlock { Text = hint.Text, Style = Paint.Style("Reading"), FontSize = 14 } } };
        var go = Pane.Act(hint.Button, null, hint.Go);
        var gone = new Button { Style = Paint.Style("QuietButton"), Padding = default, Width = 32, Height = 32, HorizontalContentAlignment = HorizontalAlignment.Center, Content = new FontIcon { Glyph = "\uE711", FontSize = 11 } };
        AutomationProperties.SetName(gone, "Do not suggest this again");
        ToolTipService.SetToolTip(gone, "Not interested");
        gone.Click += (_, _) => { main.Preferences.HintsGone.Add(hint.Id); if (!Script.Active) main.Preferences.Save(); ShowHint(); };
        foreach (var (at, part) in new FrameworkElement[] { words, go, gone }.Index()) { Grid.SetColumn(part, at + 1); part.VerticalAlignment = VerticalAlignment.Center; }
        Hint.Content = new Border
        {
            Margin = new(0, 26, 0, 0), Padding = new(0, 17, 0, 18), BorderBrush = Paint.Brush("Line"), BorderThickness = new(0, 1, 0, 1),
            Child = new Grid { ColumnSpacing = 14, ColumnDefinitions = { new() { Width = GridLength.Auto }, new(), new() { Width = GridLength.Auto }, new() { Width = GridLength.Auto } }, Children = { new Border { Width = 40, Height = 40, CornerRadius = new(20), Style = Paint.Style("TileSign"), Child = new FontIcon { Glyph = "\uEA80", FontSize = 16 } }, words, go, gone } },
        };
    }

    // What needs somebody

    /// <summary>Something that needs somebody: what it is, why, what helps, and the steps, the best one first.</summary>
    private sealed record Thing(string Key, Health Sign, string Title, string Detail, string Helps, List<(string Title, Action Do)> Steps, string? Server = null)
    {
        public string Print => $"{Key}|{Sign}|{Title}|{Detail}|{string.Join(',', Steps.Select(s => s.Title))}";
    }

    /// <summary>The one thing that matters most, large, and the others behind it: who sees five problems at once begins with none. True when none of them asks for a person.</summary>
    private bool ShowThings(List<Problem> problems)
    {
        var model = main.Model;
        List<Thing> all = [.. problems.Select(Of)];
        // Requests, updates and questions are told below in words of their own.
        foreach (var i in model.Insights.Where(i => i.Server.Length == 0 && i.Kind is not (InsightKind.Approval or InsightKind.Update or InsightKind.Question))) all.Add(new(i.Id, Health.Attention, i.Title, i.Detail, Advice.Of(i.Kind)?.Helps ?? "", Steps(i)));
        foreach (var run in model.Books.Questions) all.Add(new("asks " + run.Id, Health.Attention, "A playbook has a question", run.Heading, "It waits until you answer. Nothing goes on by itself", [("Answer", () => main.OpenRun(run.Id))]));
        if (model.Waiting is > 0 and var waiting) all.Add(new("approvals", Health.Attention, waiting == 1 ? "One request waits for your yes" : $"{Wording.Spelled(waiting)} requests wait for your yes", "Somebody, a script or an AI agent wants to do something", "Look at what exactly would run, then say yes or no", [("Look at them", () => main.Go("approvals"))]));
        var isQuiet = all.Count == 0;
        var (updates, security) = Places.Updates(model);
        if (updates > 0) all.Add(new("updates", Health.Ok, updates == 1 ? "One update is ready" : $"{updates} updates are ready", security > 0 ? security == updates ? "For security" : $"{security} of them for security" : "", "Fleet installs them on one server after the other, and stops if something goes wrong", [("Show them", () => main.Go("updates"))]));
        var now = $"{showsAll}\n{string.Join('\n', all.Select(t => t.Print))}";
        if (now == shownThings) return isQuiet;
        shownThings = now;
        Next.Content = all.Count > 0 ? Large(all[0]) : null;
        Next.Visibility = all.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        Others.Children.Clear();
        if (showsAll) foreach (var thing in all.Skip(1)) Others.Children.Add(Small(thing));
        Rest.Visibility = all.Count > 1 ? Visibility.Visible : Visibility.Collapsed;
        Rest.Content = showsAll ? "Show less" : all.Count == 2 ? "One more thing" : $"{all.Count - 1} more things";
        return isQuiet;
    }

    private List<(string, Action)> Steps(Insight insight) => [.. insight.Steps.Select(step => (step.Title, (Action)(() => main.Act(insight, step))))];

    private Thing Of(Problem problem)
    {
        List<(string, Action)> steps = problem.Servers.Count == 1 ? Steps(problem.Insight) : [("Reconnect all", () => { foreach (var name in problem.Servers) main.Model.Reconnect(name); }), ("Show them", () => main.Go("servers:problems"))];
        if (problem.Servers is [var one]) steps.AddRange([($"Details of {one}", () => main.Model.Mark([one])), ($"Open {one}", () => main.Open(one))]);
        return new(problem.Insight.Id + problem.Name, problem.IsLost || problem.Insight.Kind == InsightKind.ServiceFailed ? Health.Offline : Health.Attention, Plainly.Sentence(problem), problem.Servers.Count == 1 ? problem.Insight.Detail : problem.Why, Advice.Of(problem.Insight.Kind)?.Helps ?? "", steps, problem.Servers is [var server] ? server : null);
    }

    /// <summary>The other steps, for those who want one of them.</summary>
    private static Button Menu(Thing thing, int from)
    {
        MenuFlyout Others()
        {
            var menu = new MenuFlyout { Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.BottomEdgeAlignedRight };
            foreach (var (name, act) in thing.Steps.Skip(from))
            {
                var item = new MenuFlyoutItem { Text = name };
                item.Click += (_, _) => act();
                menu.Items.Add(item);
            }
            return menu;
        }
        var more = Bars.Opens(new Button { Style = Paint.Style("QuietButton"), Padding = default, Width = 34, Height = 34, HorizontalContentAlignment = HorizontalAlignment.Center, Content = new FontIcon { Glyph = "\uE712", FontSize = 15 } }, Others);
        AutomationProperties.SetName(more, $"More for {thing.Title}");
        return more;
    }

    private Border Large(Thing thing)
    {
        var words = new StackPanel { Spacing = 5, Children = { new TextBlock { Text = thing.Title, FontSize = 20, Style = Paint.Style("Sentence"), TextWrapping = TextWrapping.Wrap } } };
        if (thing.Detail.Length > 0) words.Children.Add(Pane.Rich(new TextBlock { Style = Paint.Style("Reading") }, thing.Detail));
        if (thing.Helps.Length > 0) words.Children.Add(new TextBlock { Text = thing.Helps, Style = Paint.Style("Reading") });
        var acts = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 8, Margin = new(0, 13, 0, 0) };
        if (thing.Steps.Count > 0) acts.Children.Add(Pane.Act(thing.Steps[0].Title, null, thing.Steps[0].Do, main.PrimaryStyle == "AccentButton" ? "MainButton" : "SoftButton"));
        if (thing.Steps.Count > 1) acts.Children.Add(Pane.Act(thing.Steps[1].Title, null, thing.Steps[1].Do, "BareButton"));
        if (thing.Steps.Count > 2) acts.Children.Add(Menu(thing, 2));
        words.Children.Add(acts);
        Grid.SetColumn(words, 1);
        return Box(thing, new(22, 20, 22, 22), 8, new Grid { ColumnSpacing = 18, ColumnDefinitions = { new() { Width = GridLength.Auto }, new() }, Children = { new Viewbox { Width = 17, Height = 17, VerticalAlignment = VerticalAlignment.Top, Margin = new(0, 7, 0, 0), Child = new StatusSign { Health = thing.Sign } }, words } });
    }

    private Border Small(Thing thing)
    {
        var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Spacing = 2, Children = { new TextBlock { Text = thing.Title, Style = Paint.Style("RowName"), TextWrapping = TextWrapping.Wrap } } };
        if (thing.Detail.Length > 0) words.Children.Add(Pane.Rich(new TextBlock { Style = Paint.Style("Reading"), FontSize = 14 }, thing.Detail));
        var acts = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 4, VerticalAlignment = VerticalAlignment.Center };
        if (thing.Steps.Count > 0) acts.Children.Add(Pane.Act(thing.Steps[0].Title, null, thing.Steps[0].Do));
        if (thing.Steps.Count > 1) acts.Children.Add(Menu(thing, 1));
        Grid.SetColumn(words, 1);
        Grid.SetColumn(acts, 2);
        return Box(thing, new(22, 12, 14, 13), 8, new Grid { ColumnSpacing = 18, ColumnDefinitions = { new() { Width = GridLength.Auto }, new(), new() { Width = GridLength.Auto } }, Children = { new StatusSign { Health = thing.Sign }, words, acts } });
    }

    private static Border Box(Thing thing, Thickness padding, double corner, Grid inside)
    {
        var box = new Border { Padding = padding, CornerRadius = new(corner), Background = Paint.Brush("Field"), BorderBrush = Paint.Brush("TileEdge"), BorderThickness = new(1), Child = inside };
        AutomationProperties.SetName(box, thing.Detail.Length > 0 ? $"{thing.Title}. {thing.Detail}" : thing.Title);
        return box;
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>The first page: how things are in one sentence, the fleet as a tree, and a card for each thing that needs somebody. Below them is everything Fleet can do, each with how it stands.</summary>
public sealed partial class OverviewPage : UserControl, IPlace, IDrawn
{
    private const int Most = 3;
    private readonly MainWindow main = MainWindow.Current;
    private readonly OverviewDetails news = new();
    private readonly ServerDetails picked = new();
    private readonly Grid beside = new();
    private readonly Dictionary<string, (string Print, FrameworkElement Card)> cards = [];
    private bool showsAll;

    public OverviewPage()
    {
        InitializeComponent();
        Cards.ChildrenTransitions = [new Microsoft.UI.Xaml.Media.Animation.AddDeleteThemeTransition(), new Microsoft.UI.Xaml.Media.Animation.RepositionThemeTransition()];
        beside.Children.Add(news);
        beside.Children.Add(picked);
    }

    private readonly Dictionary<string, (Button Button, TextBlock State, string Ink)> places = [];
    private string shownPlaces = "";

    public FrameworkElement Details => beside;
    public bool HasDetails => main.Model.Servers.Count > 0 && (main.Model.Marked.Count > 0 || main.Preferences.OverviewMore);
    public void LetGo() { if (main.Model.Marked.Count > 0) main.Model.Mark([]); else TellElse(false); }
    public bool Land() => Tree.Stop?.Focus(FocusState.Programmatic) == true;

    public void Redraw()
    {
        cards.Clear();
        Cards.Children.Clear();
        shownPlaces = "";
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

    private void FeaturesChanged(object? sender, PropertyChangedEventArgs args) { ShowAll(); if (args.PropertyName is "now" or "tunnels" or "schedules") ShowBeside(); }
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
        var isQuiet = ShowCards(problems) && others.Count == 0;
        More.Text = isQuiet ? "Nothing needs you right now" : others.Count > 0 ? Plainly.Fleet(others, []).More : "";
        More.Visibility = More.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        Tree.Show();
        ShowBeside();
        ShowAll();
    }

    private void ShowBeside()
    {
        var isPicked = main.Model.Marked.Count > 0;
        (news.Visibility, picked.Visibility) = isPicked ? (Visibility.Collapsed, Visibility.Visible) : (Visibility.Visible, Visibility.Collapsed);
        if (isPicked) picked.Show(); else if (main.Preferences.OverviewMore) news.Show();
        Else.Visibility = !isPicked && main.Preferences.OverviewMore ? Visibility.Collapsed : Visibility.Visible;
        main.FitDetails();
    }

    // Everything there is

    /// <summary>The same as in the side bar, in columns. Only the words at the end change.</summary>
    private void ShowAll()
    {
        var model = main.Model;
        if (model.Servers.Count == 0) return;
        var now = string.Join(' ', Places.All.Where(p => p.IsOffered(model)).Select(p => p.Id)) + model.Has("tags");
        if (now != shownPlaces)
        {
            shownPlaces = now;
            places.Clear();
            All.Children.Clear();
            Column("Servers", [.. Places.Main.Skip(1).Select(Entry), Entry(new FontIcon { Glyph = "\uE710", FontSize = 13 }, "Add a server", main.AddServer).Button, .. model.Has("tags") ? [Entry(new FontIcon { Glyph = "\uE81E", FontSize = 13 }, "New group", () => main.NewGroup()).Button] : Array.Empty<Button>()]);
            foreach (var section in Places.Sections) if (section.Places.Where(p => p.IsOffered(model)).ToList() is { Count: > 0 } offered) Column(section.Title, [.. offered.Select(Entry)]);
        }
        foreach (var (id, (button, state, ink)) in places.ToList())
        {
            var (words, asks) = Stands(id);
            var wanted = asks ? "InkAmber" : "InkText3";
            if (state.Text == words && ink == wanted) continue;
            (state.Text, state.Foreground) = (words, Paint.Brush(wanted));
            places[id] = (button, state, wanted);
            AutomationProperties.SetName(button, words.Length > 0 ? $"{Places.Of(id)!.Title}, {words}" : Places.Of(id)!.Title);
        }
    }

    private void Column(string title, IReadOnlyList<Button> entries)
    {
        var words = new TextBlock { Text = title, Style = Paint.Style("Label"), Margin = new Thickness(8, 0, 0, 5) };
        AutomationProperties.SetHeadingLevel(words, Microsoft.UI.Xaml.Automation.Peers.AutomationHeadingLevel.Level3);
        var all = new StackPanel { Children = { words } };
        foreach (var entry in entries) all.Children.Add(entry);
        this.All.Children.Add(all);
    }

    private Button Entry(Place place)
    {
        var (button, state) = Entry(MainWindow.Sign(place.Id, place.Glyph, 13), place.Title, () => main.Go(place.Id));
        places[place.Id] = (button, state, "InkText3");
        return button;
    }

    private static (Button Button, TextBlock State) Entry(IconElement sign, string title, Action go)
    {
        sign.Foreground = Paint.Brush("InkText3");
        var small = new Viewbox { Width = 14, Height = 14, HorizontalAlignment = HorizontalAlignment.Left, Child = sign };
        var state = new TextBlock { Style = Paint.Style("Plain"), Foreground = Paint.Brush("InkText3"), VerticalAlignment = VerticalAlignment.Center };
        Microsoft.UI.Xaml.Documents.Typography.SetNumeralAlignment(state, FontNumeralAlignment.Tabular);
        var words = new TextBlock { Text = title, Style = Paint.Style("Plain"), VerticalAlignment = VerticalAlignment.Center };
        Grid.SetColumn(words, 1);
        Grid.SetColumn(state, 2);
        var button = new Button
        {
            Style = Paint.Style("QuietButton"), Height = 29, Padding = new Thickness(8, 0, 12, 0), HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Stretch,
            Content = new Grid { ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = new GridLength(18) }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { small, words, state } },
        };
        AutomationProperties.SetName(button, title);
        button.Click += (_, _) => go();
        return (button, state);
    }

    /// <summary>How it stands there, in a word or two; nothing where there is nothing to say. True when it asks for somebody.</summary>
    private (string Words, bool Asks) Stands(string id)
    {
        var (model, features) = (main.Model, main.Model.Features);
        var glance = features.Glance;
        static (string, bool) Count(int count, string word = "") => (count == 0 ? "" : word.Length == 0 ? $"{count}" : $"{count} {word}", false);
        return id switch
        {
            "servers" => Count(model.Servers.Count),
            "approvals" => (model.Waiting == 0 ? "" : $"{model.Waiting} waiting", model.Waiting > 0),
            "terminal" => Count(main.Terminals?.Count ?? 0, "open"),
            "files" => Count(features.Now.Count(n => n.State == "running" && n.Kind == "transfer"), "copying"),
            "tunnels" => Count(features.OpenTunnels, "open"),
            "health" when glance.Health is { } health => health.Problems > 0 ? ($"{health.Problems} to look at", true) : (health.Ok > 0 ? "Fine" : "", false),
            "updates" => Count(model.Servers.Select(s => UpdateRow.Of(s, model.Jobs.Runs)).Where(r => !r.IsInstalling).Sum(r => r.Count), "ready"),
            "watched" when glance.Drift is { } drift => drift.Changed > 0 ? ($"{drift.Changed} changed", true) : (drift.Servers > 0 ? "As they were" : "", false),
            "backups" => (glance.Backup?.Last is { } last ? Wording.Ago(last, model.Now) : "None yet", false),
            "notices" => Count(features.Notices?.Targets?.Count ?? 0),
            "playbooks" => model.Books.Questions.Count > 0 ? ("Asks you", true) : Count(model.Books.Library.Playbooks.Count() + model.Playbooks.Library.Playbooks.Count()),
            "schedules" => Count(features.Schedules.Schedules?.Count ?? 0),
            "scripts" => Count(features.Scripts.Count),
            "jobs" => Count(features.Running.Count, "active"),
            "templates" => Count(features.Templates.Count),
            "access" => Count(features.Tokens.Count),
            "secrets" => Count(features.Secrets.Count),
            "rules" => Count(features.Rules.Count),
            "keys" => (glance.Keys?.PostQuantum == true ? "Quantum-safe" : "", false),
            _ => ("", false),
        };
    }

    // What needs somebody

    /// <summary>One card for each thing; true when none of them asks for a person.</summary>
    private bool ShowCards(List<Problem> problems)
    {
        var model = main.Model;
        // Requests, updates and questions have a card of their own.
        List<Insight> general = [.. model.Insights.Where(i => i.Server.Length == 0 && i.Kind is not (InsightKind.Approval or InsightKind.Update or InsightKind.Question))];
        List<(string Key, string Print, Func<FrameworkElement> Make)> wanted =
        [
            .. problems.Select(p => (p.Insight.Id + p.Name, $"{Plainly.Sentence(p)}|{p.Insight.Detail}|{p.Why}|{string.Join(',', p.Insight.Steps)}", (Func<FrameworkElement>)(() => Card(p)))),
            .. general.Select(i => (i.Id, $"{i.Title}|{i.Detail}|{string.Join(',', i.Steps)}", (Func<FrameworkElement>)(() => Card(new StatusSign { State = JobState.Approval }, i.Title, i.Detail, Steps(i))))),
        ];
        var isQuiet = wanted.Count == 0;
        if (!showsAll && wanted.Count > Most)
        {
            var rest = wanted.Count - Most;
            wanted.RemoveRange(Most, rest);
            wanted.Add(("rest", $"{rest}", () => Rest(rest)));
        }
        foreach (var run in model.Books.Questions)
            wanted.Add(("asks " + run.Id, run.Heading, () => Card(new StatusSign { Health = Health.Attention }, "A playbook has a question", run.Heading, [("Answer", () => main.OpenRun(run.Id))])));
        if (model.Waiting is > 0 and var waiting)
            wanted.Add(("approvals", $"{waiting}", () => Card(new StatusSign { Health = Health.Attention }, waiting == 1 ? "One request waits for your yes" : $"{Wording.Spelled(waiting)} requests wait for your yes", "Somebody, a script or an AI agent wants to do something", [("Look at them", () => main.Go("approvals"))])));
        isQuiet = isQuiet && model.Waiting + model.Books.Questions.Count == 0;
        List<UpdateRow> rows = [.. model.Servers.Select(s => UpdateRow.Of(s, model.Jobs.Runs)).Where(r => !r.IsInstalling)];
        int updates = rows.Sum(r => r.Count), security = rows.Sum(r => r.Security);
        if (updates > 0)
            wanted.Add(("updates", $"{updates} {security}", () => Card(new StatusSign { Health = Health.Ok }, updates == 1 ? "One update is ready" : $"{updates} updates are ready", security > 0 ? security == updates ? "For security" : $"{security} of them for security" : "", [("Show them", () => main.Go("updates"))])));
        Seat(wanted);
        return isQuiet;
    }

    /// <summary>Each card stays as long as it says the same: what is new comes in, what is solved goes, the others move up.</summary>
    private void Seat(List<(string Key, string Print, Func<FrameworkElement> Make)> wanted)
    {
        foreach (var gone in cards.Keys.Except(wanted.Select(w => w.Key)).ToList())
        {
            Cards.Children.Remove(cards[gone].Card);
            cards.Remove(gone);
        }
        foreach (var (at, (key, print, make)) in wanted.Index())
        {
            if (cards.TryGetValue(key, out var old) && old.Print == print && Cards.Children.IndexOf(old.Card) == at) continue;
            if (old.Card is not null) Cards.Children.Remove(old.Card);
            var card = old.Print == print ? old.Card! : make();
            cards[key] = (print, card);
            Cards.Children.Insert(at, card);
        }
    }

    private Button Rest(int count)
    {
        var more = Pane.Act($"{count} more", null, () => { showsAll = true; Show(); }, "BareButton");
        more.HorizontalAlignment = HorizontalAlignment.Center;
        return more;
    }

    private List<(string, Action)> Steps(Insight insight) => [.. insight.Steps.Select(step => (step.Title, (Action)(() => main.Act(insight, step))))];

    private Border Card(Problem problem)
    {
        List<(string, Action)> steps = problem.Servers.Count == 1 ? Steps(problem.Insight) : [("Reconnect all", () => { foreach (var name in problem.Servers) main.Model.Reconnect(name); }), ("Show them", () => main.Go("servers:problems"))];
        // Its details open with a click on the card, and with the menu for those without a mouse.
        if (problem.Servers is [var one]) steps.AddRange([($"Details of {one}", () => main.Model.Mark([one])), ($"Open {one}", () => main.Open(one))]);
        var card = Card(new StatusSign { Health = problem.IsLost || problem.Insight.Kind == InsightKind.ServiceFailed ? Health.Offline : Health.Attention }, Plainly.Sentence(problem), problem.Servers.Count == 1 ? problem.Insight.Detail : problem.Why, steps);
        if (problem.Servers is [var server]) card.Tapped += (_, args) => { if (!args.Handled) main.Model.Mark([server]); };
        if (Advice.Of(problem.Insight.Kind) is { } advice) AutomationProperties.SetHelpText(card, $"{advice.Means} {advice.Helps}");
        return card;
    }

    /// <summary>A calm box with one thing in it: what it is, why, and the one step that helps most. The others are in its menu.</summary>
    private static Border Card(StatusSign sign, string title, string detail, List<(string Title, Action Do)> steps)
    {
        var words = new StackPanel { VerticalAlignment = VerticalAlignment.Center, Spacing = 1, Children = { new TextBlock { Text = title, Style = Paint.Style("RowName"), FontSize = 14.5, TextWrapping = TextWrapping.Wrap } } };
        if (detail.Length > 0) words.Children.Add(Pane.Rich(new TextBlock { Style = Paint.Style("Reading"), MaxLines = 2, TextTrimming = TextTrimming.CharacterEllipsis }, detail));
        ToolTipService.SetToolTip(words, detail.Length > 0 ? detail : null);
        var acts = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 2, VerticalAlignment = VerticalAlignment.Center };
        // A click on a button is not one on the card.
        acts.Tapped += (_, args) => args.Handled = true;
        if (steps is [var first, .. var others])
        {
            acts.Children.Add(Pane.Act(first.Title, null, first.Do));
            if (others.Count > 0)
            {
                MenuFlyout Others()
                {
                    var menu = new MenuFlyout { Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.BottomEdgeAlignedRight };
                    foreach (var (name, act) in others)
                    {
                        var item = new MenuFlyoutItem { Text = name };
                        item.Click += (_, _) => act();
                        menu.Items.Add(item);
                    }
                    return menu;
                }
                var more = Bars.Opens(new Button { Style = Paint.Style("QuietButton"), Padding = default, Width = 28, Height = 28, HorizontalContentAlignment = HorizontalAlignment.Center, Content = new FontIcon { Glyph = "\uE712", FontSize = 14 } }, Others);
                AutomationProperties.SetName(more, $"More for {title}");
                acts.Children.Add(more);
            }
        }
        Grid.SetColumn(words, 1);
        Grid.SetColumn(acts, 2);
        var card = new Border
        {
            MinHeight = 60, Padding = new Thickness(16, 11, 12, 12), CornerRadius = new CornerRadius(10), Background = Paint.Brush("Field"), BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(1),
            Child = new Grid { ColumnSpacing = 13, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { sign, words, acts } },
        };
        card.PointerEntered += (_, _) => card.Background = Paint.Brush("FieldOver");
        card.PointerExited += (_, _) => card.Background = Paint.Brush("Field");
        AutomationProperties.SetName(card, detail.Length > 0 ? $"{title}. {detail}" : title);
        return card;
    }
}

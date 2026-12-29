// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Documents;
using Microsoft.UI.Xaml.Media;

namespace Fleet.App.Views;

/// <summary>
/// A page of the window: what stands beside its list, and what can be done in the title bar. Pages
/// stay when another one is shown, so that coming back takes no time.
/// </summary>
public interface IPlace
{
    FrameworkElement? Details => null;
    UIElement? Tools => null;
    /// <summary>Whether there is something to tell beside the page now. While nothing is picked it is the page alone.</summary>
    bool HasDetails => Details is not null;
    /// <summary>Whether the page is nothing without its details, because one fills in there what it is about. They cannot be closed then.</summary>
    bool Needs => false;
    /// <summary>Whether something is being filled in there now, which is seen whatever somebody has chosen for details.</summary>
    bool IsMaking => false;
    /// <summary>Lets go of what is picked, or of what was being made.</summary>
    void LetGo() { }
    /// <summary>The page is shown now: for the first time, for something else, or again as it was.</summary>
    void Come(object? what, bool isNew);
    /// <summary>Another page is shown now.</summary>
    void Leave();
    /// <summary>Takes the focus of the keyboard to where one goes on; false when there is no such place.</summary>
    bool Land() => false;
}

/// <summary>What the details beside a list are made of: parts with a name, lines and pairs. The same on every page.</summary>
internal static class Pane
{
    /// <summary>A part with its name; a fine line keeps it from the next.</summary>
    public static Border Part(string? name, params IEnumerable<UIElement?> items) => Explained(name, null, items);

    /// <summary>A part whose name is a word of the trade: what it means is said on its name.</summary>
    public static Border Explained(string? name, string? help, params IEnumerable<UIElement?> items)
    {
        var inside = new StackPanel();
        if (name is not null)
        {
            var title = new TextBlock { Text = name, Style = Paint.Style("Label"), Margin = new Thickness(0, 0, 0, 5), HorizontalAlignment = HorizontalAlignment.Left };
            ToolTipService.SetToolTip(title, help);
            if (help is not null) AutomationProperties.SetHelpText(title, help);
            inside.Children.Add(title);
        }
        foreach (var item in items) if (item is not null) inside.Children.Add(item);
        return new Border { BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, 0, 0, 1), Padding = new Thickness(0, 0, 0, 14), Margin = new Thickness(0, 0, 0, 14), Child = inside };
    }

    /// <summary>The first line of details, which leaves room for the cross that closes them.</summary>
    public static TextBlock Title(string text) => new() { Text = text, Style = Paint.Style("Sentence"), FontSize = 15, TextWrapping = TextWrapping.Wrap, Margin = new Thickness(0, 0, 26, 0) };
    public static TextBlock Words(string text, string ink = "InkText2") => Rich(new TextBlock { Style = Paint.Style("Reading"), Foreground = Paint.Brush(ink), IsTextSelectionEnabled = true }, text);

    /// <summary>Something to fill in, with its name and, if one needs it, a word of help.</summary>
    public static StackPanel Field(string title, FrameworkElement field, string help = "", double above = 0)
    {
        var all = new StackPanel { Margin = new Thickness(0, above, 0, 0), Children = { new TextBlock { Text = title, Style = Paint.Style("Label"), Margin = new Thickness(0, 0, 0, 5) }, field } };
        if (help.Length > 0) all.Children.Add(new TextBlock { Text = help, Style = Paint.Style("Quiet"), Margin = new Thickness(0, 5, 0, 0), TextWrapping = TextWrapping.Wrap, TextTrimming = TextTrimming.None });
        return all;
    }

    /// <summary>Buttons next to each other, on the next line when there is no room.</summary>
    public static FlowPanel Acts(params IReadOnlyList<FrameworkElement?> buttons)
    {
        var all = new FlowPanel { Gap = 6, Margin = new Thickness(0, 12, 0, 0) };
        foreach (var button in buttons) if (button is not null) all.Children.Add(button);
        return all;
    }

    public static TextBlock Code(string text, string ink = "InkText") => new() { Text = text, Style = Paint.Style("Code"), Foreground = Paint.Brush(ink), TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true };

    /// <summary>What a problem means, and what helps with the buttons that do.</summary>
    public static IEnumerable<UIElement?> Advised(MainWindow main, InsightKind? kind, Insight? insight, params string[] without)
    {
        var advice = kind is { } known ? Advice.Of(known) : null;
        if (advice is not null || insight is { Detail.Length: > 0 }) yield return Part("What this means", insight is { Detail.Length: > 0 } ? Words(insight.Detail, "InkText") : null, advice is null ? null : Words(advice.Means));
        var steps = insight is null ? null : Steps(main, insight, without);
        if (advice is null && steps is not { Children.Count: > 0 }) yield break;
        if (steps is not null) steps.Margin = new Thickness(0, 10, 0, 0);
        yield return Part("What helps", advice is null ? null : Words(advice.Helps), steps is { Children.Count: > 0 } ? steps : null);
    }

    /// <summary>Something that happened, whole, also when it takes a second line.</summary>
    public static Button Event(string text, string more, string end, StatusSign? sign, Action go, string whole = "")
    {
        var words = new TextBlock { Style = Paint.Style("Plain"), TextWrapping = TextWrapping.Wrap, MaxLines = 3, TextTrimming = TextTrimming.CharacterEllipsis };
        words.Inlines.Add(new Run { Text = text });
        if (more.Length > 0) words.Inlines.Add(new Run { Text = "  " + more, Foreground = Paint.Brush("InkText2") });
        var last = new TextBlock { Text = end, Style = Paint.Style("Plain"), Foreground = Paint.Brush("InkText3") };
        Typography.SetNumeralAlignment(last, FontNumeralAlignment.Tabular);
        if (sign is not null) (sign.VerticalAlignment, sign.Margin) = (VerticalAlignment.Top, new Thickness(0, 5, 9, 0));
        var line = new Grid { ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } } };
        Grid.SetColumn(words, 1);
        Grid.SetColumn(last, 2);
        last.Margin = new Thickness(10, 0, 0, 0);
        if (sign is not null) line.Children.Add(sign);
        line.Children.Add(words);
        line.Children.Add(last);
        var button = new Button { Content = line, Style = Paint.Style("QuietButton"), Padding = new Thickness(8, 3, 8, 4), Margin = new Thickness(-8, 0, -8, 0), HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Stretch };
        AutomationProperties.SetName(button, string.Join(", ", new[] { text, more, end }.Where(t => t.Length > 0)));
        if (whole.Length > 0 && !more.EndsWith(whole, StringComparison.Ordinal)) ToolTipService.SetToolTip(button, whole);
        button.Click += (_, _) => go();
        return button;
    }

    /// <summary>What, something quieter beside it, and at the end a time or a number. With something to do it is a way there.</summary>
    public static FrameworkElement Line(string text, string more = "", string end = "", FrameworkElement? sign = null, bool code = false, string ink = "InkText", string endInk = "InkText3", Action? go = null)
    {
        var words = new TextBlock { Style = Paint.Style("Plain"), VerticalAlignment = VerticalAlignment.Center };
        words.Inlines.Add(new Run { Text = text, Foreground = Paint.Brush(ink) });
        if (code) words.Inlines[0].FontFamily = (FontFamily)Application.Current.Resources["Mono"];
        if (code) (words.Inlines[0].FontSize, words.Inlines[0].FontWeight) = (12.5, Microsoft.UI.Text.FontWeights.SemiLight);
        if (more.Length > 0) words.Inlines.Add(new Run { Text = "  " + more, Foreground = Paint.Brush("InkText2") });
        var last = new TextBlock { Text = end, Style = Paint.Style("Plain"), Foreground = Paint.Brush(endInk), VerticalAlignment = VerticalAlignment.Center };
        Typography.SetNumeralAlignment(last, FontNumeralAlignment.Tabular);
        var line = new Grid { Height = 27, ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } } };
        Grid.SetColumn(words, sign is null ? 0 : 1);
        Grid.SetColumnSpan(words, sign is null ? 2 : 1);
        Grid.SetColumn(last, 2);
        if (sign is not null) line.Children.Add(sign);
        line.Children.Add(words);
        line.Children.Add(last);
        ToolTipService.SetToolTip(words, $"{text} {more}".Trim());
        if (go is null) return line;
        var button = new Button { Content = line, Style = Paint.Style("QuietButton"), Padding = new Thickness(8, 0, 8, 0), Margin = new Thickness(-8, 0, -8, 0), HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Stretch };
        AutomationProperties.SetName(button, string.Join(", ", new[] { text, more, end }.Where(t => t.Length > 0)));
        button.Click += (_, _) => go();
        return button;
    }

    /// <summary>Names and values below each other. What one could type is in the font of code and can be copied.</summary>
    public static Grid Pairs(params IEnumerable<(string Name, string Value, bool IsCode)> pairs)
    {
        var grid = new Grid { ColumnSpacing = 10, RowSpacing = 6, ColumnDefinitions = { new ColumnDefinition { Width = new GridLength(82) }, new ColumnDefinition() } };
        foreach (var (name, value, isCode) in pairs)
        {
            if (value.Length == 0) continue;
            var row = grid.RowDefinitions.Count;
            grid.RowDefinitions.Add(new RowDefinition { Height = GridLength.Auto });
            var label = new TextBlock { Text = name, Style = Paint.Style("Plain"), Foreground = Paint.Brush("InkText3") };
            ToolTipService.SetToolTip(label, Glossary.Explain(name));
            var words = new TextBlock { Text = value, Style = Paint.Style("Plain"), TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true };
            if (isCode) (words.FontFamily, words.FontSize, words.FontWeight, words.Foreground, words.VerticalAlignment) = ((FontFamily)Application.Current.Resources["Mono"], 12.5, Microsoft.UI.Text.FontWeights.SemiLight, Paint.Brush("InkText2"), VerticalAlignment.Center);
            Grid.SetRow(label, row);
            Grid.SetRow(words, row);
            Grid.SetColumn(words, 1);
            grid.Children.Add(label);
            grid.Children.Add(words);
        }
        return grid;
    }

    /// <summary>A button with a sign and a word.</summary>
    public static Button Act(string title, string? glyph, Action action, string style = "SoftButton")
    {
        var words = new TextBlock { Text = title };
        var button = new Button { Style = Paint.Style(style), Content = glyph is null ? words : new StackPanel { Orientation = Orientation.Horizontal, Spacing = 6, Children = { new FontIcon { Glyph = glyph, FontSize = 14 }, words } } };
        AutomationProperties.SetName(button, title);
        button.Click += (_, _) => action();
        return button;
    }

    /// <summary>Two buttons for a problem: the one that helps, and a quieter one.</summary>
    public static StackPanel Steps(MainWindow main, Insight insight, params string[] without)
    {
        var line = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 6 };
        foreach (var (i, step) in insight.Steps.Where(s => !without.Contains(s.Id)).Take(2).Index()) line.Children.Add(Act(step.Title, null, () => main.Act(insight, step), i == 0 ? "SoftButton" : "BareButton"));
        return line;
    }

    /// <summary>Paths stand out in the font of code.</summary>
    public static TextBlock Rich(TextBlock block, string text)
    {
        block.Inlines.Clear();
        foreach (var (i, word) in text.Split(' ').Index())
        {
            var run = new Run { Text = i == 0 ? word : " " + word };
            if (word.Length > 2 && (word[0] == '/' || word.Contains(@":\", StringComparison.Ordinal))) (run.FontFamily, run.FontSize, run.FontWeight) = ((FontFamily)Application.Current.Resources["Mono"], 12.5, Microsoft.UI.Text.FontWeights.SemiLight);
            block.Inlines.Add(run);
        }
        return block;
    }
}

/// <summary>Details that are made anew only when they say something else, so that nobody loses the focus over a new reading.</summary>
public abstract partial class DetailsPane : UserControl, IDrawn
{
    protected MainWindow Main { get; } = MainWindow.Current;
    private readonly StackPanel stack = new();
    private string shown = "-", about = "";

    protected DetailsPane()
    {
        Content = stack;
        IsTabStop = false;
    }

    /// <summary>Says what is known now.</summary>
    public abstract void Show();
    public void Redraw() { shown = "-"; Show(); }

    /// <summary>What says which thing the details are about; only another thing fades in, a new reading is simply there.</summary>
    protected void Fill(string subject, string what, Func<IEnumerable<UIElement?>> make)
    {
        if (what == shown) return;
        shown = what;
        if (subject != about && IsLoaded) Motion.Refresh(stack);
        about = subject;
        stack.Children.Clear();
        foreach (var part in make()) if (part is not null) stack.Children.Add(part);
        if (stack.Children.OfType<Border>().LastOrDefault() is { } last && ReferenceEquals(stack.Children[^1], last)) last.BorderThickness = default;
        Main.FitDetails();
    }
}

/// <summary>Details whose page says what is in them.</summary>
public sealed partial class FreePane(Action show) : DetailsPane
{
    public override void Show() => show();
    public void Say(string subject, string print, Func<IEnumerable<UIElement?>> make) => Fill(subject, print, make);
}

/// <summary>Beside the first page: what happened since somebody last looked, and what goes on.</summary>
public sealed partial class OverviewDetails : DetailsPane
{
    public override void Show()
    {
        var model = Main.Model;
        var (news, before) = News.Since(model.Past, model.Looked);
        List<JobRun> active = [.. model.Jobs.Active];
        // What else goes on; Fleet's own tasks are told by themselves, with more to say.
        List<Feature.Now> others = [.. model.Features.Now.Where(n => n.State == "running" && n.Kind is "job" or "transfer" or "playbook" or "install")];
        var next = (model.Features.Schedules.Schedules ?? []).Where(s => s.Next is { Count: > 0 }).OrderBy(s => s.Next![0]).Take(4).ToList();
        var open = model.Features.Tunnels.Where(t => t.IsOpen).ToList();
        string For(DateTimeOffset? since) => since is { } at ? Wording.Span(model.Now - at) : "";
        var what = $"{model.Looked} {string.Join('|', news.Concat(before))} {string.Join('|', active.Select(r => $"{r.Id}{r.Results.Count(x => x.IsOver)}"))} {string.Join('|', others.Select(o => $"{o.Id}{o.Progress}{For(o.Started)}"))} {string.Join('|', next.Select(n => $"{n.Id}{n.Next![0]}"))} {string.Join('|', open.Select(t => $"{t.Id}{t.LocalPort}{For(t.Since)}"))}";
        Fill("news", what, () =>
        [
            Pane.Part(null,
            [
                new TextBlock { Text = $"Since you last looked, {Wording.Moment(model.Looked, model.Now)}", Style = Paint.Style("Label"), Foreground = Paint.Brush("InkText"), Margin = new Thickness(0, 0, 0, 5) },
                .. news.Count == 0 ? [Pane.Words("Nothing happened")] : news.Select(n => (UIElement?)Line(n)),
                before.Count > 0 ? new TextBlock { Text = "Before", Style = Paint.Style("Label"), Margin = new Thickness(0, 12, 0, 5) } : null,
                .. before.Select(Line),
            ]),
            active.Count + others.Count == 0 ? null : Pane.Part("Running", [.. active.Select(run => (UIElement?)Pane.Line(run.Words, run.Total == 1 ? run.Results.FirstOrDefault()?.Server ?? "" : $"{run.Total} servers", run.Total > 1 ? run.Progress.Percent() : Wording.Span(model.Now - run.StartedAt), go: Main.ShowJobs)),
                .. others.Select(o => Pane.Line(o.Title, o.Kind == "transfer" && !string.IsNullOrEmpty(o.Detail) ? o.Detail : o.Servers is { Count: > 1 } some ? $"{some.Count} servers" : o.Server ?? "", o.Progress is { } share ? share.Percent() : For(o.Started), go: () => Main.Go(o.Kind switch { "job" => "jobs", "transfer" => "files", "playbook" => "playbooks", _ => "servers" })))]),
            next.Count == 0 ? null : Pane.Part("Next", next.Select(s => Pane.Line(s.Name, s.Server, Timing.When(s.Next![0], model.Now) is var at && at.StartsWith("Today ", StringComparison.Ordinal) ? at[6..] : at, go: () => Main.Go("schedules")))),
            open.Count == 0 ? null : Pane.Part("Tunnels", open.Take(4).Select(t => Pane.Line($":{t.LocalPort}", $"{t.Server}:{t.Port}", For(t.Since), code: true, go: () => Main.Go("tunnels")))),
        ]);
    }

    private Button Line(News item) => Pane.Event(item.Text, item.Where, Wording.Moment(item.At, Main.Model.Now), item.IsTrouble ? new StatusSign { Health = item.IsBad ? Health.Offline : Health.Attention } : null, () => { if (item.Servers is [var one] && Main.Model.Server(one) is not null) Main.Open(one); else Main.Go("activity"); }, item.Whole);
}

/// <summary>Beside a list of servers: the one that was picked, or what can be done with several.</summary>
public sealed partial class ServerDetails : DetailsPane
{
    private readonly bool isBesideMain;
    /// <summary>Only one button in view stands out, and beside the servers it is that for a new one.</summary>
    private string Strong => isBesideMain ? "SoftButton" : Main.PrimaryStyle;

    public ServerDetails(bool isBesideMain = false)
    {
        this.isBesideMain = isBesideMain;
        Loaded += (_, _) => { Main.Model.Facts.Read += Read; Main.Model.Jobs.PropertyChanged += Changed; };
        Unloaded += (_, _) => { Main.Model.Facts.Read -= Read; Main.Model.Jobs.PropertyChanged -= Changed; };
    }

    private void Read(string server) { if (Main.Model.Marked is { Count: 1 } one && one.Contains(server)) Show(); }
    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) => Show();

    public override void Show()
    {
        var model = Main.Model;
        List<Server> servers = [.. model.Marked.Select(model.Server).OfType<Server>()];
        switch (servers)
        {
            case []: Fill("", "none", () => []); break;
            case [var one]: model.Facts.Look(one.Name); One(one); break;
            default: Several(servers); break;
        }
    }

    private void One(Server server)
    {
        var (model, name) = (Main.Model, server.Name);
        var (insight, day) = (model.Insight(name), model.Day(name));
        var row = UpdateRow.Of(server, model.Jobs.Runs);
        var lost = server.Health == Health.Offline;
        var problem = model.Trouble(server);
        var what = $"{name} {problem} {server.Health} {server.Cpu.Percent()} {server.Memory.Percent()} {server.Disk.Percent()} {server.Doing} {insight?.Id} {insight?.Title} {row.Count} {row.Newest?.StateName} {model.Jobs.Offers.Count} {day?.Load.Count} {model.Limits} {server.Group} {model.Has("connection")}";
        Fill(name, what, () =>
        [
            Head(server, lost),
            .. problem is null ? [] : Pane.Advised(Main, insight?.Kind ?? (lost ? InsightKind.Offline : null), insight, "reconnect"),
            lost ? null : Pane.Part("Load, 24 hours", Load("CPU", server.Cpu, model.Limits.Cpu, day?.Load), Load("Memory", server.Memory, model.Limits.Memory, day?.Memory), Load("Disk", server.Disk, model.Limits.Disk, day?.Disk)),
        ]);
    }

    private StackPanel Head(Server server, bool lost)
    {
        var (model, name) = (Main.Model, server.Name);
        var more = new Button { Style = Paint.Style("QuietButton"), Padding = default, Width = 28, Height = 28, HorizontalContentAlignment = HorizontalAlignment.Center, Content = new FontIcon { Glyph = "\uE712", FontSize = 14 }, HorizontalAlignment = HorizontalAlignment.Right };
        AutomationProperties.SetName(more, $"More for {name}");
        more.Click += (_, _) => ServerMenu.For(Main, [name]).ShowAt(more);
        var title = Pane.Title(name);
        title.VerticalAlignment = VerticalAlignment.Center;
        // The name, what else can be done, and at the end the room for the cross.
        var top = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 4, Children = { title, more } };
        (title.TextWrapping, title.TextTrimming, title.MaxWidth, title.Margin) = (TextWrapping.NoWrap, TextTrimming.CharacterEllipsis, 200, default);
        var problem = model.Trouble(server);
        var acts = new Grid { ColumnSpacing = 6, Margin = new Thickness(0, 12, 0, 16) };
        void Add(string words, string glyph, Action action)
        {
            var button = Pane.Act(words, glyph, action);
            button.HorizontalAlignment = HorizontalAlignment.Stretch;
            button.Padding = new Thickness(4, 3, 4, 5);
            Grid.SetColumn(button, acts.ColumnDefinitions.Count);
            acts.ColumnDefinitions.Add(new ColumnDefinition());
            acts.Children.Add(button);
        }
        if (lost) Add("Reconnect", "\uE72C", () => model.Reconnect(name));
        Add("Open", "\uE8A7", () => Main.Open(name));
        if (!lost && model.HasTerminal(name)) Add("Shell", "\uE756", () => Main.OpenTerminal(name));
        if (!lost) Add("Files", "\uE8B7", () => Main.Open(name, Part.Files));
        // One of them stands out.
        ((Button)acts.Children[0]).Style = Paint.Style(Strong);
        var all = new StackPanel { Children = { top, new TextBlock { Text = $"{server.Doing}{(server.Doing.Length > 0 ? ", " : "")}{server.Group}", Style = Paint.Style("Quiet") } } };
        if (problem is not null) all.Children.Add(new TextBlock { Text = problem, Style = Paint.Style("Reading"), Foreground = Paint.Brush(lost ? "InkRed" : "InkAmber"), Margin = new Thickness(0, 6, 0, 0) });
        all.Children.Add(acts);
        if (!model.Has("connection")) return all;
        var set = Pane.Act(ServerMenu.Configuration, ServerMenu.Gear, () => Main.Configure(name));
        ToolTipService.SetToolTip(set, ServerMenu.ConfigurationAbout);
        (set.HorizontalAlignment, set.Margin, acts.Margin) = (HorizontalAlignment.Stretch, new Thickness(0, 0, 0, 16), new Thickness(0, 12, 0, 6));
        all.Children.Add(set);
        return all;
    }

    private static Grid Load(string name, double? value, Limit limit, IReadOnlyList<double?>? series)
    {
        var reading = Reading.Of(value, limit, series);
        var ink = reading.Ink("InkText2");
        var line = new FineLine { Series = series, Ink = ink, Filled = true, Height = 18, VerticalAlignment = VerticalAlignment.Center };
        var number = new TextBlock { Text = value.Percent(), Style = Paint.Style("Plain"), Foreground = Paint.Brush(reading.Ink("InkText")), HorizontalTextAlignment = TextAlignment.Right, VerticalAlignment = VerticalAlignment.Center };
        Typography.SetNumeralAlignment(number, FontNumeralAlignment.Tabular);
        Grid.SetColumn(line, 1);
        Grid.SetColumn(number, 2);
        var row = new Grid { Height = 27, ColumnSpacing = 8, ColumnDefinitions = { new ColumnDefinition { Width = new GridLength(62) }, new ColumnDefinition(), new ColumnDefinition { Width = new GridLength(48) } }, Children = { new TextBlock { Text = name, Style = Paint.Style("Plain"), Foreground = Paint.Brush("InkText2"), VerticalAlignment = VerticalAlignment.Center }, line, number } };
        ToolTipService.SetToolTip(row, $"{name} {reading.Words}");
        AutomationProperties.SetName(row, $"{name} {reading.Words}");
        return row;
    }

    /// <summary>What a server is: the same beside a list and on its page.</summary>
    internal static List<(string, string, bool)> About(Server server, ServerFacts? facts, UpdateRow row)
    {
        var known = facts?.Detail;
        return
        [
            ("System", server.Platform, false), ("Address", known?.Server.Address ?? "", true), ("Uptime", server.Health == Health.Offline ? "" : server.Uptime, false), ("Agent", known?.Server.AgentVersion?.TrimStart('v') ?? "", true),
            ("Open ports", string.Join(' ', known?.Record.OpenPorts.Distinct().Order() ?? Enumerable.Empty<int>()), true),
            ("Updates", row.Newest is null ? "" : row.Count == 0 ? "Up to date" : row.Security > 0 ? $"{row.Count}, {row.Security} for security" : $"{row.Count}", false),
        ];
    }

    private void Several(List<Server> servers)
    {
        var (model, jobs) = (Main.Model, Main.Model.Jobs);
        List<string> names = [.. servers.Select(s => s.Name)];
        Fill("several", $"{string.Join(',', names)} {jobs.Offers.Count}", () =>
        {
            var acts = new FlowPanel { Gap = 6, Margin = new Thickness(0, 12, 0, 16) };
            // With two of them this is what one most likely wants.
            if (names is [var first, var second]) acts.Children.Add(Pane.Act("Show both side by side", "\uF57C", () => Main.OpenBoth(first, second), Strong));
            if (jobs.Can("install-updates", names)) acts.Children.Add(Pane.Act("Install updates", null, () => jobs.Ask("install-updates", names)));
            if (jobs.Can("service", names)) acts.Children.Add(Pane.Act("Restart a service", null, () => jobs.Ask("service", names, ("action", "restart"))));
            if (jobs.Offer("compare") is not null) acts.Children.Add(Pane.Act("Compare", null, () => Main.Go("compare")));
            acts.Children.Add(Pane.Act("Run a command", null, () => { model.Runner.Aim(names); Main.Go("run"); }));
            if (jobs.Can("restart", names)) acts.Children.Add(Pane.Act($"Restart {names.Count} servers", null, () => jobs.Ask("restart", names)));
            return
            [
                Pane.Title($"{servers.Count} servers"), acts,
                Pane.Part("Picked", [.. servers.Take(12).Select(s => Pane.Line(s.Name, s.Doing, s.Cpu.Percent(), new StatusSign { Health = s.Health })), servers.Count > 12 ? Pane.Words($"and {servers.Count - 12} more", "InkText3") : null]),
            ];
        });
    }
}

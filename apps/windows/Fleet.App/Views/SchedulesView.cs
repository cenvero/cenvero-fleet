// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>Everything that is done again and again: playbooks, what servers do at set times, and what goes on by itself.</summary>
public sealed partial class AutomationPage : TabsPage
{
    private static AppModel Model => MainWindow.Current.Model;

    public AutomationPage() : base("Automation",
    [
        new("playbooks", "Playbooks", () => true, () => Model.Books.Library.Playbooks.Count() + Model.Playbooks.Library.Playbooks.Count(), () => new PlaybooksPage()),
        new("schedules", "Schedules", () => Model.Has("schedules"), () => Model.Features.Schedules.Schedules?.Count ?? 0, () => new SchedulesView()),
        new("jobs", "Background jobs", () => Model.Has("jobs"), () => Model.Features.Running.Count, () => new BackgroundJobsView()),
        new("scripts", "Scripts", () => Model.Has("scripts"), () => Model.Features.Scripts.Count, () => new ScriptsView()),
        new("templates", "Templates", () => Model.Has("templates"), () => Model.Features.Templates.Count, () => new TemplatesView()),
    ]) { }
}

/// <summary>What servers do at set times, also while this PC is off.</summary>
public sealed partial class SchedulesView : FeaturePart
{
    private readonly StackPanel above = new();
    private string shown = "", formOf = "";
    private ScheduleForm? form;

    public SchedulesView() : base("Schedules", new(
        new("name", "Name", 150, 0.7, sorts: false), new("server", "Server", 90, 0.5, sorts: false), new("when", "When", 150, 1, sorts: false),
        new("cron", "", 100, leaves: 3, sorts: false), new("next", "Next", 84, right: true, leaves: 1, sorts: false), new("last", "Last run", 104, right: true, leaves: 2, sorts: false)), "schedules", "jobs")
    {
        Sheet.Above = above;
        Sheet.Empty = Bars.Beginning("No schedules", "Schedule work on a server, so that it runs even when this PC is off");
    }

    public override string? New => "New schedule";
    protected override string? First => (All.FirstOrDefault(s => s.Managed && (!Model.IsDemo || s.Server == "db-01")) ?? All.FirstOrDefault())?.Id;
    private IReadOnlyList<Feature.Schedule> All => Features.Schedules.Schedules ?? [];

    public override void Make() => Fill(new ScheduleForm(null, () => Close()));

    protected override void Show()
    {
        // Servers that could not be asked: what is shown of them is old or nothing.
        List<Feature.Asked> silent = [.. (Features.Schedules.Servers ?? []).Where(s => !string.IsNullOrEmpty(s.Error))];
        var now = $"{Features.Schedules.Refreshing && All.Count == 0} {string.Join('|', silent.Select(s => s.Server + s.Error))}";
        if (now != shown)
        {
            shown = now;
            above.Children.Clear();
            if (Features.Schedules.Refreshing && All.Count == 0) above.Children.Add(new Note("Asking the servers") { Margin = new Thickness(20, 10, 20, 8) });
            foreach (var same in silent.GroupBy(s => s.Error))
            {
                var words = new Note($"{Problem.Names([.. same.Select(s => s.Server)])}: {same.Key}");
                Grid.SetColumn(words, 1);
                above.Children.Add(new Grid { Margin = new Thickness(20, 8, 20, 6), ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { new StatusSign { Health = Health.Pending }, words } });
            }
        }
        Sheet.Show([.. All.Select(Row)]);
    }

    /// <summary>Minutes do not matter when it takes hours.</summary>
    private static string Brief(TimeSpan time) => time.TotalHours is >= 1 and < 48 ? $"{(int)time.TotalHours} h" : Wording.Span(time);

    private SheetRow Row(Feature.Schedule item)
    {
        var last = Features.Runs(item).FirstOrDefault();
        var when = item.Error ?? (string.IsNullOrEmpty(item.Words) ? Timing.Read(item.Times).Words : item.Words);
        var next = item.Next is [var first, ..] ? "in " + Brief(first - Model.Now) : "–";
        var bad = item.Error is not null || last?.Failed == true;
        return new(item.Id, $"{when} {next} {last?.Id} {last?.Outcome} {item.Times} {bad}", $"{item.Name} on {item.Server}, {when}, next {next}{(last is null ? "" : $", last run {last.Outcome}")}", () =>
        [
            Cell.Named(new StatusSign { Health = bad ? Health.Offline : Health.Ok }, item.Name), Cell.Text(item.Server), Cell.Text(when, item.Error is null ? "InkText" : "InkRed"),
            Cell.Text(item.Times == when ? "" : item.Times, "InkText3", code: true), Cell.Text(next, "InkText", right: true), Cell.Text(last?.Outcome ?? "–", last?.Failed == true ? "InkRed" : "InkText3", right: true),
        ]);
    }

    protected override (string, string, Func<IEnumerable<UIElement?>>) About(string? picked)
    {
        if (All.FirstOrDefault(s => s.Id == picked) is not { } item) return ("", "none", () => []);
        var runs = Features.Runs(item);
        // The form is only another one when the schedule is: nobody shall lose what they have typed over a new run.
        var now = $"{item.Id} {item.Times} {item.Command} {item.Error} {item.Managed} {string.Join(',', item.Next ?? [])}";
        if (form is null || now != formOf) (form, formOf) = (new(item, () => { }) { Margin = new Thickness(0, 0, 0, 18) }, now);
        var shows = form;
        return (item.Id, $"{now} {string.Join(',', runs.Take(5).Select(r => $"{r.Id}{r.Outcome}"))}", () =>
        [
            shows,
            Pane.Part("Last runs", runs.Count == 0 ? [Pane.Words("No runs recorded", "InkText3")] : runs.Take(5).Select(r => Pane.Line(At(r.Started, item), r.Finished is { } end ? Wording.Span(end - r.Started) : "", r.IsOver ? r.Failed ? r.Words : r.Status == "done" ? "OK" : r.Words : "Runs now", endInk: r.Failed ? "InkRed" : "InkText3"))),
        ]);
    }

    /// <summary>A time by the clock of the server, if that is known.</summary>
    private string At(DateTimeOffset at, Feature.Schedule item) => Timing.When(item.Next is [var next, ..] ? at.ToOffset(next.Offset) : at.ToLocalTime(), Model.Now);
}

/// <summary>A schedule to fill in: when, and which command. One that Fleet did not make can only be looked at and run.</summary>
internal sealed partial class ScheduleForm : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly Feature.Schedule? item;
    private readonly Action close;
    private readonly StackPanel when = new() { Spacing = 8 };
    private readonly Note preview = new(above: 6), wrong = new(ink: "InkRed", above: 6), several = new("Write it in one line, or put it into a script on the server", "InkAmber", above: 6);
    private readonly TextBox command;
    private readonly Sending status = new();
    private readonly Button? save;
    private Timing timing;
    private string name = "", explained = "";
    private IReadOnlyList<string> servers = [];
    private int asking;

    public ScheduleForm(Feature.Schedule? item, Action close)
    {
        (this.item, this.close, timing) = (item, close, Timing.Read(item?.Times));
        if (item is not null) (name, servers) = (item.Name, [item.Server]);
        command = Fields.Text(item?.Command ?? "", _ => Check(), "Command", "/usr/local/bin/backup", isCode: true, isLong: true);
        var all = new StackPanel();
        Content = all;
        var canChange = item is null or { Managed: true };
        if (item is null)
        {
            var picker = new ServerPicker();
            picker.Chosen += chosen => { servers = chosen; Check(); };
            all.Children.Add(Pane.Title("New schedule"));
            all.Children.Add(Pane.Field("Name", Fields.Text("", text => { name = text.Trim(); Check(); }, "Name", "backup"), above: 12));
            all.Children.Add(Pane.Field("Servers", picker, above: 14));
        }
        else
        {
            all.Children.Add(Pane.Title(item.Name));
            all.Children.Add(Inputs.About($"{item.Server} runs it, also when this PC is off"));
            if (item.Error is { } error) all.Children.Add(new Note(error, "InkRed"));
        }
        var frequency = Fields.List([.. Timing.Kinds.Select(k => new OfferChoice { Id = k.Id, Title = k.Title })], timing.Every, id => { timing = timing with { Every = id, Custom = id == "custom" ? timing.Expression : timing.Custom }; ShowWhen(); Check(); }, "How often");
        // Everything that is only for looking at stays readable.
        all.Children.Add(Pane.Field(item?.Zone is { Length: > 0 } zone ? $"When · {zone}" : "When", new StackPanel { Children = { frequency, when, preview, wrong } }, above: 14));
        all.Children.Add(Pane.Field("Command", new StackPanel { Children = { command, several } }, above: 14));
        (frequency.IsEnabled, command.IsReadOnly) = (canChange, !canChange);
        if (item?.Next is { Count: > 0 } next) all.Children.Add(Pane.Field("Next runs", Inputs.About(string.Join(", ", next.Select(n => Timing.When(n, main.Model.Now)))), above: 14));
        if (!canChange) all.Children.Add(new Note("Somebody has made this one by hand, so Fleet does not change it", above: 14));
        if (canChange) save = Pane.Act("Save", null, Save, main.PrimaryStyle);
        all.Children.Add(Pane.Acts(save, item is null ? null : Pane.Act("Run now", null, Run), item is null || !canChange ? null : Pane.Act("Remove", null, Remove, "BareButton"), item is null ? Pane.Act("Cancel", null, close, "BareButton") : null));
        all.Children.Add(status);
        ShowWhen();
        foreach (var field in when.Children.OfType<Control>()) field.IsEnabled = canChange;
        Check();
    }

    private static ComboBox Digits(string title, int from, int count, int now, Action<int> set)
    {
        var list = Fields.List([.. Enumerable.Range(from, count).Select(n => new OfferChoice { Id = $"{n}", Title = $"{n:00}" })], $"{now}", id => set(int.Parse(id, System.Globalization.CultureInfo.InvariantCulture)), title);
        list.MinWidth = 70;
        return list;
    }

    /// <summary>What there is to say for the chosen way: a time, a day, or all of it as cron has it.</summary>
    private void ShowWhen()
    {
        when.Children.Clear();
        void Set(Timing now) { timing = now; Check(); }
        if (timing.Every == "custom")
        {
            when.Children.Add(Fields.Text(timing.Custom, text => Set(timing with { Custom = text }), "Minute, hour, day, month and weekday", "Minute  hour  day  month  weekday", isCode: true));
            when.Margin = new Thickness(0, 8, 0, 0);
            return;
        }
        if (timing.Every == "weekly") when.Children.Add(Fields.List([.. Enumerable.Range(0, 7).Select(d => new OfferChoice { Id = $"{d}", Title = Timing.DayName(d) })], $"{timing.Weekday}", id => Set(timing with { Weekday = id[0] - '0' }), "Day"));
        if (timing.Every == "monthly") when.Children.Add(Pane.Field("Day of the month", Fields.Number(timing.Day, day => Set(timing with { Day = day ?? 1 }), "Day of the month", 1, 31), "Months without this day are skipped"));
        var clock = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 6 };
        if (timing.Every != "hourly")
        {
            clock.Children.Add(Digits("Hour", 0, 24, timing.Hour, hour => Set(timing with { Hour = hour })));
            clock.Children.Add(new TextBlock { Text = ":", Style = Paint.Style("Plain"), VerticalAlignment = VerticalAlignment.Center });
        }
        clock.Children.Add(Digits("Minute", 0, 60, timing.Minute, minute => Set(timing with { Minute = minute })));
        when.Children.Add(clock);
        when.Margin = new Thickness(0, 8, 0, 0);
    }

    private string Command => command.Text.Trim();

    private void Check()
    {
        status.Forget();
        several.Visibility = Command.AsSpan().ContainsAny('\r', '\n') ? Visibility.Visible : Visibility.Collapsed;
        Explain();
        if (save is not null) save.IsEnabled = name.Length > 0 && servers.Count > 0 && Command.Length > 0 && several.Visibility == Visibility.Collapsed && timing.Expression.Length > 0 && (timing.Every != "custom" || explained == timing.Expression);
    }

    /// <summary>Has the daemon say what somebody has written in the words of cron.</summary>
    private async void Explain()
    {
        var mine = ++asking;
        if (timing.Every != "custom") { (preview.Text, wrong.Text) = ("", ""); return; }
        if (explained == timing.Expression) return;
        (preview.Text, wrong.Text) = ("", "");
        if (timing.Expression.Length == 0) return;
        await Task.Delay(280); // somebody is typing
        if (mine != asking) return;
        var expression = timing.Expression;
        try
        {
            if (main.Model.Client is not { } client) { wrong.Text = "Connect to Fleet to check this schedule"; return; }
            var said = await client.PreviewSchedule(expression);
            if (mine != asking) return;
            explained = expression;
            // Not every schedule fits into a short sentence.
            preview.Text = !string.IsNullOrEmpty(said.Words) ? said.Words : said.Next is [var next, ..] ? $"Next {Timing.When(next, main.Model.Now)}" : "At times of its own";
            Check();
        }
        catch (FleetError refused) { if (mine == asking) wrong.Text = refused.Message; }
    }

    private async void Save()
    {
        var order = new Feature.ScheduleOrder(servers, name, timing.Expression, Command) { Previous = item is null ? null : new(item.Server, item.Name, item.Times, item.Command) };
        if (!await status.Send(this, async (client, yes) => { await client.SaveSchedule(order with { Confirmed = yes }); await main.Model.Features.Refresh(["schedules"]); }, $"{Wording.Where(servers, main.Model.Servers)}\n{Command}")) return;
        main.Model.Notice = new("Schedule saved");
        close();
    }

    private async void Run()
    {
        if (await status.Send(this, async (client, yes) => { await client.RunSchedule(item!.Server, item.Name, yes); await main.Model.Features.Refresh(["jobs"]); }, $"{Wording.Where([item!.Server], main.Model.Servers)}\n{item.Command}")) main.Model.Notice = new($"Started {item.Name} on {item.Server}");
    }

    private async void Remove()
    {
        if (!await main.Confirm($"Remove {item!.Name} from {item.Server}?", "The server does not run it any more. What it did so far stays.", "Remove")) return;
        if (await status.Send(this, async (client, _) => { await client.RemoveSchedule(item.Server, item.Name); await main.Model.Features.Refresh(["schedules"]); })) close();
    }
}

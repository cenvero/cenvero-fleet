// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>Which servers have updates, what these are, and how far an installation is.</summary>
public sealed partial class UpdatesPage : UserControl, IPlace, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly Sheet sheet = new() { Called = "Updates" };
    private readonly ContentControl place = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, VerticalContentAlignment = VerticalAlignment.Stretch, IsTabStop = false }, above = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private readonly FreePane pane;
    private List<UpdateRow> rows = [];
    private string shown = "";
    private readonly Grid page;
    private readonly Columns ready = Of("What is ready"), installing = Of("How far it is");
    private static Columns Of(string what) => new(new("server", "Server", 170, 0.4, sorts: false), new("what", what, 260, 1, sorts: false));
    private readonly AgentsNote agents = new();
    internal AgentsNote Agents => agents;

    public UpdatesPage()
    {
        pane = new(ShowDetails);
        sheet.Columns = ready;
        sheet.Above = above;
        sheet.Picks += pane.Show;
        sheet.Opened += name => main.Open(name);
        sheet.Menu = name => ServerMenu.For(main, [name]);
        // Fleet's own programs on the servers stand below all of them.
        Grid.SetRow(agents, 1);
        page = new Grid { RowDefinitions = { new RowDefinition(), new RowDefinition { Height = GridLength.Auto } }, Children = { place, agents } };
        Content = page;
    }

    public FrameworkElement Details => pane;
    public bool HasDetails => ReferenceEquals(place.Content, sheet) && sheet.Picked is not null;
    public void LetGo() { sheet.Picked = null; pane.Show(); }
    public bool Land() => sheet.Enter();

    public void Come(object? what, bool isNew)
    {
        main.Model.PropertyChanged += Changed;
        main.Model.Jobs.PropertyChanged += JobsChanged;
        if (isNew) sheet.Picked = null;
        Show();
    }

    public void Leave()
    {
        main.Model.PropertyChanged -= Changed;
        main.Model.Jobs.PropertyChanged -= JobsChanged;
    }

    public void Redraw() { shown = ""; Show(); }
    private void Changed(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName is nameof(AppModel.Servers)) Show(); }
    private void JobsChanged(object? sender, PropertyChangedEventArgs args) => Show();

    private JobCenter Jobs => main.Model.Jobs;
    private JobRun? Going => Jobs.Active.FirstOrDefault(r => r.Task == "install-updates");
    private List<string> Behind => [.. rows.Where(r => r.Count > 0 && !r.IsInstalling && Going?.On(r.Server.Name) is null).Select(r => r.Server.Name)];

    private void Show()
    {
        var (model, last, going) = (main.Model, Jobs.Last("check-updates"), Going);
        rows = [.. model.Servers.Select(s => UpdateRow.Of(s, Jobs.Runs)).OrderByDescending(r => r.Security).ThenByDescending(r => r.Count).ThenBy(r => r.Server.Name, StringComparer.OrdinalIgnoreCase)];
        if (Jobs.Offer("check-updates") is null) { Begin("no", "Updates need a newer Fleet", "Update the Fleet controller in Settings, and they show up here", Pane.Act("Settings", null, () => main.Go("settings"))); return; }
        if (last is null) { Begin("first", "Which servers have updates?", "Fleet asks each of them. Nothing is installed until you say so", Pane.Act("Look for updates", null, main.LookForUpdates, "AccentButton")); return; }
        place.Content = sheet;

        // Those of the installation stand on top, in the order of their turns.
        List<UpdateRow> chosen = [.. (going?.Results ?? []).Select(r => rows.Find(u => u.Server.Name == r.Server)).OfType<UpdateRow>()];
        List<UpdateRow> others = [.. rows.Except(chosen)];
        var (title, more) = chosen.Count > 0 ? ("Installing", $"{chosen.Count(r => r.Installed?.State != JobState.Pending)} of {chosen.Count} servers{(going?.AtOnce == 1 ? ", one after the other" : "")}")
            : (last.IsOver ? rows.Exists(r => r.Count > 0) ? "Available updates" : "Everything is up to date" : "Looking for updates", last.IsOver ? $"looked {Wording.Ago(last.StartedAt, model.Now)}" : $"{last.Results.Count(r => r.IsOver)} of {last.Total} servers");
        var behind = Behind;
        var running = going?.Results.Where(r => r.State == JobState.Running).ToList() ?? [];
        var stop = going?.CanStop != true ? "" : running is [var turn] ? $"Stop after {turn.Server}" : "Stop what has not begun";
        var now = $"{title} {more} {last.IsOver} {stop} {behind.Count} {going?.Id}";
        if (now != shown)
        {
            shown = now;
            List<FrameworkElement> acts = [];
            if (going is null)
            {
                var again = Pane.Act("Look again", null, main.LookForUpdates, "BareButton");
                again.IsEnabled = last.IsOver;
                acts.Add(again);
                if (behind.Count > 0) acts.Add(Pane.Act(behind.Count == 1 ? $"Install on {behind[0]}" : "Install all", null, () => Jobs.Ask("install-updates", Behind), "AccentButton"));
            }
            else if (stop.Length > 0) acts.Add(Pane.Act(stop, null, () => Jobs.Stop(going)));
            above.Content = Bars.Head(title, more, acts);
        }
        var columns = chosen.Count > 0 ? installing : ready;
        if (!ReferenceEquals(sheet.Columns, columns)) sheet.Columns = columns;
        sheet.Show([.. chosen.Select(r => Row(r, true, chosen)), .. others.Select(r => Row(r, false, chosen))]);
        pane.Show();
    }

    private void Begin(string print, string title, string text, Button act)
    {
        if (shown != print) place.Content = Bars.Beginning(title, text, act);
        shown = print;
        pane.Say("", print, () => []);
    }

    private SheetRow Row(UpdateRow row, bool isChosen, List<UpdateRow> chosen)
    {
        var name = row.Server.Name;
        var result = row.Newest;
        // While they are installed they are still counted as what there was.
        int count = isChosen ? row.Found?.Value?.Count ?? row.Count : row.Count, security = isChosen ? row.Found?.Value?.Security ?? row.Security : row.Security;
        var failed = result?.State is JobState.Failed or JobState.Refused || row.Server.Health == Health.Offline;
        var state = State(row, isChosen, chosen);
        var share = result?.Share;
        var sign = failed ? JobState.Failed : !isChosen ? JobState.Refused : result?.State ?? JobState.Pending;
        // Before anything is installed the sentence is about what there is.
        if (!isChosen && !failed && count + (row.NeedsRestart ? 1 : 0) > 0) state = What(count, security, row.NeedsRestart);
        var tip = isChosen ? What(count, security, row.NeedsRestart) : "";
        return new(name, $"{state} {tip} {sign} {share} {failed} {isChosen}", $"{name}, {state}", () =>
        {
            FrameworkElement words = Cell.Tip(Cell.Text(state, failed ? "InkRed" : isChosen && result?.State != JobState.Pending ? "InkText" : !isChosen && count > 0 ? "InkText2" : "InkText3"), tip);
            if (share is { } part)
            {
                var bar = new ProgressBar { MinWidth = 40, MaxWidth = 110, Maximum = 1, Value = part, VerticalAlignment = VerticalAlignment.Center, Margin = new Thickness(0, 1, 10, 0) };
                Grid.SetColumn(words, 1);
                words = new Grid { ColumnDefinitions = { new ColumnDefinition { MaxWidth = 120 }, new ColumnDefinition { Width = GridLength.Auto } }, Children = { bar, words } };
            }
            return
            [
                Cell.Named(failed ? new StatusSign { Health = Health.Offline } : new StatusSign { State = sign }, name), words,
            ];
        }) { Section = isChosen || chosen.Count == 0 ? "" : "Other servers", SectionMore = isChosen || chosen.Count == 0 ? "" : $"{rows.Count - chosen.Count}" };
    }

    /// <summary>"6 updates, 2 for security, needs a restart".</summary>
    private static string What(int count, int security, bool restart) => Fields.Capital(string.Join(", ", new[] { count == 0 ? "" : count == 1 ? "1 update" : $"{count} updates", security > 0 ? $"{security} for security" : "", restart ? "needs a restart" : "" }.Where(t => t.Length > 0)));

    private string State(UpdateRow row, bool isChosen, List<UpdateRow> chosen)
    {
        if (row.Newest is not { } newest) return row.Server.Health == Health.Offline ? "Does not answer" : "Not asked yet";
        if (isChosen && newest.State == JobState.Pending && Going?.AtOnce == 1 && chosen.IndexOf(row) is > 0 and var at) return $"Waits for {chosen[at - 1].Server.Name}";
        if (row.Installed is null && newest.State == JobState.Done) return row.Count == 0 ? "Up to date" : Going is null ? "Available" : "Not chosen";
        return newest.Words;
    }

    private void ShowDetails()
    {
        var (last, going, behind) = (Jobs.Last("check-updates"), Going, Behind);
        if (rows.Find(r => r.Server.Name == sheet.Picked) is not { } row || last is null) { pane.Say("", "none", () => []); return; }
        var name = row.Server.Name;
        var details = row.Newest?.Details;
        pane.Say(name, $"{name} {row.Count} {row.Newest?.StateName} {row.NeedsRestart} {details?.Length} {going?.Id} {going?.Results.Count(r => r.IsOver)} {going?.CanStop} {behind.Count} {last.IsOver}", () =>
        {
            List<string> names = [.. (row.Found?.Value?.Names ?? []).Where(n => n.Length > 0)];
            var versions = (row.Found?.Value?.Packages ?? []).DistinctBy(p => p.Name).ToDictionary(p => p.Name, p => p.Version ?? "");
            var rest = Math.Max(row.Count, row.Found?.Value?.Count ?? 0) - Math.Min(names.Count, 20);
            return
            [
                new StackPanel { Margin = new Thickness(0, 0, 0, 16), Children = { Pane.Title(name), Pane.Words("Fleet looks at each server after its updates. If something is wrong, the next one waits") } },
                Pane.Part(row.Installed?.State == JobState.Done ? "What was installed" : "What is ready",
                [
                    .. names.Take(20).Select(n => Pane.Line(n, "", versions.GetValueOrDefault(n, ""), code: true)),
                    rest > 0 && names.Count > 0 ? Pane.Words($"{rest} more") : null,
                    names.Count == 0 ? Pane.Words(row.Newest?.Words is { Length: > 0 } words ? words : "Nothing is known about it yet") : null,
                    string.IsNullOrEmpty(details) ? null : ServerMenu.Details(details),
                ]),
                Pane.Acts(
                    row is { IsInstalling: false, NeedsRestart: true } && Jobs.Can("restart", name) ? Pane.Act("Restart to finish", null, () => Jobs.Ask("restart", [name])) : null,
                    row is { IsInstalling: false, Count: > 0 } && Jobs.Can("install-updates", name) ? Pane.Act($"Install on {name}", null, () => Jobs.Ask("install-updates", [name])) : null,
                    // What the head of the list offers is not said twice.
                    going is not null && (behind.Count > 1 || behind is [var other] && other != name) ? Pane.Act(behind.Count == 1 ? $"Install on {behind[0]}" : $"Install on {behind.Count} other servers", null, () => Jobs.Ask("install-updates", behind)) : null,
                    going is not null && last.IsOver ? Pane.Act("Look again", null, main.LookForUpdates, "BareButton") : null),
            ];
        });
    }
}

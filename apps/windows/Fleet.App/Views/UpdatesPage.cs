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
    /// <summary>What the details show without a pick: the server that has its turn.</summary>
    private string? turn;
    private readonly AgentsNote agents = new();
    internal AgentsNote Agents => agents;

    public UpdatesPage()
    {
        pane = new(ShowDetails);
        sheet.Columns = new(new("server", "Server", 170, 0.4, sorts: false), new("updates", "Updates", 62, right: true, sorts: false, help: Glossary.Updates), new("security", "Security", 62, right: true, leaves: 2, sorts: false, help: "How many of them close a known hole"), new("restart", "Restart", 60, leaves: 3, sorts: false, help: "Whether the server has to restart before they work"), new("state", "State", 180, 1, sorts: false));
        sheet.Above = above;
        sheet.Picks += pane.Show;
        sheet.Opened += name => main.Open(name);
        sheet.Menu = name => ServerMenu.For(main, [name]);
        Content = place;
    }

    public FrameworkElement Details => pane;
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
        turn = (chosen.Find(r => r.Installed?.State == JobState.Running) ?? chosen.FirstOrDefault() ?? others.FirstOrDefault())?.Server.Name;
        var (title, more) = chosen.Count > 0 ? ("Installing", $"{chosen.Count(r => r.Installed?.State != JobState.Pending)} of {chosen.Count} servers")
            : (last.IsOver ? rows.Exists(r => r.Count > 0) ? "Available updates" : "Everything is up to date" : "Looking for updates", last.IsOver ? $"looked {Wording.Ago(last.StartedAt, model.Now)}" : $"{last.Results.Count(r => r.IsOver)} of {last.Total} servers");
        var now = $"{title} {more} {last.IsOver}";
        if (now != shown)
        {
            shown = now;
            var again = Pane.Act("Look again", null, main.LookForUpdates);
            again.IsEnabled = last.IsOver;
            above.Content = Bars.Head(title, more, again);
        }
        sheet.Show([.. chosen.Select(r => Row(r, true, chosen)), .. others.Select(r => Row(r, false, chosen))]);
        pane.Show();
    }

    private void Begin(string print, string title, string text, Button act)
    {
        if (shown != print) place.Content = Bars.Beginning(title, text, act);
        shown = print;
        pane.Say("", print, () => [agents]);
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
        var restart = row.NeedsRestart ? "Yes" : count > 0 ? "No" : "";
        return new(name, $"{count} {security} {restart} {state} {sign} {share} {failed}", $"{name}, {count} updates, {security} for security, {state}", () =>
        {
            FrameworkElement words = Cell.Text(state, failed ? "InkRed" : isChosen && result?.State != JobState.Pending ? "InkText" : "InkText3");
            if (share is { } part)
            {
                var bar = new ProgressBar { MinWidth = 40, MaxWidth = 110, Maximum = 1, Value = part, VerticalAlignment = VerticalAlignment.Center, Margin = new Thickness(0, 1, 10, 0) };
                Grid.SetColumn(words, 1);
                words = new Grid { ColumnDefinitions = { new ColumnDefinition { MaxWidth = 120 }, new ColumnDefinition { Width = GridLength.Auto } }, Children = { bar, words } };
            }
            return
            [
                Cell.Named(failed ? new StatusSign { Health = Health.Offline } : new StatusSign { State = sign }, name),
                Cell.Text(count == 0 ? "–" : $"{count}", count == 0 ? "InkText3" : "InkText", right: true), Cell.Text(security == 0 ? "–" : $"{security}", security == 0 ? "InkText3" : "InkText", right: true), Cell.Text(restart), words,
            ];
        }) { Section = isChosen || chosen.Count == 0 ? "" : "Other servers", SectionMore = isChosen || chosen.Count == 0 ? "" : $"{rows.Count - chosen.Count}" };
    }

    private string State(UpdateRow row, bool isChosen, List<UpdateRow> chosen)
    {
        if (row.Newest is not { } newest) return row.Server.Health == Health.Offline ? "Unreachable" : "Not asked yet";
        if (isChosen && newest.State == JobState.Pending && Going?.AtOnce == 1 && chosen.IndexOf(row) is > 0 and var at) return $"Waits for {chosen[at - 1].Server.Name}";
        if (row.Installed is null && newest.State == JobState.Done) return row.Count == 0 ? "Up to date" : Going is null ? "Available" : "Not chosen";
        return newest.Words;
    }

    private void ShowDetails()
    {
        var (last, going, behind) = (Jobs.Last("check-updates"), Going, Behind);
        if (rows.Find(r => r.Server.Name == (sheet.Picked ?? turn)) is not { } row || last is null) { pane.Say("", "none", () => []); return; }
        var name = row.Server.Name;
        var details = row.Newest?.Details;
        pane.Say(name, $"{name} {row.Count} {row.Newest?.StateName} {row.NeedsRestart} {details?.Length} {going?.Id} {going?.Results.Count(r => r.IsOver)} {going?.CanStop} {behind.Count} {last.IsOver}", () =>
        {
            List<string> names = [.. (row.Found?.Value?.Names ?? []).Where(n => n.Length > 0)];
            var versions = (row.Found?.Value?.Packages ?? []).DistinctBy(p => p.Name).ToDictionary(p => p.Name, p => p.Version ?? "");
            var rest = Math.Max(row.Count, row.Found?.Value?.Count ?? 0) - Math.Min(names.Count, 20);
            var running = going?.Results.Where(r => r.State == JobState.Running).ToList() ?? [];
            return
            [
                going is null ? null : Pane.Title(going.AtOnce == 1 ? "One after the other" : "Installing updates"),
                going is null ? null : new Border { Margin = new Thickness(0, 2, 0, 16), Child = Pane.Words(going.AtOnce == 1 ? "Fleet looks at each server after its updates. If something is wrong, the next one waits." : $"On {going.Total} servers") },
                Pane.Part(name,
                [
                    .. names.Take(20).Select(n => Pane.Line(n, "", versions.GetValueOrDefault(n, ""), code: true)),
                    rest > 0 && names.Count > 0 ? Pane.Words($"{rest} more") : null,
                    names.Count == 0 ? Pane.Words(row.Newest?.Words is { Length: > 0 } words ? words : "Nothing is known about it yet") : null,
                    string.IsNullOrEmpty(details) ? null : ServerMenu.Details(details),
                ]),
                Pane.Acts(
                    going?.CanStop == true ? Pane.Act(running is [var one] ? $"Stop after {one.Server}" : "Stop what has not begun", null, () => Jobs.Stop(going)) : null,
                    row is { IsInstalling: false, NeedsRestart: true } && Jobs.Can("restart", name) ? Pane.Act("Restart to finish", null, () => Jobs.Ask("restart", [name])) : null,
                    row is { IsInstalling: false, Count: > 0 } && Jobs.Can("install-updates", name) ? Pane.Act($"Install on {name}", null, () => Jobs.Ask("install-updates", [name])) : null,
                    behind.Count > 1 || behind is [var other] && other != name ? Pane.Act(going is null ? "Install all" : behind.Count == 1 ? $"Install on {behind[0]}" : $"Install on {behind.Count} other servers", null, () => Jobs.Ask("install-updates", behind), going is null ? "AccentButton" : "SoftButton") : null),
                going is null ? agents : null,
            ];
        });
    }
}

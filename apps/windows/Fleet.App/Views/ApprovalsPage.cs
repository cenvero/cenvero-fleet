// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;
using Fleet.Core.Books;

namespace Fleet.App.Views;

/// <summary>What others want to do and may not without a yes. What exactly would run is shown whole before anybody decides.</summary>
public sealed partial class ApprovalsPage : UserControl, IPlace, IDrawn
{
    private const int MostDecided = 50;
    private readonly MainWindow main = MainWindow.Current;
    private readonly Sheet sheet = new() { Called = "Requests" };
    private readonly ContentControl above = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private readonly FreePane pane;
    private string shown = "";
    private List<Api.Approval> all = [];

    public ApprovalsPage()
    {
        pane = new(ShowDetails);
        sheet.Columns = new(new("request", "Request", 210, 1, sorts: false), new("who", "Asked by", 150, 0.3, leaves: 1, sorts: false), new("state", "", 150, right: true, sorts: false));
        sheet.Above = above;
        sheet.Empty = Bars.Beginning("Nothing waits for you", "Commands that need a yes appear here, with all that they would do");
        sheet.Picks += pane.Show;
        Content = sheet;
    }

    public FrameworkElement Details => pane;
    public bool HasDetails => Picked is not null;
    /// <summary>Nobody can decide without seeing what would run.</summary>
    public bool IsMaking => Picked is { } item && Waits(item);
    private Api.Approval? Picked => all.Find(a => a.Id == sheet.Picked);
    /// <summary>The request somebody has closed; it does not come back by itself.</summary>
    private string? closed;
    public void LetGo() { closed = sheet.Picked; sheet.Picked = null; pane.Show(); }
    public bool Land() => sheet.Enter();

    public void Come(object? what, bool isNew)
    {
        main.Model.PropertyChanged += Changed;
        closed = null;
        if (isNew) sheet.Picked = null;
        Show();
    }

    public void Leave() => main.Model.PropertyChanged -= Changed;
    public void Redraw() { shown = ""; Show(); }
    private void Changed(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName is nameof(AppModel.Approvals)) Show(); }

    private static bool Waits(Api.Approval approval) => approval.Status == "pending";

    private void Show()
    {
        List<Api.Approval> waiting = [.. main.Model.Approvals.Where(Waits)], decided = [.. main.Model.Approvals.Where(a => !Waits(a)).Take(MostDecided)];
        all = [.. waiting, .. decided];
        var now = all.Count == 0 ? "" : waiting.Count > 0 ? $"Waits for you|{waiting.Count}" : $"Decided|{decided.Count}";
        if (now != shown) { shown = now; above.Content = now.Length == 0 ? null : Bars.Head(now.Split('|')[0], now.Split('|')[1]); }
        sheet.Show([.. all.Select(a => Row(a, waiting.Count > 0 && !Waits(a) ? $"{decided.Count}" : null))]);
        // What waits is what one came for.
        if (waiting is [var first, ..] && first.Id != closed) sheet.Picked ??= first.Id;
        pane.Show();
    }

    private SheetRow Row(Api.Approval item, string? decided)
    {
        var (title, who, when, state) = (Title(item), Wording.Who(item.RequestedBy), Wording.Ago(item.Requested, DateTimeOffset.Now), State(item.Status));
        return new(item.Id, $"{title} {who} {when} {state}", $"{title}, asked by {who} {when}, {state}", () =>
        [
            Cell.Named(item.Status switch { "pending" => new StatusSign { Health = Health.Attention }, "failed" => new StatusSign { Health = Health.Offline }, "executed" => new StatusSign { State = JobState.Done }, _ => new StatusSign { Health = Health.Ok } }, title),
            Cell.Text(who), Cell.Tip(Cell.Text(Waits(item) ? when : state, item.Status == "failed" ? "InkRed" : "InkText3", right: true), Waits(item) ? "" : $"Asked {when}"),
        ]) { Section = decided is null ? "" : "Decided", SectionMore = decided ?? "" };
    }

    private static string State(string status) => status switch { "" => "", "pending" => "Waits for you", "executed" => "Approved and done", "failed" => "Approved, but it failed", var other => char.ToUpperInvariant(other[0]) + other[1..] };

    /// <summary>A run of a playbook has its servers among the conditions; where a server would stand is only what kind it is.</summary>
    private static bool IsBook(Api.Approval item) => item.Server.StartsWith('(');

    /// <summary>What is asked, as one would say it.</summary>
    private string Title(Api.Approval item)
    {
        if ((item.Playbook ?? item.Ansible) is { } run) return run.Title.Length > 0 ? $"Run “{run.Title}”" : run.Playbook.Length > 0 ? $"Run the playbook {run.Playbook[(run.Playbook.LastIndexOfAny(['/', '\\']) + 1)..]}" : "Run a playbook";
        if (IsBook(item)) return "Run a playbook";
        return Job(item) is not { } job ? $"Run a command on {item.Server}" : job.Id == "restart" ? $"Restart {item.Server}" : $"{job.Title} on {item.Server}";
    }

    /// <summary>One of Fleet's own jobs, unless something is odd about the command.</summary>
    private Offer? Job(Api.Approval item) => item is { Task: { } task, UnusualCharacters: false } ? main.Model.Jobs.Offer(task) : null;

    /// <summary>For the pictures.</summary>
    internal void Pick(string id) { sheet.Picked = id; pane.Show(); }

    private void ShowDetails()
    {
        if (Picked is not { } item) { pane.Say("", "none", () => []); return; }
        pane.Say(item.Id, $"{item.Id} {item.Status} {main.Model.Jobs.Offers.Count}", () =>
        {
            var command = item.UnusualCharacters ? Wording.Escaped(item.Command) : item.Command;
            return
            [
                Pane.Title(Title(item)),
                new TextBlock { Text = IsBook(item) ? "A playbook" : item.Server.Length > 0 ? Wording.Where([item.Server], main.Model.Servers) : "", Style = Paint.Style("Quiet"), Margin = new Thickness(0, 1, 0, 14) },
                Pane.Part("What exactly runs",
                    Job(item)?.About is { Length: > 0 } about ? new Border { Margin = new Thickness(0, 0, 0, 7), Child = Pane.Words(about) } : null,
                    (item.Playbook ?? item.Ansible)?.Playbook is { Length: > 0 } file ? Pane.Code(file) : null,
                    // Invisible characters could hide what a command does.
                    item.UnusualCharacters ? new Border { Margin = new Thickness(0, 0, 0, 7), Child = Pane.Words("Invisible characters are shown as codes", "InkAmber") } : null,
                    command.Length > 0 ? Pane.Code(command) : null),
                item.Conditions.Count == 0 && item.Expires is null ? null : Pane.Part("Conditions",
                [
                    .. item.Conditions.Select(c => Pane.Field(c.Label, Pane.Code(item.UnusualCharacters ? Wording.Escaped(c.Value) : c.Value), above: 4)),
                    Waits(item) && item.Expires is { } end ? Pane.Line("Expires", "", Wording.Moment(end, DateTimeOffset.Now)) : null,
                ]),
                Waits(item) ? Pane.Acts(Pane.Act("Approve", null, () => Decide(item, true), "AccentButton"), Pane.Act("Reject", null, () => Decide(item, false))) : Pane.Words(State(item.Status)),
            ];
        });
    }

    internal void Decide(Api.Approval approval, bool yes)
    {
        if (main.Model.Client is not { } client) return;
        main.Model.Attempt(() => approval.Playbook is { RunId.Length: > 0 } own ? client.DecidePlaybook(Engine.Fleet, own.RunId, yes) : approval.Ansible is { RunId.Length: > 0 } run ? client.DecidePlaybook(Engine.Ansible, run.RunId, yes) : client.Decide(approval.Id, yes), yes ? "Approved, it runs now" : "Rejected");
    }
}

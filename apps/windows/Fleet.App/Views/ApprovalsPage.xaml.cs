// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.Core.Books;
using Microsoft.UI.Xaml.Navigation;

namespace Fleet.App.Views;

/// <summary>A request as it is shown. What it would run is shown completely before anybody decides.</summary>
public sealed partial class Request(Api.Approval approval, Offer? job, Action<Api.Approval, bool> decide)
{
    /// <summary>One of Fleet's own jobs is named; its script is there for those who want to read it.</summary>
    public bool IsJob => job is not null && !IsOdd;
    public bool IsOther => !IsJob;
    /// <summary>One of Fleet's own playbooks says in its conditions, in plain words, what it does and where.</summary>
    public bool IsBook => approval.Playbook is not null && HasOptions && !IsOdd;
    /// <summary>Whether what exactly runs is there on request only.</summary>
    public bool IsFolded => (IsJob || IsBook) && Command.Length > 0;
    public bool ShowCommand => IsOther && !IsBook && Command.Length > 0;
    public bool HasAbout => About.Length > 0;
    public string About => job?.About ?? "";
    /// <summary>What a row begins with: the server, or the playbook.</summary>
    public string Name => approval.Server.Length > 0 ? approval.Server : Title;
    public string Title => (approval.Playbook ?? approval.Ansible) is { } run ? run.Title.Length > 0 ? $"Run “{run.Title}”" : run.Playbook.Length > 0 ? $"Playbook {run.Playbook[(run.Playbook.LastIndexOfAny(['/', '\\']) + 1)..]}" : "A playbook run" : IsJob ? job!.Id == "restart" ? $"Restart {approval.Server}" : $"{job.Title} on {approval.Server}" : $"On {approval.Server}";
    public string Line => IsJob ? $"{job!.Title}. {Asked}" : Asked;
    public string Asked => $"Asked {When}{(string.IsNullOrEmpty(approval.RequestedBy) ? "" : $" by {Wording.Who(approval.RequestedBy)}")}{(approval.Expires is { } end && approval.Status == "pending" ? $", expires at {Wording.Clock(end)}" : "")}";
    public string When => Wording.Ago(approval.Requested, DateTimeOffset.Now);
    /// <summary>Invisible characters could hide what a command does.</summary>
    public bool IsOdd => approval.UnusualCharacters;
    public string Command => IsOdd ? Wording.Escaped(approval.Command) : approval.Command;
    public string Options => Describe(approval);
    public bool HasOptions => Options.Length > 0;
    /// <summary>For one of Fleet's own jobs they are with its script, as they cannot make it another job.</summary>
    public bool ShowOptions => HasOptions && IsOther && !IsBook;
    public string State => approval.Status switch
    {
        "" => "", "executed" => "Approved and done", "failed" => "Approved, but it failed", var other => char.ToUpperInvariant(other[0]) + other[1..],
    };
    public Style StateLook => Controls.Paint.Style(approval.Status == "failed" ? "QuietAlarm" : "Quiet");
    public void Approve() => decide(approval, true);
    public void Reject() => decide(approval, false);

    private static string Describe(Api.Approval approval) => string.Join("\n", approval.Conditions.Select(c => c.Value.Contains('\n') ? $"{c.Label}:\n{c.Value}" : $"{c.Label}: {c.Value}"));
}

/// <summary>Commands that wait for a yes.</summary>
public sealed partial class ApprovalsPage : Page
{
    private readonly MainWindow main = MainWindow.Current;

    public ApprovalsPage() => InitializeComponent();

    protected override void OnNavigatedTo(NavigationEventArgs args)
    {
        main.Model.PropertyChanged += Changed;
        Show();
    }

    protected override void OnNavigatedFrom(NavigationEventArgs args) => main.Model.PropertyChanged -= Changed;

    private void Changed(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName == nameof(AppModel.Approvals)) Show(); }

    private void Show()
    {
        var all = main.Model.Approvals;
        List<Request> waiting = [.. all.Where(a => a.Status == "pending").Select(a => new Request(a, Job(a), Decide))];
        List<Request> decided = [.. all.Where(a => a.Status != "pending").Take(30).Select(a => new Request(a, Job(a), Decide))];
        Header.Title = waiting.Count switch { 0 => "Nothing waits for you", 1 => "One request waits for you", var n => $"{Wording.Spelled(n)} requests wait for you" };
        Waiting.ItemsSource = waiting;
        Waiting.Visibility = waiting.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        Decided.ItemsSource = decided;
        DecidedFrame.Visibility = decided.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
    }

    private Offer? Job(Api.Approval approval) => approval.Task is { } task ? main.Model.Jobs.Offer(task) : null;

    internal void Decide(Api.Approval approval, bool yes)
    {
        if (main.Model.Client is not { } client) return;
        main.Model.Attempt(() => approval.Playbook is { RunId.Length: > 0 } own ? client.DecidePlaybook(Engine.Fleet, own.RunId, yes) : approval.Ansible is { RunId.Length: > 0 } run ? client.DecidePlaybook(Engine.Ansible, run.RunId, yes) : client.Decide(approval.Id, yes), yes ? "Approved, it runs now" : "Rejected");
    }
}

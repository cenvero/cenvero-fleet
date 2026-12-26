// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Globalization;

namespace Fleet.App;

public enum Phase { Idle, Running, Done, Cancelled }

/// <summary>A command on several servers, and what they answered.</summary>
public sealed partial class Runner(AppModel model) : Observable
{
    private CancellationTokenSource following = new();
    private string? id;

    public string Command { get; set => Set(ref field, value); } = "";
    public HashSet<string> Targets { get; private set; } = [];
    public IReadOnlyList<string> Asked { get; private set; } = [];
    public IReadOnlyList<Answer> Answers { get; private set; } = [];
    public IReadOnlyList<string> Pending { get; private set; } = [];
    public Phase Phase { get; private set; }
    public string Ran { get; private set; } = "";
    public double Seconds { get; private set; }

    public string Title => Phase switch
    {
        Phase.Idle => "Run a command",
        Phase.Running => Pending.Count == 0 ? "Asking" : $"Waiting for {Pending.Count} of {Asked.Count}",
        Phase.Cancelled => "Stopped",
        _ => Wording.Answers(Answers, Asked.Count),
    };
    public string Subtitle => Phase == Phase.Idle ? "Equal answers are put together, so you only read what differs."
        : $"{Ran} on {(Asked.Count == 1 ? Asked[0] : $"{Asked.Count} servers")}" + (Phase == Phase.Done ? string.Create(CultureInfo.CurrentCulture, $", {Seconds:0.0} seconds") : "");

    public void Aim(IEnumerable<string> servers)
    {
        Targets = [.. servers];
        Tell(nameof(Targets));
    }

    /// <summary>Starts the command. When the rules ask for a yes, asks for it and tries again.</summary>
    public void Run(Func<string, Task<bool>> confirm)
    {
        if (model.Client is not { } client || string.IsNullOrWhiteSpace(Command) || Targets.Count == 0) return;
        var command = Command;
        List<string> servers = [.. Targets.Order(StringComparer.Ordinal)];
        model.Attempt(async () =>
        {
            string started;
            try { started = await client.Run(command, servers); }
            catch (FleetError wants) when (wants.WantsConfirmation)
            {
                if (!await confirm(wants.Message)) return;
                started = await client.Run(command, servers, confirm: true);
            }
            await Follow(client, started, command, servers);
        });
    }

    /// <summary>For the pictures: as if it had just ended.</summary>
    internal void Pretend(string command, params Answer[] answers)
    {
        (Command, Ran, Answers, Pending, Phase, Seconds) = (command, command, answers, [], Phase.Done, 0.4);
        Asked = [.. answers.SelectMany(a => a.Servers)];
        Targets = [.. Asked];
        Tell("");
    }

    public void Stop()
    {
        if (id is { } now) model.Attempt(() => model.Client!.CancelExec(now));
    }

    private async Task Follow(FleetClient client, string started, string command, List<string> servers)
    {
        await following.CancelAsync();
        following = new CancellationTokenSource();
        var stop = following.Token;
        (id, Ran, Asked, Pending, Answers, Phase) = (started, command, servers, servers, [], Phase.Running);
        Tell("");
        var read = DateTime.MinValue;
        try
        {
            await foreach (var item in client.Stream("/api/app/exec/stream", stop, ("id", started)))
            {
                // The daemon has it all together; reading it again keeps the app simple. Not for
                // every single one of many servers, though: the last event is always read.
                if (item.Event != "done" && (item.Event is not ("group" or "result") || DateTime.UtcNow - read < TimeSpan.FromMilliseconds(120))) continue;
                var now = await client.Exec(started, stop);
                stop.ThrowIfCancellationRequested(); // another command was started meanwhile
                read = DateTime.UtcNow;
                Answers = now.Groups.ToAnswers();
                Pending = now.Pending;
                if (now.State != "running")
                {
                    Phase = now.State == "done" ? Phase.Done : Phase.Cancelled;
                    Seconds = ((now.EndedAt ?? DateTimeOffset.Now) - now.StartedAt).TotalSeconds;
                }
                Tell("");
            }
        }
        catch (Exception) when (!stop.IsCancellationRequested)
        {
            Phase = Phase.Cancelled;
            Tell("");
            throw;
        }
    }
}

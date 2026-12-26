// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.Core;

/// <summary>What became of a step on a server. In the order in which they need a look.</summary>
public enum RunMark { Failed, Allowed, Asking, Running, Back, Changed, Same, Skipped, Waiting, Never }

/// <summary>A run of a playbook as a table: steps below each other, servers side by side.</summary>
public static class RunMarks
{
    /// <summary>More servers than this are counted instead of having a column each.</summary>
    public const int Most = 8;

    public static RunMark Of(Ansible.Run run, Ansible.PlayTask task, Ansible.TaskResult? result, bool isAnsible)
    {
        // Ansible does not say when a task begins on a server, only when it begins at all.
        if (result is null) return run.IsOver ? RunMark.Never : isAnsible && run.State == "running" && ReferenceEquals(task, run.Tasks.LastOrDefault()) ? RunMark.Running : RunMark.Waiting;
        return (result.Undo?.Status, result.Status) switch
        {
            ("failed", _) => RunMark.Failed,
            ("undone", _) => RunMark.Back,
            (_, "failed" or "unreachable") => result.Ignored ? RunMark.Allowed : RunMark.Failed,
            (_, "running") => task.Action == "ask" ? RunMark.Asking : RunMark.Running,
            (_, "changed") => RunMark.Changed,
            (_, "skipped") => RunMark.Skipped,
            (_, "pending") => RunMark.Waiting,
            _ => RunMark.Same,
        };
    }

    public static string Words(this RunMark mark, bool isTrial) => mark switch
    {
        RunMark.Failed => "Failed",
        RunMark.Allowed => "Failed, which is allowed",
        RunMark.Asking => "Waits for your answer",
        RunMark.Running => "Going on",
        RunMark.Back => "Taken back",
        RunMark.Changed => isTrial ? "Would change" : "Changed",
        RunMark.Same => "Was right already",
        RunMark.Skipped => "Skipped",
        RunMark.Waiting => "Not yet",
        _ => "Not reached",
    };

    /// <summary>What went wrong first: that is what one wants to see.</summary>
    public static (int Task, string Server)? First(Ansible.Run run, bool isAnsible)
    {
        foreach (var task in run.Tasks)
            foreach (var server in run.Servers)
                if (Of(run, task, task.Results.Find(r => r.Server == server), isAnsible) == RunMark.Failed) return (task.Id, server);
        return null;
    }
}

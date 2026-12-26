// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using System.Diagnostics;
using System.Text;

namespace Fleet.Core;

/// <summary>What `fleet app connect --json` and `fleet app setup --json` print.</summary>
public sealed class ControllerState
{
    public string Status { get; set => field = value ?? ""; } = "";
    public string? Socket { get; set; }
    public string? Version { get; set; }
    public bool RestartPending { get; set; }
    public string? Message { get; set; }
}

public enum ProblemKind
{
    /// <summary>There is a program, but another user could have changed it.</summary>
    Untrusted,
    /// <summary>It is from before the app: `fleet app` does not exist.</summary>
    TooOld,
    Failed,
}

public sealed class ControllerProblem(ProblemKind kind, string message) : Exception(message)
{
    public ProblemKind Kind { get; } = kind;
}

/// <summary>The fleet program on this computer: finding it, and having it start the daemon.</summary>
public sealed class Controller(string program)
{
    public string Program { get; } = program;

    /// <summary>Where installers, WinGet and people put it, best first.</summary>
    public static IEnumerable<string> Places()
    {
        var home = Environment.GetFolderPath(Environment.SpecialFolder.UserProfile);
        yield return Path.Combine(home, ".local", "bin", "fleet.exe");
        yield return Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData), "Microsoft", "WinGet", "Links", "fleet.exe");
        yield return Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.ProgramFiles), "WinGet", "Links", "fleet.exe");
        // The PATH as it is now, not as it was when the app was started.
        foreach (var target in new[] { EnvironmentVariableTarget.User, EnvironmentVariableTarget.Machine, EnvironmentVariableTarget.Process })
            foreach (var folder in (Environment.GetEnvironmentVariable("PATH", target) ?? "").Split(Path.PathSeparator, StringSplitOptions.TrimEntries | StringSplitOptions.RemoveEmptyEntries))
                if (Path.IsPathFullyQualified(folder.Trim('"'))) yield return Path.Combine(folder.Trim('"'), "fleet.exe");
    }

    /// <summary>
    /// The first program there is, or null. One that somebody else could have
    /// changed is not used and not passed over either: that would hide it.
    /// The variable FLEET_PROGRAM comes before all places.
    /// </summary>
    public static Controller? Find(IEnumerable<string>? places = null)
    {
        var chosen = Environment.GetEnvironmentVariable("FLEET_PROGRAM");
        IEnumerable<string> all = places ?? (string.IsNullOrEmpty(chosen) ? Places() : [chosen, .. Places()]);
        foreach (var place in all)
        {
            if (!File.Exists(place)) continue;
            return Trust.OnlyOursToChange(place) ? new Controller(place) : throw new ControllerProblem(ProblemKind.Untrusted, place);
        }
        return null;
    }

    /// <summary>Makes sure the daemon runs, and says where to reach it.</summary>
    public Task<ControllerState> Connect(CancellationToken stop = default) => Ask(["app", "connect", "--json"], stop);

    /// <summary>First-time setup with sensible defaults.</summary>
    public Task<ControllerState> SetUp(CancellationToken stop = default) => Ask(["app", "setup", "--json"], stop);

    /// <summary>Has the program update itself.</summary>
    public async Task Update(CancellationToken stop = default)
    {
        var (_, errors, status) = await Run(["update", "apply"], TimeSpan.FromMinutes(20), stop);
        if (status != 0) throw new ControllerProblem(ProblemKind.Failed, errors.Length > 0 ? errors : $"The update ended with status {status}.");
    }

    private async Task<ControllerState> Ask(string[] arguments, CancellationToken stop)
    {
        var (output, errors, status) = await Run(arguments, TimeSpan.FromMinutes(2), stop);
        return Json.Try(output, Json.Default.ControllerState) is { Status.Length: > 0 } state ? state
            : errors.Contains("unknown command", StringComparison.Ordinal) ? throw new ControllerProblem(ProblemKind.TooOld, Program)
            : throw new ControllerProblem(ProblemKind.Failed, errors.Length > 0 ? errors : $"fleet ended with status {status}.");
    }

    private async Task<(string Output, string Errors, int Status)> Run(string[] arguments, TimeSpan longest, CancellationToken stop)
    {
        var start = new ProcessStartInfo(Program, arguments)
        {
            UseShellExecute = false, CreateNoWindow = true,
            RedirectStandardInput = true, RedirectStandardOutput = true, RedirectStandardError = true,
            StandardOutputEncoding = Encoding.UTF8, StandardErrorEncoding = Encoding.UTF8,
            // The daemon keeps the folder it is started in in use for as long as it runs.
            WorkingDirectory = Environment.GetFolderPath(Environment.SpecialFolder.UserProfile),
        };
        // The app acts for the user, not for a limited token that happens to be set.
        start.Environment.Remove("FLEET_TOKEN");
        using var process = new Process { StartInfo = start };
        try { process.Start(); }
        catch (Win32Exception problem) { throw new ControllerProblem(ProblemKind.Failed, problem.Message); }
        using var limit = CancellationTokenSource.CreateLinkedTokenSource(stop);
        limit.CancelAfter(longest);
        try
        {
            process.StandardInput.Close();
            var output = process.StandardOutput.ReadToEndAsync(limit.Token);
            var errors = process.StandardError.ReadToEndAsync(limit.Token);
            await process.WaitForExitAsync(limit.Token);
            return (await output, (await errors).Trim(), process.ExitCode);
        }
        catch (OperationCanceledException)
        {
            try { process.Kill(); } catch (Exception problem) when (problem is InvalidOperationException or Win32Exception) { /* it is over already */ }
            if (stop.IsCancellationRequested) throw;
            throw new ControllerProblem(ProblemKind.Failed, "fleet took too long to answer.");
        }
    }
}

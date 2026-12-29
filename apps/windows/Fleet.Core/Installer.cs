// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using System.Diagnostics;
using System.Globalization;
using System.Runtime.InteropServices;
using System.Text;

namespace Fleet.Core;

/// <summary>One line that the helper prints.</summary>
public sealed class InstallerLine
{
    public string? Stage { get; set; }
    public InstallerResult? Result { get; set; }
    public AppRelease? App { get; set; }
    public string? Error { get; set; }
}

public sealed class InstallerResult
{
    public string Path { get; set => field = value ?? ""; } = "";
    /// <summary>What was changed so that new terminals find it, or why that was not possible.</summary>
    public string? Terminal { get; set; }
    public string? TerminalError { get; set; }
}

/// <summary>The newest version of this app.</summary>
public sealed class AppRelease
{
    public string Version { get; set => field = value ?? ""; } = "";
    public bool Available { get; set; }
}

/// <summary>
/// The small program next to the app that installs fleet and updates the app.
/// It checks what it downloads with fleet's own update code, both signatures
/// included.
/// </summary>
public sealed class Installer(string program)
{
    public const string FileName = "fleet-setup.exe";
    /// <summary>The same by hand, in PowerShell. It finds out by itself which processor there is.</summary>
    public const string Command = "irm https://fleet.cenvero.org/install.ps1 | iex";
    /// <summary>Where Install and the command put it, as PowerShell writes it.</summary>
    public const string Place = @"~\.local\bin\fleet.exe";
    /// <summary>Which of the versions for Windows is fetched.</summary>
    public static string Processor => RuntimeInformation.OSArchitecture == Architecture.Arm64 ? "ARM processor" : "x64 processor";

    /// <summary>The one that comes with the app, or null.</summary>
    public static Installer? Bundled(string folder)
    {
        var program = Path.Combine(folder, FileName);
        return File.Exists(program) ? new Installer(program) : null;
    }

    /// <summary>The step a stage belongs to: download, verify, install.</summary>
    public static int Step(string stage) => stage switch { "download" => 0, "verify" => 1, _ => 2 };

    /// <summary>Installs the release of fleet that fits this version of the app, and has new terminals find it.</summary>
    public async Task<InstallerResult> Install(string app, Action<string> stage, CancellationToken stop = default) =>
        (await Run(["install", "--terminal", "--for", app], stage, stop)).Result ?? throw new ControllerProblem(ProblemKind.Failed, "The installation ended without a result.");

    /// <summary>Whether there is a newer version of this app. State is a private folder that remembers the newest list of releases seen.</summary>
    public Task<AppRelease> CheckApp(string current, string state, CancellationToken stop = default) =>
        App(["app-check", "--current", current, "--state", state], state, _ => { }, stop);

    /// <summary>Puts the newest version of this app beside the one in folder, checked and ready. The running one is not touched.</summary>
    public Task<AppRelease> UpdateApp(string current, string state, string folder, Action<string> stage, CancellationToken stop = default) =>
        App(["app-update", "--current", current, "--state", state, "--app", folder], state, stage, stop);

    /// <summary>Which version waits beside the one in folder. An error when it is not exactly what UpdateApp has put there.</summary>
    public Task<AppRelease> ReadyApp(string folder, string state, CancellationToken stop = default) =>
        App(["app-ready", "--app", folder, "--state", state], state, _ => { }, stop);

    /// <summary>
    /// Has the version that is ready take the place of the one in folder as
    /// soon as this process has ended. A program cannot replace the folder it
    /// runs from, so a copy of the helper does it from the private folder work.
    /// </summary>
    public void FinishApp(string folder, string state, string work, string? start)
    {
        Directory.CreateDirectory(work);
        var copy = Path.Combine(work, FileName);
        File.Copy(program, copy);
        List<string> arguments = ["app-finish", "--app", folder, "--state", state, "--pid", Environment.ProcessId.ToString(CultureInfo.InvariantCulture)];
        if (start is not null) arguments.AddRange(["--start", start]);
        using var process = Process.Start(new ProcessStartInfo(copy, arguments) { UseShellExecute = false, CreateNoWindow = true, WorkingDirectory = work });
    }

    private async Task<AppRelease> App(string[] arguments, string state, Action<string> stage, CancellationToken stop)
    {
        Directory.CreateDirectory(state);
        return (await Run(arguments, stage, stop)).App ?? throw new ControllerProblem(ProblemKind.Failed, "The check ended without a result.");
    }

    private async Task<InstallerLine> Run(string[] arguments, Action<string> stage, CancellationToken stop)
    {
        var start = new ProcessStartInfo(program, arguments)
        {
            UseShellExecute = false, CreateNoWindow = true,
            RedirectStandardInput = true, RedirectStandardOutput = true,
            StandardOutputEncoding = Encoding.UTF8,
        };
        using var process = new Process { StartInfo = start };
        try { process.Start(); }
        catch (Win32Exception problem) { throw new ControllerProblem(ProblemKind.Failed, problem.Message); }
        try
        {
            process.StandardInput.Close();
            var last = await Follow(process.StandardOutput, stage, stop);
            await process.WaitForExitAsync(stop);
            return last;
        }
        finally
        {
            try { if (!process.HasExited) process.Kill(); } catch (Exception problem) when (problem is InvalidOperationException or Win32Exception) { /* it is over already */ }
        }
    }

    /// <summary>Tells about the stages and returns the last line.</summary>
    internal static async Task<InstallerLine> Follow(TextReader output, Action<string> stage, CancellationToken stop)
    {
        var last = new InstallerLine();
        while (await output.ReadLineAsync(stop) is { } text)
        {
            if (Json.Try(text, Json.Default.InstallerLine) is not { } line) continue;
            if (line.Stage is { Length: > 0 } now) stage(now);
            if (line.Error is { Length: > 0 } error) throw new ControllerProblem(ProblemKind.Failed, error);
            last = line;
        }
        return last;
    }
}

/// <summary>The folder the app is in, and the version of it that waits beside it.</summary>
public static class AppFolder
{
    /// <summary>What version.txt in a folder says, or null.</summary>
    public static string? Version(string folder)
    {
        try { return File.ReadAllText(Path.Combine(folder, "version.txt")).Trim() is { Length: > 0 } version ? version : null; }
        catch (Exception problem) when (problem is IOException or UnauthorizedAccessException) { return null; }
    }

    /// <summary>Where an update waits until the app ends.</summary>
    public static string Next(string folder) => folder + ".next";

    /// <summary>
    /// Whether the user may replace the folder: something new has to go beside
    /// it, and what is in it has to go away. Trying is the only sure way to know.
    /// </summary>
    public static bool MayReplace(string folder)
    {
        if (Path.GetDirectoryName(folder) is not { } parent) return false;
        foreach (var place in new[] { parent, folder })
        {
            var probe = Path.Combine(place, ".fleet-probe-" + Guid.NewGuid().ToString("N"));
            try
            {
                Directory.CreateDirectory(probe);
                Directory.Delete(probe);
            }
            catch (Exception problem) when (problem is IOException or UnauthorizedAccessException) { return false; }
        }
        return true;
    }
}

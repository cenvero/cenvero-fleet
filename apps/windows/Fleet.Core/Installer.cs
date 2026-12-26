// SPDX-License-Identifier: AGPL-3.0-or-later

using System.ComponentModel;
using System.Diagnostics;
using System.Text;

namespace Fleet.Core;

/// <summary>One line that the installer prints.</summary>
public sealed class InstallerLine
{
    public string? Stage { get; set; }
    public InstallerResult? Result { get; set; }
    public string? Error { get; set; }
}

public sealed class InstallerResult
{
    public string Path { get; set => field = value ?? ""; } = "";
}

/// <summary>
/// The small program next to the app that installs fleet. It checks the
/// download with fleet's own update code, both signatures included.
/// </summary>
public sealed class Installer(string program)
{
    /// <summary>The one that comes with the app, or null.</summary>
    public static Installer? Bundled(string folder)
    {
        var program = Path.Combine(folder, "fleet-setup.exe");
        return File.Exists(program) ? new Installer(program) : null;
    }

    /// <summary>The step a stage belongs to: download, verify, install.</summary>
    public static int Step(string stage) => stage switch { "download" => 0, "verify" => 1, _ => 2 };

    /// <summary>Installs the current release and returns where it is.</summary>
    public async Task<string> Install(Action<string> stage, CancellationToken stop = default)
    {
        var start = new ProcessStartInfo(program, ["install"])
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
            return await Follow(process.StandardOutput, stage, stop);
        }
        finally
        {
            try { if (!process.HasExited) process.Kill(); } catch (Exception problem) when (problem is InvalidOperationException or Win32Exception) { /* it is over already */ }
        }
    }

    internal static async Task<string> Follow(TextReader output, Action<string> stage, CancellationToken stop)
    {
        while (await output.ReadLineAsync(stop) is { } text)
        {
            if (Json.Try(text, Json.Default.InstallerLine) is not { } line) continue;
            if (line.Stage is { Length: > 0 } now) stage(now);
            if (line.Error is { Length: > 0 } error) throw new ControllerProblem(ProblemKind.Failed, error);
            if (line.Result is { } result) return result.Path;
        }
        throw new ControllerProblem(ProblemKind.Failed, "The installation ended without a result.");
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Diagnostics;
using Fleet.App.Views;
using ActivityKind = Fleet.Core.ActivityKind;

namespace Fleet.App;

/// <summary>
/// Uses the app like a person would, against a real daemon with real agents,
/// on the build machine: scripts/live-test.ps1. Off unless FLEET_LIVE names a folder.
/// </summary>
internal static class LiveTest
{
    private static int failures;
    private static string folder = "";

    public static async void Run(MainWindow window, string output)
    {
        folder = output;
        Snapshots.Stand(window, 1440, 940);
        window.Preferences.Theme = "dark";
        window.ApplyTheme();
        window.Model.StayConnected();
        try { await Use(window); }
        catch (Exception problem) { Check("no error", false, problem.ToString()); }
        Console.WriteLine(failures == 0 ? "live test passed" : $"live test: {failures} problems");
        // Like a person: the terminals are gone, and the app has to end by itself.
        Environment.ExitCode = failures == 0 ? 0 : 1;
        window.Quit();
    }

    private static void Check(string what, bool good, string detail = "")
    {
        if (!good) failures++;
        Console.WriteLine(good ? $"ok   {what}" : $"BAD  {what}: {detail}");
    }

    /// <summary>Waits until something is true.</summary>
    private static async Task Until(string what, Func<bool> good, Func<string> detail, double seconds = 30)
    {
        var watch = Stopwatch.StartNew();
        while (!good() && watch.Elapsed.TotalSeconds < seconds) await Task.Delay(100);
        Check(what, good(), detail());
    }

    private static Task Picture(MainWindow window, string name) => Snapshots.Shoot(window.Handle, Path.Combine(folder, $"live-{name}.png"));

    private static async Task Use(MainWindow window)
    {
        var model = window.Model;
        await Until("a fresh computer asks to be set up", () => model.Setup.Kind == SetupKind.Fresh, () => $"{model.Setup}");
        await Task.Delay(700);
        await Picture(window, "1-fresh");
        model.Continue();
        await Until("set up and connected", () => model.Setup.Kind == SetupKind.Ready && model.Client is not null, () => $"{model.Setup}");
        Check("no servers yet", model.Servers.Count == 0, string.Join(' ', model.Servers.Select(s => s.Name)));
        await Task.Delay(700);
        await Picture(window, "2-empty");

        // The script stops the daemon, which the app has to start again, and adds these from outside.
        string Names() => $"{string.Join(", ", model.Servers.Select(s => $"{s.Name} {s.Health} {s.Cpu} {s.Memory} {s.Disk}"))}, online {model.Online}, {model.Notice?.Text}";
        await Until("servers added elsewhere appear", () => model.Servers.Count == 3, Names, 90);
        await Until("their readings arrive", () => model.Servers.All(s => s is { Cpu: not null, Memory: not null, Disk: not null }), Names, 60);
        await Until("tags make groups", () => model.Groups.Order().SequenceEqual(["Production", "Staging"]), () => string.Join(' ', model.Groups));
        Check("connected again after the restart", model.Online && model.Setup.Kind == SetupKind.Ready);
        await Task.Delay(700);
        await Picture(window, "3-fleet");
        if (model.Client is not { } client || model.Servers.Count == 0) return;
        var name = model.Servers[0].Name;

        window.Go("run");
        var runner = model.Runner;
        string Answers() => $"{runner.Phase}, {string.Join(" | ", runner.Answers.Select(a => $"{string.Join(',', a.Servers)} {a.Status} {a.Output}"))}, {model.Notice?.Text}";
        runner.Aim(model.Servers.Select(s => s.Name));
        runner.Command = "echo same";
        runner.Run(_ => Task.FromResult(true));
        await Until("a command on all servers ends", () => runner.Phase == Phase.Done, Answers);
        Check("equal answers are one group", runner.Answers is [{ Servers.Count: 3, Output: "same" }], Answers());
        // The script gives each agent another value.
        runner.Command = "echo %FLEET_LIVE_NAME%";
        runner.Run(_ => Task.FromResult(true));
        await Until("a second command starts afresh", () => runner.Ran == runner.Command && runner.Phase == Phase.Done, Answers);
        Check("different answers are kept apart", runner.Answers.Count == 3 && runner.Answers.All(a => a.Servers is [var server] && (a.Output == server || model.Server(server) is { IsWindows: false })), Answers());
        await Task.Delay(500);
        await Picture(window, "4-run");

        window.Open(name);
        await Until("the server's page opens", () => window.Page is ServerPage { IsLoaded: true }, () => $"{window.Page}");
        var page = (ServerPage)window.Page!;
        await UseCommands(page, name);
        await Task.Delay(700);
        await Picture(window, "5-server");
        await UseServices(window, client, name);
        await UseFiles(model, client, name);
        await UseTerminal(window);

        // The app's own update asks the real server.
        window.Go("settings");
        window.Updater.Check();
        await Until("the check for a new app ends", () => !window.Updater.Working, () => window.Updater.Text, 60);
        Console.WriteLine($"note the check says: {window.Updater.Phase}, {window.Updater.Text}");
        await Task.Delay(500);
        await Picture(window, "9-settings");
        using (var tray = new Tray(window.Handle))
        {
            Check("Windows takes the icon for the notification area", tray.IsThere);
            tray.Show("Fleet: One server needs you", true);
        }
        var notifier = new Notifier();
        notifier.Start();
        Console.WriteLine($"note notifications work in this session: {notifier.Works}");
        if (notifier.Works) { notifier.Tell("db-01 needs you", "A <b>test</b> & more", "db-01", "live"); await Task.Delay(1500); }
        notifier.Stop();

        window.Go("activity");
        await Until("what happened is in the history", () => model.Past.Events.Any(e => e.Kind == ActivityKind.Exec), () => string.Join(", ", model.Past.Events.Select(e => e.Title)));
        await Task.Delay(700);
        await Picture(window, "6-activity");
        window.Go("playbooks");
        await Task.Delay(700);
        await Picture(window, "7-playbooks");

        // One agent dies.
        window.Go("home");
        if (Environment.GetEnvironmentVariable("FLEET_LIVE_PIDS") is not { } pids || !int.TryParse(File.ReadLines(pids).LastOrDefault(), out var pid)) { Check("the agents' process ids are known", false); return; }
        Process.GetProcessById(pid).Kill();
        await Until("a dead server is noticed", () => model.Servers.Any(s => s.Health == Health.Offline), Names, 90);
        await Until("and it is what the page is about", () => model.Headline().Title == "One server needs you", () => model.Headline().Title);
        await Task.Delay(700);
        await Picture(window, "8-offline");
    }

    /// <summary>Only a Linux server has a shell; the script starts one where it can.</summary>
    private static async Task UseTerminal(MainWindow window)
    {
        var name = window.Model.Servers.FirstOrDefault(s => !s.IsWindows)?.Name;
        if (Environment.GetEnvironmentVariable("FLEET_LIVE_LINUX") is not { Length: > 0 }) { Console.WriteLine("skip the terminal: there is no Linux server"); return; }
        Check("there is a Linux server", name is not null);
        if (name is null) return;
        window.TerminalFocus = true;
        window.Open(name);
        await Until("a Linux server has a terminal", () => window.Page is ServerPage { Terminal: not null }, () => $"{window.Page}");
        if ((window.Page as ServerPage)?.Terminal is not { } terminal) return;
        var (columns, rows) = await terminal.Size().WaitAsync(TimeSpan.FromSeconds(30));
        var screen = "";
        async Task Shows(string what, string text)
        {
            var watch = Stopwatch.StartNew();
            while (!(screen = await terminal.Screen()).Contains(text, StringComparison.Ordinal) && watch.Elapsed.TotalSeconds < 30) await Task.Delay(200);
            Check(what, screen.Contains(text, StringComparison.Ordinal), $"{columns}x{rows}, {terminal.EndedBecause}\n{screen.Trim()}");
        }
        await Shows("the terminal shows a prompt", "#");
        terminal.Type("echo \"answer-$((40+2))-$(stty size | tr ' ' x)\"\r");
        await Shows("typing in the terminal works", "answer-42-");
        await Shows("the shell knows the size of the terminal", $"answer-42-{rows}x{columns}");
        await Task.Delay(500);
        await Picture(window, "5c-terminal");
        terminal.Type("exit\r");
        await Until("the end of the shell is noticed", () => terminal.EndedBecause is not null, () => screen);
    }

    private static async Task UseCommands(ServerPage page, string name)
    {
        await Until("a Windows server takes single commands", () => page.Command is not null, () => "");
        if (page.Command is not { } panel) return;
        panel.Enter("echo %FLEET_LIVE_NAME%");
        await Until("a command on the server's page answers", () => panel.LastOutput == name, () => panel.LastOutput);
    }

    /// <summary>These agents run on Windows, which has no services for fleet: the page has to say so.</summary>
    private static async Task UseServices(MainWindow window, FleetClient client, string name)
    {
        (window.Page as ServerPage)?.Choose(1);
        await Task.Delay(1500);
        await Picture(window, "5b-services");
        try { Check("services are listed, or it is said why not", await client.Services(name) is { Live: true } or { Error.Length: > 0 }); }
        catch (FleetError problem) { Check("services are listed, or it is said why not", problem.Message.Length > 0); }
    }

    private static async Task UseFiles(AppModel model, FleetClient client, string name)
    {
        var place = Directory.CreateTempSubdirectory("fleet live ü ").FullName;
        var listed = (await client.Places()).Servers.Find(p => p.Name == name);
        Check("the server says how its paths look", listed is { PathStyle: "windows" }, $"{listed?.PathStyle} {listed?.InitialRoot} {listed?.BrowseRoot}");
        var style = new PathStyle(listed?.PathStyle == "windows");
        await client.MakeFolder(name, place, "a & b");
        var folder = style.Child(place, "a & b");
        var bytes = Enumerable.Range(0, 3_000_000).Select(i => (byte)(i * 31)).ToArray();
        var source = Path.Combine(place, "from.bin");
        await File.WriteAllBytesAsync(source, bytes);
        await model.Transfer(await client.Copy("", source, name, style.Child(folder, "copy 1.bin"), isFolder: false));
        Check("a file arrives whole", File.Exists(Path.Combine(folder, "copy 1.bin")) && (await File.ReadAllBytesAsync(Path.Combine(folder, "copy 1.bin"))).AsSpan().SequenceEqual(bytes));
        await client.Rename(name, style.Child(folder, "copy 1.bin"), "copy 2.bin");
        var entries = (await client.Folder(name, folder)).Entries;
        Check("the folder lists it", entries is [{ Name: "copy 2.bin", Size: 3_000_000 }], string.Join(' ', entries.Select(e => e.Name)));
        await client.Delete(name, folder, isFolder: true);
        Check("a deleted folder is gone", !Directory.Exists(folder));
        try { await client.Delete(name, style.Child(place, "nothing"), isFolder: false); Check("a mistake is reported", false); }
        catch (FleetError error) { Check("a mistake is reported", error is { Message.Length: > 0, Code: not "internal" }, $"{error.Code} {error.Message}"); }
        Directory.Delete(place, recursive: true);
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Diagnostics;
using Microsoft.UI.Dispatching;
using Microsoft.Windows.AppLifecycle;

namespace Fleet.App;

/// <summary>
/// The installer starts the app with one of these: --quit asks the open one to end, and --forget
/// takes away what the app has told Windows about itself.
/// </summary>
internal static class Program
{
    private const string Quit = "--quit", Forget = "--forget";

    /// <summary>For --quit: 0 when no app was open, 2 when it has ended, 1 when it is still open.</summary>
    [STAThread]
    private static int Main(string[] arguments)
    {
        // Programs started from here, the daemon among them, must not keep the app's folder in
        // use: an update could not replace it.
        Environment.CurrentDirectory = Environment.GetFolderPath(Environment.SpecialFolder.UserProfile);
        WinRT.ComWrappersSupport.InitializeComWrappers();
        if (arguments.Contains(Forget)) { Notifier.Forget(); return 0; }
        var quit = arguments.Contains(Quit);
        // Pictures and tests run next to an app that is open; everything else only once.
        if (quit || !Script.Active)
        {
            var first = AppInstance.FindOrRegisterForKey("main");
            if (!first.IsCurrent)
            {
                var activation = AppInstance.GetCurrent().GetActivatedEventArgs();
                Task.Run(async () => await first.RedirectActivationToAsync(activation)).Wait(TimeSpan.FromSeconds(10));
                return quit ? Ended(first.ProcessId) : 0;
            }
        }
        if (quit) return 0;
        Application.Start(start =>
        {
            SynchronizationContext.SetSynchronizationContext(new DispatcherQueueSynchronizationContext(DispatcherQueue.GetForCurrentThread()));
            _ = new App();
        });
        // A test that has found something says so with it.
        return Environment.ExitCode;
    }

    /// <summary>Whether somebody has started the app only to have this one end.</summary>
    public static bool WantsEnd(AppActivationArguments? activation) =>
        activation?.Data is Windows.ApplicationModel.Activation.ILaunchActivatedEventArgs launch && launch.Arguments.EndsWith(" " + Quit, StringComparison.Ordinal);

    /// <summary>It may have to ask about changes that are not saved, so it gets a minute.</summary>
    private static int Ended(uint app)
    {
        try
        {
            using var process = Process.GetProcessById((int)app);
            return process.WaitForExit(TimeSpan.FromMinutes(1)) ? 2 : 1;
        }
        catch (ArgumentException) { return 2; }
    }
}

/// <summary>What a script asked for through the environment.</summary>
internal static class Script
{
    public static string? Snapshots { get; } = Environment.GetEnvironmentVariable("FLEET_SNAPSHOTS") is { Length: > 0 } folder ? folder : null;
    public static string? Live { get; } = Environment.GetEnvironmentVariable("FLEET_LIVE") is { Length: > 0 } folder ? folder : null;
    /// <summary>The file the update test writes to; see scripts/update-test.ps1.</summary>
    public static string? Update { get; } = Environment.GetEnvironmentVariable("FLEET_UPDATE_TEST") is { Length: > 0 } file ? file : null;
    public static bool Active => Snapshots is not null || Live is not null || Update is not null;
    public static bool Demo { get; } = Snapshots is not null || Environment.GetCommandLineArgs().Contains("--demo");
}

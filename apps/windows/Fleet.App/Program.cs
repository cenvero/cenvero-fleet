// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Dispatching;
using Microsoft.Windows.AppLifecycle;

namespace Fleet.App;

internal static class Program
{
    [STAThread]
    private static void Main()
    {
        // Programs started from here, the daemon among them, must not keep the app's folder in
        // use: an update could not replace it.
        Environment.CurrentDirectory = Environment.GetFolderPath(Environment.SpecialFolder.UserProfile);
        WinRT.ComWrappersSupport.InitializeComWrappers();
        // Pictures and tests run next to an app that is open; everything else only once.
        if (!Script.Active)
        {
            var first = AppInstance.FindOrRegisterForKey("main");
            if (!first.IsCurrent)
            {
                var activation = AppInstance.GetCurrent().GetActivatedEventArgs();
                Task.Run(async () => await first.RedirectActivationToAsync(activation)).Wait(TimeSpan.FromSeconds(10));
                return;
            }
        }
        Application.Start(start =>
        {
            SynchronizationContext.SetSynchronizationContext(new DispatcherQueueSynchronizationContext(DispatcherQueue.GetForCurrentThread()));
            _ = new App();
        });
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

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.Windows.AppLifecycle;
using Microsoft.Windows.AppNotifications;

namespace Fleet.App;

public sealed partial class App : Application
{
    private MainWindow? window;

    public App()
    {
        UnhandledException += (_, args) =>
        {
            Log.Write(Script.Active ? $"unexpected, {Snapshots.Scene}, {args.Message}" : "unexpected", args.Exception);
            if (Script.Active) Native.End(1);
            // A problem in one place should not take the terminals of all others with it.
            args.Handled = window is not null;
        };
        InitializeComponent();
        if (Script.Active)
        {
            // Windows says only "unspecified error" when a style names something that does not exist.
            DebugSettings.IsXamlResourceReferenceTracingEnabled = true;
            DebugSettings.XamlResourceReferenceFailed += (_, args) => Console.WriteLine($"BAD  {args.Message}");
        }
        // Theme.xaml has colors for high contrast; without this Windows puts boxes behind all text.
        HighContrastAdjustment = ApplicationHighContrastAdjustment.None;
    }

    protected override void OnLaunched(LaunchActivatedEventArgs args)
    {
        try
        {
            window = new MainWindow();
            if (Script.Snapshots is { } folder) Snapshots.Take(window, folder);
            else if (Script.Live is { } live) LiveTest.Run(window, live);
            else if (Script.Update is { } file) UpdateTest(window, file);
        }
        catch (Exception problem)
        {
            Log.Write("start", problem);
            Native.End(1);
            return;
        }
        if (Script.Active) return;
        FileWork.CleanUp();
        window.Start();
        Open(AppInstance.GetCurrent().GetActivatedEventArgs());
        AppInstance.GetCurrent().Activated += (_, again) => window.DispatcherQueue.TryEnqueue(() =>
        {
            if (Program.WantsEnd(again)) { window.MakeRoom(); return; }
            window.Reveal();
            Open(again);
        });
    }

    /// <summary>The first version finds the one beside it and restarts; the second one says that it is there.</summary>
    private static async void UpdateTest(MainWindow window, string file)
    {
        window.Activate();
        await Task.Delay(1500);
        await window.Updater.Resume();
        File.AppendAllText(file, $"{Updater.InFolder} {window.Updater.Phase}\n");
        if (window.Updater.Phase == UpdatePhase.Installed) window.Restart(); else window.Quit();
    }

    /// <summary>Started by a click on a notification.</summary>
    private void Open(AppActivationArguments? args)
    {
        if (args?.Data is AppNotificationActivatedEventArgs note && Notifier.Server(note) is { Length: > 0 } server) window?.Open(server);
    }
}

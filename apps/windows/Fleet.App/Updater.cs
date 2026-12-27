// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Reflection;

namespace Fleet.App;

public enum UpdatePhase { Idle, Checking, Current, Available, Updating, Installed, Failed }

/// <summary>Keeps this app current. Fleet itself updates apart from it.</summary>
public sealed partial class Updater : Observable
{
    /// <summary>The folder the app runs from, without the separator at its end.</summary>
    private static readonly string Folder = Path.TrimEndingDirectorySeparator(AppContext.BaseDirectory);
    private static readonly string State = Path.Combine(Preferences.Folder, "updates");
    private static readonly string Work = Path.Combine(Preferences.Folder, "finish");
    private readonly Preferences preferences;
    private string detail = "";

    public Updater(Preferences preferences) => this.preferences = preferences;

    public static string Current { get; } = Assembly.GetExecutingAssembly().GetCustomAttribute<AssemblyInformationalVersionAttribute>()?.InformationalVersion ?? "0";
    /// <summary>For the update test: which version's folder this is.</summary>
    internal static string? InFolder => AppFolder.Version(Folder);

    public UpdatePhase Phase { get; private set; }
    public bool Working => Phase is UpdatePhase.Checking or UpdatePhase.Updating;
    public bool HasNews => Phase is UpdatePhase.Available or UpdatePhase.Installed;
    public string Text => Phase switch
    {
        UpdatePhase.Checking => "Looking for a new version",
        UpdatePhase.Current => "The app is up to date",
        UpdatePhase.Available => $"Version {detail} is ready to install",
        UpdatePhase.Updating => detail,
        UpdatePhase.Installed => "The new version starts the next time you open the app",
        UpdatePhase.Failed => detail,
        _ => "",
    };

    /// <summary>What the helper said, for engineers.</summary>
    public string Details { get; private set; } = "";

    private void Go(UpdatePhase phase, string text = "", string details = "")
    {
        (Phase, detail, Details) = (phase, text, details);
        Tell("");
    }

    /// <summary>
    /// Finds an update that was made ready and not finished, such as when the computer was
    /// switched off. Others may be able to put a folder there too, so only the one that was
    /// checked counts.
    /// </summary>
    internal async Task Resume()
    {
        if (!Directory.Exists(AppFolder.Next(Folder)) || Installer.Bundled(Folder) is not { } helper) return;
        Go(UpdatePhase.Checking);
        try
        {
            var waiting = await helper.ReadyApp(Folder, State);
            Go(waiting.Available && waiting.Version != Current ? UpdatePhase.Installed : UpdatePhase.Idle);
        }
        catch (Exception problem)
        {
            Log.Write("waiting update", problem);
            Go(UpdatePhase.Failed, "The update beside the app is not the one Fleet has checked, so it is not used. It has to be fetched again.", problem.Message);
        }
    }

    /// <summary>Looks once a day, without a word when there is nothing or no network.</summary>
    public async void Watch()
    {
        Clean();
        await Resume();
        while (true)
        {
            if (!Working && !HasNews && DateTimeOffset.Now - preferences.LastUpdateCheck > TimeSpan.FromDays(1) && Installer.Bundled(Folder) is { } helper)
            {
                try
                {
                    var release = await helper.CheckApp(Current, State);
                    preferences.LastUpdateCheck = DateTimeOffset.Now;
                    preferences.Save();
                    if (release.Available && !Working) Go(UpdatePhase.Available, release.Version.TrimStart('v'));
                }
                catch (Exception problem) { Log.Write("daily check", problem); }
            }
            await Task.Delay(TimeSpan.FromHours(1));
        }
    }

    public async void Check()
    {
        if (Working) return;
        if (Installer.Bundled(Folder) is not { } helper) { Go(UpdatePhase.Failed, "This copy of the app has no updater. Download the app again."); return; }
        Go(UpdatePhase.Checking);
        try
        {
            var release = await helper.CheckApp(Current, State);
            if (release.Available) Go(UpdatePhase.Available, release.Version.TrimStart('v')); else Go(UpdatePhase.Current);
        }
        catch (Exception problem) { Go(UpdatePhase.Failed, Wording.UpdateProblem(problem.Message), problem.Message); }
    }

    public async void Update()
    {
        if (Working || Installer.Bundled(Folder) is not { } helper) return;
        if (!AppFolder.MayReplace(Folder))
        {
            Go(UpdatePhase.Failed, $"You may not change the folder this app is in: {Folder}. Update it the way it was installed, or move the app to a folder of your own.");
            return;
        }
        Go(UpdatePhase.Updating, "Downloading");
        try
        {
            await helper.UpdateApp(Current, State, Folder, stage => Go(UpdatePhase.Updating, Installer.Step(stage) switch { 0 => "Downloading", 1 => "Checking both signatures", _ => "Putting it in place" }));
            Go(UpdatePhase.Installed);
        }
        catch (Exception problem) { Go(UpdatePhase.Failed, Wording.UpdateProblem(problem.Message), problem.Message); }
    }

    /// <summary>While the app ends: lets the new version take its place, and starts it when that was asked for.</summary>
    public void Finish(bool restart)
    {
        if (Phase != UpdatePhase.Installed || Installer.Bundled(Folder) is not { } helper) return;
        try { helper.FinishApp(Folder, State, Path.Combine(Work, Guid.NewGuid().ToString("N")), restart ? Environment.ProcessPath : null); }
        catch (Exception problem) { Log.Write("update", problem); }
    }

    /// <summary>The copies of the helper that earlier updates left behind.</summary>
    private static void Clean()
    {
        try { if (Directory.Exists(Work)) Directory.Delete(Work, recursive: true); }
        catch (Exception problem) when (problem is IOException or UnauthorizedAccessException) { /* one still runs; the next start tries again */ }
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.Windows.AppNotifications;
using Microsoft.Windows.AppNotifications.Builder;
using Registry = Microsoft.Win32.Registry;

namespace Fleet.App;

/// <summary>Tells the user about new problems while they look at something else.</summary>
internal sealed class Notifier
{
    /// <summary>What was already there when the app connected is on the screen, not news.</summary>
    private HashSet<string>? known;
    private bool works;
    public bool Works => works;

    /// <summary>The user clicked a notification; the text is a server, "run:" and a playbook run, or empty. Comes on any thread.</summary>
    public event Action<string>? Opened;

    public void Start()
    {
        try
        {
            if (!AppNotificationManager.IsSupported()) return;
            var manager = AppNotificationManager.Default;
            manager.NotificationInvoked += (_, args) => Opened?.Invoke(Server(args));
            manager.Register("Fleet", new Uri(Path.Combine(AppContext.BaseDirectory, "Assets", "Fleet.png")));
            works = true;
        }
        catch (Exception problem) { Log.Write("notifications", problem); }
    }

    public void Stop()
    {
        if (!works) return;
        try { AppNotificationManager.Default.Unregister(); } catch (Exception problem) { Log.Write("notifications", problem); }
    }

    /// <summary>Takes away everything that Windows has noted about the notifications of this copy of the app.</summary>
    public static void Forget()
    {
        const string apps = @"Software\Classes\AppUserModelId\";
        var place = apps + Environment.ProcessPath!.Replace('\\', '.');
        try
        {
            using var key = Registry.CurrentUser.OpenSubKey(place);
            if (key?.GetValue("NotificationGUID") is not string { Length: 38 } id) return;
            using var registered = Registry.CurrentUser.OpenSubKey(apps + id);
            var starter = registered?.GetValue("CustomActivator") as string;
            try { AppNotificationManager.Default.UnregisterAll(); }
            finally
            {
                // It does nothing for an administrator, and leaves some of it for everybody.
                if (starter is { Length: 38 }) Registry.CurrentUser.DeleteSubKeyTree(@"Software\Classes\CLSID\" + starter, throwOnMissingSubKey: false);
                Registry.CurrentUser.DeleteSubKeyTree(apps + id, throwOnMissingSubKey: false);
                Registry.CurrentUser.DeleteSubKeyTree(@"Software\Microsoft\Windows\CurrentVersion\Notifications\Settings\" + id, throwOnMissingSubKey: false);
                Registry.CurrentUser.DeleteSubKeyTree(place, throwOnMissingSubKey: false);
            }
        }
        catch (Exception problem) { Log.Write("notifications", problem); }
    }

    public static string Server(AppNotificationActivatedEventArgs args) => args.Arguments.TryGetValue("server", out var server) ? server : "";

    public void Look(IReadOnlyList<Insight> insights, bool inFront, bool wanted)
    {
        var now = insights.Select(i => i.Id).ToHashSet();
        var before = known;
        known = now;
        if (before is null || !works) return;
        foreach (var over in before.Except(now)) Remove(over);
        if (inFront || !wanted) return;
        foreach (var insight in insights) if (!before.Contains(insight.Id) && Target(insight) is { Length: > 0 } target) Tell(insight.Title, insight.Detail, target, insight.Id);
    }

    /// <summary>Where a notification leads. What leads nowhere is not worth one.</summary>
    private static string Target(Insight insight) => insight.Kind == InsightKind.Question ? "run:" + insight.Steps[0].Run : insight.Server;

    public void Tell(string title, string text, string server = "", string id = "")
    {
        if (!works) return;
        try
        {
            // The builder writes the XML, so nothing a server says can become a part of it.
            var note = new AppNotificationBuilder().AddArgument("server", server).AddText(title).AddText(text).BuildNotification();
            if (id.Length > 0) note.Tag = Tag(id);
            AppNotificationManager.Default.Show(note);
        }
        catch (Exception problem) { Log.Write("notifications", problem); }
    }

    private static async void Remove(string id)
    {
        try { await AppNotificationManager.Default.RemoveByTagAsync(Tag(id)); } catch (Exception problem) { Log.Write("notifications", problem); }
    }

    /// <summary>Tags are limited to 64 characters.</summary>
    private static string Tag(string id) => id.Length <= 64 ? id : Convert.ToHexString(System.Security.Cryptography.SHA256.HashData(System.Text.Encoding.UTF8.GetBytes(id)))[..64];
}

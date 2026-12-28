// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json;
using System.Text.Json.Serialization;

namespace Fleet.App;

/// <summary>What the app itself remembers. Nothing about servers, and never a secret.</summary>
public sealed class Preferences
{
    public static string Folder { get; } = Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData), "Fleet", "App");
    private static string File => Path.Combine(Folder, "settings.json");

    /// <summary>Tell the user about new problems while the window is not in front.</summary>
    public bool Notify { get; set; } = true;
    /// <summary>Closing the window leaves the app in the notification area.</summary>
    public bool StayInTray { get; set; } = true;
    /// <summary>Whether the user has been told about that once.</summary>
    public bool ToldAboutTray { get; set; }
    /// <summary>"system", "light" or "dark".</summary>
    public string Theme { get; set; } = "system";
    /// <summary>When the app last looked for a new version of itself.</summary>
    public DateTimeOffset LastUpdateCheck { get; set; }
    /// <summary>What the user wants to be reminded of later: an insight, and until when it is quiet.</summary>
    public Dictionary<string, DateTimeOffset> Later { get; set; } = [];
    /// <summary>Which playbooks were looked at last: "fleet" or "ansible".</summary>
    public string Playbooks { get; set; } = "fleet";
    /// <summary>Whether the details stand beside the list.</summary>
    public bool Details { get; set; } = true;
    /// <summary>What was suggested on the first page and is not wanted.</summary>
    public List<string> HintsGone { get; set; } = [];
    /// <summary>Whether what happened lately stands beside the overview.</summary>
    public bool OverviewMore { get; set; }
    /// <summary>Whether everything about a server stands beside its summary.</summary>
    public bool ServerMore { get; set; }
    /// <summary>Whether the servers are shown with bars, their last day and their updates.</summary>
    public bool WholeServers { get; set; }
    /// <summary>Whether the activity begins with how busy every server was.</summary>
    public bool ActivityLoad { get; set; }
    /// <summary>Whether what belongs to the server stands beside its terminal.</summary>
    public bool TerminalAbout { get; set; }
    /// <summary>How large everything is, from 0.85 to 1.4.</summary>
    public double Zoom { get; set; } = 1;
    /// <summary>Columns of the servers that somebody has shown or hidden.</summary>
    public Dictionary<string, bool> Columns { get; set; } = [];
    /// <summary>Whether the servers are shown as what they are made of instead of how they are.</summary>
    public bool Machines { get; set; }
    /// <summary>The servers whose floating terminal stays in front of all windows.</summary>
    public List<string> InFront { get; set; } = [];
    /// <summary>The two servers that were shown side by side last.</summary>
    public string[]? Pair { get; set; }
    /// <summary>How files are shown: "details", "list" or "icons".</summary>
    public string FilesView { get; set; } = "details";
    public FileColumn FilesBy { get; set; } = FileColumn.Name;
    public bool FilesDown { get; set; }
    /// <summary>Whether files are shown that a server hides.</summary>
    public bool FilesHidden { get; set; }
    /// <summary>Whether what is in a file is shown beside the list.</summary>
    public bool FilesPreview { get; set; }
    /// <summary>How wide the columns of the files are: date, type and size, and the name when somebody has set it.</summary>
    public double[]? FilesColumns { get; set; }
    /// <summary>When the window was last left.</summary>
    public DateTimeOffset? Looked { get; set; }
    public int[]? Window { get; set; }
    public bool Maximized { get; set; }

    [JsonIgnore]
    public ElementTheme ElementTheme => Theme switch { "light" => ElementTheme.Light, "dark" => ElementTheme.Dark, _ => ElementTheme.Default };

    public static Preferences Load()
    {
        try { return JsonSerializer.Deserialize(System.IO.File.ReadAllText(File), PreferencesJson.Default.Preferences) ?? new(); }
        catch (Exception problem) when (problem is IOException or UnauthorizedAccessException or JsonException) { return new(); }
    }

    public void Save()
    {
        try
        {
            Directory.CreateDirectory(Folder);
            System.IO.File.WriteAllText(File + ".new", JsonSerializer.Serialize(this, PreferencesJson.Default.Preferences));
            System.IO.File.Move(File + ".new", File, overwrite: true);
        }
        catch (Exception problem) when (problem is IOException or UnauthorizedAccessException) { /* then it forgets */ }
    }
}

[JsonSourceGenerationOptions(WriteIndented = true)]
[JsonSerializable(typeof(Preferences))]
internal sealed partial class PreferencesJson : JsonSerializerContext;

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App;

/// <summary>Problems of the app itself, for whoever looks into them. Standard output is only read by scripts.</summary>
internal static class Log
{
    public static void Write(string what, Exception problem)
    {
        var text = $"{DateTimeOffset.Now:u} {what}: {problem}";
        Console.WriteLine(text);
        try
        {
            Directory.CreateDirectory(Preferences.Folder);
            var file = new FileInfo(Path.Combine(Preferences.Folder, "app.log"));
            if (file is { Exists: true, Length: > 1 << 20 }) file.Delete();
            File.AppendAllText(file.FullName, text + Environment.NewLine);
        }
        catch (Exception refused) when (refused is IOException or UnauthorizedAccessException) { /* nowhere to write to */ }
    }
}

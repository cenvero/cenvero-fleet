// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.Core;

/// <summary>
/// A text file while it is changed. A field of Windows has its own ends of lines, so what the file
/// had is remembered and put back: nothing changes but what somebody has typed.
/// </summary>
public sealed class TextEdit
{
    private readonly string end = "\n";
    private readonly bool marked;

    public TextEdit(string content)
    {
        marked = content.StartsWith('\uFEFF');
        if (marked) content = content[1..];
        int all = content.Count(c => c == '\n'), windows = 0;
        for (var at = content.IndexOf("\r\n", StringComparison.Ordinal); at >= 0; at = content.IndexOf("\r\n", at + 2, StringComparison.Ordinal)) windows++;
        var alone = content.Count(c => c == '\r') - windows;
        if (windows > 0 && windows == all) end = "\r\n";
        IsMixed = alone > 0 || windows > 0 && windows != all;
        Shown = content.Replace("\r\n", "\n", StringComparison.Ordinal).Replace('\n', '\r');
    }

    /// <summary>As the field takes it.</summary>
    public string Shown { get; }
    /// <summary>Its lines end in more than one way. Saving would change lines nobody has touched.</summary>
    public bool IsMixed { get; }
    /// <summary>The field shows all of it. It can drop characters it does not know, which would be lost.</summary>
    public bool Fits(string field) => Even(field) == Shown;
    public bool IsChanged(string field) => Even(field) != Shown;
    /// <summary>The content of the file with what was typed.</summary>
    public string Back(string field) => (marked ? "\uFEFF" : "") + Even(field).Replace("\r", end, StringComparison.Ordinal);

    private static string Even(string field) => field.Replace("\r\n", "\r", StringComparison.Ordinal).Replace('\n', '\r');
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Globalization;

namespace Fleet.Core;

/// <summary>
/// The files of this computer and of every server; "" is this computer. The daemon has them, and
/// the demo a few that are made up.
/// </summary>
public interface IFiles
{
    Task<Api.Places> Places(CancellationToken stop = default);
    Task<Api.Folder> Folder(string server, string path, bool hidden = false, CancellationToken stop = default);
    /// <summary>The beginning of a file as text.</summary>
    Task<Api.Preview> Preview(string server, string path, CancellationToken stop = default);
    /// <summary>A picture as it is in its file.</summary>
    Task<byte[]> Picture(string server, string path, CancellationToken stop = default);
    Task<Api.TextFile> ReadText(string server, string path, CancellationToken stop = default);
    Task WriteText(string server, string path, string content, string read, bool inPlace = false);
    Task MakeFolder(string server, string folder, string name);
    Task MakeFile(string server, string folder, string name);
    Task Rename(string server, string path, string name);
    /// <summary>To another folder of the same place. It never goes over something that is there.</summary>
    Task Relocate(string server, string from, string to);
    Task Delete(string server, string path, bool isFolder);
    Task Compress(string server, string folder, IEnumerable<string> names, string archive, string format);
    Task Unpack(string server, string path);
    /// <summary>Who may do what with it, as three or four digits such as 644.</summary>
    Task SetMode(string server, string path, string mode);
    /// <summary>Begins to copy or to move from one place to another, and answers what to follow it by.</summary>
    Task<string> Copy(string fromServer, string fromPath, string toServer, string toPath, bool isFolder, bool moves = false);
    /// <summary>Follows it to its end, and throws when it did not get there.</summary>
    Task Follow(string transfer, Action<Api.Transfer> each, CancellationToken stop = default);
    Task CancelTransfer(string transfer);
    /// <summary>Brings something into a file or a folder of this computer that is not there yet.</summary>
    Task<string> Fetch(string server, string path, bool isFolder, string target);
}

/// <summary>Names a file can have, and which one it gets when another has it already.</summary>
public static class FileNames
{
    private static readonly string[] Double = [".tar.gz", ".tar.bz2", ".tar.xz", ".tar.zst"];
    private static readonly HashSet<string> Reserved = new(["CON", "PRN", "AUX", "NUL", .. Enumerable.Range(1, 9).SelectMany(n => (string[])[$"COM{n}", $"LPT{n}"])], StringComparer.OrdinalIgnoreCase);
    public const string Forbidden = "\\/:*?\"<>|";

    /// <summary>What comes before the ending, and the ending with its dot. A folder has none, and neither has ".env".</summary>
    public static (string Stem, string Ending) Split(string name, bool isFolder)
    {
        if (isFolder) return (name, "");
        var ending = Double.FirstOrDefault(d => name.Length > d.Length && name.EndsWith(d, StringComparison.OrdinalIgnoreCase));
        var at = ending is null ? name.LastIndexOf('.') : name.Length - ending.Length;
        return at <= 0 ? (name, "") : (name[..at], name[at..]);
    }

    /// <summary>The first of "a (2).txt", "a (3).txt" that nobody has; the name itself when it is free.</summary>
    public static string Free(string name, bool isFolder, IReadOnlySet<string> taken)
    {
        if (!taken.Contains(name)) return name;
        var (stem, ending) = Split(name, isFolder);
        var from = 2;
        // "a (2).txt" becomes "a (3).txt" and not "a (2) (2).txt".
        if (stem.EndsWith(')') && stem.LastIndexOf(" (", StringComparison.Ordinal) is > 0 and var at && int.TryParse(stem[(at + 2)..^1], NumberStyles.None, CultureInfo.InvariantCulture, out var had) && had is > 0 and < 100_000) (stem, from) = (stem[..at], had + 1);
        for (var i = from; ; i++) if ($"{stem} ({i}){ending}" is var free && !taken.Contains(free)) return free;
    }

    /// <summary>A copy beside its original: "a - Copy.txt", then "a - Copy (2).txt".</summary>
    public static string Beside(string name, bool isFolder, IReadOnlySet<string> taken)
    {
        var (stem, ending) = Split(name, isFolder);
        return Free($"{stem} - Copy{ending}", isFolder, taken);
    }

    /// <summary>What is wrong with a name in a place, as a sentence; null when it can be had.</summary>
    public static string? Problem(string name, PathStyle style)
    {
        if (name.Trim().Length == 0) return "Type a name";
        if (name is "." or "..") return "This name is taken by the system";
        if (!style.Windows) return name.Contains('/') || name.Contains('\\') ? "A name can’t contain a slash" : name.Any(char.IsControl) ? "A name can’t contain characters that can’t be seen" : null;
        if (name.IndexOfAny([.. Forbidden]) >= 0 || name.Any(c => c < ' ')) return "A file name can’t contain any of these characters: \\ / : * ? \" < > |";
        if (name[^1] is '.' or ' ') return "A name can’t end with a dot or a space";
        return Reserved.Contains(name.Split('.')[0]) ? "This name is taken by the system" : null;
    }

    /// <summary>
    /// A name for the eyes: what can't be seen in it, or turns the order of the letters around, is
    /// written out.
    /// </summary>
    public static string Shown(string name) => name.Any(Hides) ? string.Concat(name.Select(c => Hides(c) ? $"\\u{(int)c:x4}" : c.ToString())) : name;
    private static bool Hides(char c) => char.IsControl(c) || c is '\u061c' or '\u200b' or '\u200e' or '\u200f' or (>= '\u2028' and <= '\u202e') or (>= '\u2060' and <= '\u206f') or '\ufeff';

    /// <summary>A name this computer can have, for something from a server.</summary>
    public static string Here(string name)
    {
        var good = string.Concat(name.Select(c => c < ' ' || Forbidden.Contains(c) ? '_' : c)).TrimEnd('.', ' ');
        return good.Length == 0 ? "file" : Reserved.Contains(good.Split('.')[0]) ? "_" + good : good;
    }

    /// <summary>Whether something is a program or can be one, so that opening it does more than show it.</summary>
    public static bool Runs(string name) => Split(name, false).Ending.ToLowerInvariant() is ".exe" or ".com" or ".bat" or ".cmd" or ".ps1" or ".msi" or ".msix" or ".appx" or ".msc" or ".scr" or ".cpl" or ".vbs" or ".vbe" or ".js" or ".jse" or ".wsf" or ".wsh" or ".hta" or ".reg" or ".lnk" or ".url" or ".pif" or ".jar" or ".py" or ".scf" or ".application" or ".gadget" or ".inf" or ".chm" or ".iso" or ".img" or ".vhd" or ".vhdx" or ".library-ms" or ".search-ms" or ".searchconnector-ms"
        or ".msp" or ".mst" or ".msixbundle" or ".appxbundle" or ".appinstaller" or ".appref-ms" or ".settingcontent-ms" or ".diagcab" or ".website" or ".theme" or ".themepack" or ".deskthemepack" or ".rdp" or ".grp" or ".job"
        or ".psm1" or ".psd1" or ".ps1xml" or ".cdxml" or ".pyw" or ".pyc" or ".pyz" or ".pyzw" or ".rb" or ".pl" or ".vb" or ".ws" or ".wsc" or ".sct" or ".shb" or ".shs" or ".xbap" or ".sys" or ".dll" or ".ocx" or ".jnlp"
        or ".xll" or ".xla" or ".xlam" or ".xlsm" or ".xltm" or ".xlsb" or ".docm" or ".dotm" or ".pptm" or ".potm" or ".ppam" or ".ppsm" or ".sldm" or ".accdb" or ".accde" or ".mdb" or ".mde" or ".slk" or ".iqy" or ".one";
}

public enum FileColumn { Name, Date, Type, Size }

/// <summary>By what a folder is sorted. Folders are always above files, and numbers in names count as numbers.</summary>
public sealed record FileOrder(FileColumn By, bool IsDown)
{
    private static StringComparer Names { get; } = StringComparer.Create(CultureInfo.CurrentCulture, CompareOptions.IgnoreCase | CompareOptions.NumericOrdering);

    /// <summary>A click on a column: the same one the other way round, another one from where one wants to begin with it.</summary>
    public FileOrder Click(FileColumn column) => column == By ? this with { IsDown = !IsDown } : new(column, column is FileColumn.Date or FileColumn.Size);

    public List<T> Sort<T>(IEnumerable<T> items, Func<T, FileEntry> entry, Func<T, string> type)
    {
        int Compare(T a, T b)
        {
            FileEntry x = entry(a), y = entry(b);
            if (x.IsFolder != y.IsFolder) return x.IsFolder ? -1 : 1;
            var way = By switch
            {
                FileColumn.Date => Nullable.Compare(x.At, y.At), FileColumn.Size => x.IsFolder ? 0 : x.Size.CompareTo(y.Size), FileColumn.Type => string.Compare(type(a), type(b), StringComparison.CurrentCultureIgnoreCase), _ => 0,
            };
            if (way != 0) return IsDown ? -way : way;
            way = Names.Compare(x.Name, y.Name);
            if (way == 0) way = string.CompareOrdinal(x.Name, y.Name);
            return By == FileColumn.Name && IsDown ? -way : way;
        }
        List<T> sorted = [.. items];
        sorted.Sort(Compare);
        return sorted;
    }
}

/// <summary>Typing jumps to a name: letters soon after each other are its beginning, the same one again goes to the next.</summary>
public static class TypeAhead
{
    public static int Find(IReadOnlyList<string> names, int current, string typed)
    {
        if (names.Count == 0 || typed.Length == 0) return -1;
        var isSame = typed.All(c => char.ToLowerInvariant(c) == char.ToLowerInvariant(typed[0]));
        var wanted = isSame ? typed[..1] : typed;
        // A longer beginning can still be the one that is chosen now.
        var from = isSame ? current + 1 : Math.Max(current, 0);
        for (var i = 0; i < names.Count; i++) if (names[(from + i) % names.Count].StartsWith(wanted, StringComparison.CurrentCultureIgnoreCase)) return (from + i) % names.Count;
        return -1;
    }
}

/// <summary>Where the items of a view are: line after line, or column after column.</summary>
public readonly record struct FileGrid(double Width, double Height, int PerLine, bool IsAcross)
{
    /// <summary>Which of them a frame touches.</summary>
    public List<int> In(double left, double top, double right, double bottom, int count)
    {
        List<int> found = [];
        if (Width <= 0 || Height <= 0 || PerLine <= 0 || right < 0 || bottom < 0) return found;
        int firstX = (int)Math.Max(0, left / Width), lastX = (int)(right / Width), firstY = (int)Math.Max(0, top / Height), lastY = (int)(bottom / Height);
        var (lines, places) = IsAcross ? ((firstX, lastX), (firstY, lastY)) : ((firstY, lastY), (firstX, lastX));
        for (var line = lines.Item1; line <= lines.Item2 && line * (long)PerLine < count; line++)
            for (var place = places.Item1; place <= Math.Min(places.Item2, PerLine - 1); place++)
                if (line * PerLine + place is var at && at < count) found.Add(at);
        found.Sort();
        return found;
    }
}

/// <summary>Who may read, change and run a file on a server that is not a Windows one.</summary>
public readonly record struct FileRights(uint Mode)
{
    // The numbers of the daemon keep these three somewhere else than chmod does.
    private const uint SetUser = 1 << 23, SetGroup = 1 << 22, Sticky = 1 << 20;

    /// <summary>Who: 0 the owner, 1 the group, 2 everybody else. What: 0 read, 1 change, 2 run.</summary>
    public bool this[int who, int what] => (Mode & Bit(who, what)) != 0;
    public FileRights With(int who, int what, bool may) => new(may ? Mode | Bit(who, what) : Mode & ~Bit(who, what));
    private static uint Bit(int who, int what) => 1u << (8 - who * 3 - what);

    /// <summary>As chmod takes it, with all that the ticks do not show.</summary>
    public string Octal
    {
        get
        {
            var special = ((Mode & SetUser) != 0 ? 4 : 0) + ((Mode & SetGroup) != 0 ? 2 : 0) + ((Mode & Sticky) != 0 ? 1 : 0);
            var plain = Convert.ToString(Mode & 0x1FF, 8).PadLeft(3, '0');
            return special > 0 ? $"{special}{plain}" : plain;
        }
    }

    public override string ToString()
    {
        var rights = this;
        return string.Concat(Enumerable.Range(0, 9).Select(i => rights[i / 3, i % 3] ? "rwx"[i % 3] : '-'));
    }
}

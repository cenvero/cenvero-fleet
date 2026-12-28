// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Runtime.InteropServices.WindowsRuntime;
using System.Runtime.InteropServices;
using Microsoft.UI.Xaml.Media;
using Microsoft.UI.Xaml.Media.Imaging;

namespace Fleet.App.Controls;

/// <summary>
/// The icons and the words that Windows itself has for files, folders and drives. Of what is on a
/// server only the ending of its name is asked for, and nothing on this PC is opened for it.
/// </summary>
internal static class ShellIcons
{
    private const uint SystemIndex = 0x4000, ByAttributes = 0x10, WithType = 0x400, WithName = 0x200, ByPlace = 0x8, FolderAttribute = 0x10, FileAttribute = 0x80;
    public static readonly Guid Computer = new("0AC0837C-BBF8-452A-850D-79D08E667CA7"), Desktop = new("B4BFCC3A-DB2C-424C-B029-7FE99A87C641"), Documents = new("FDD39AD0-238F-46AF-ADB4-6C85480369C7"), Downloads = new("374DE290-123F-4565-9164-39C4925E467B");
    /// <summary>What stands for a server and for a drive.</summary>
    public const int Server = 15, Drive = 8;

    private static readonly Dictionary<string, (int Index, string Type)> known = [];
    private static readonly Dictionary<(int Index, int Size, bool IsLink), ImageSource> made = [];

    private static string Kind(string name, bool isFolder)
    {
        if (isFolder) return "/";
        var at = name.LastIndexOf('.');
        var ending = at < 0 ? "" : name[at..].ToLowerInvariant();
        // What a server calls an ending can be anything.
        return ending.Length is > 1 and < 24 && ending[1..].All(c => char.IsAsciiLetterOrDigit(c) || c is '_' or '-' or '+') ? ending : ".";
    }

    private static unsafe (int Index, string Type) Of(string name, bool isFolder)
    {
        var kind = Kind(name, isFolder);
        if (known.TryGetValue(kind, out var one)) return one;
        Native.FileInfo info;
        var found = Native.FileInfoOf(kind == "/" ? "folder" : kind == "." ? "file" : "file" + kind, isFolder ? FolderAttribute : FileAttribute, &info, (uint)sizeof(Native.FileInfo), SystemIndex | ByAttributes | WithType);
        var type = MemoryMarshal.CreateReadOnlySpanFromNullTerminated((char*)&info.TypeName).ToString();
        return known[kind] = found == 0 ? (0, isFolder ? "File folder" : "File") : (info.Index, type);
    }

    /// <summary>"Text Document" and the like, in the language of the system.</summary>
    public static string Type(FileEntry entry) => entry.IsLink ? "Link" : Of(entry.Name, entry.IsFolder).Type;

    /// <summary>The icon for a file or a folder, as large as asked for and drawn for this scale.</summary>
    public static ImageSource? For(string name, bool isFolder, bool isLink, double size, double scale) => Draw(Of(name, isFolder).Index, size, scale, isLink);

    /// <summary>A folder of this PC that has an icon and a name of its own.</summary>
    public static unsafe (ImageSource? Icon, string Name) Place(Guid folder, double size, double scale)
    {
        if (Native.SHGetKnownFolderIDList(folder, 0, 0, out var place) != 0) return (For("", true, false, size, scale), "");
        Native.FileInfo info;
        var found = Native.FileInfoOf(place, 0, &info, (uint)sizeof(Native.FileInfo), ByPlace | SystemIndex | WithName);
        Marshal.FreeCoTaskMem(place);
        return found == 0 ? (For("", true, false, size, scale), "") : (Draw(info.Index, size, scale), MemoryMarshal.CreateReadOnlySpanFromNullTerminated((char*)&info.DisplayName).ToString());
    }

    /// <summary>A drive of this PC, with the name it has.</summary>
    public static unsafe (ImageSource? Icon, string Name) Disk(string root, double size, double scale)
    {
        Native.FileInfo info;
        return Native.FileInfoOf(root, 0, &info, (uint)sizeof(Native.FileInfo), SystemIndex | WithName) == 0 ? (Stock(Drive, size, scale), root) : (Draw(info.Index, size, scale), MemoryMarshal.CreateReadOnlySpanFromNullTerminated((char*)&info.DisplayName).ToString());
    }

    public static unsafe ImageSource? Stock(int which, double size, double scale)
    {
        Native.StockIcon info;
        info.Size = (uint)sizeof(Native.StockIcon);
        return Native.SHGetStockIconInfo(which, SystemIndex, &info) == 0 ? Draw(info.Index, size, scale) : null;
    }

    /// <summary>
    /// The system keeps each icon in a few sizes. The next larger one is taken, which on a screen
    /// with the scale of the system is exactly the right one.
    /// </summary>
    private static unsafe ImageSource? Draw(int index, double size, double scale, bool isLink = false)
    {
        var wanted = (int)Math.Round(size * scale);
        if (made.TryGetValue((index, wanted, isLink), out var there)) return there;
        nint images = 0;
        var side = 0;
        foreach (var list in new[] { 1, 0, 2, 4 })
        {
            if (Native.SHGetImageList(list, new("46EB5926-582E-4017-9FDF-E8998DAA0950"), out var one) != 0) continue;
            if (!Native.ImageList_GetIconSize(one, out var width, out _)) continue;
            (images, side) = (one, width);
            if (width >= wanted) break;
        }
        if (images == 0) return null;
        var overlay = isLink && Native.IconOverlay(null, 0x0FFFFFFE) is > 0 and var at ? (uint)at << 8 : 0;
        var icon = Native.ImageList_GetIcon(images, index, 1 | overlay);
        if (icon == 0) return null;
        var picture = new WriteableBitmap(side, side);
        var context = Native.CreateCompatibleDC(0);
        var header = new Native.BitmapHeader { Size = (uint)sizeof(Native.BitmapHeader), Width = side, Height = -side, Planes = 1, BitCount = 32 };
        var bitmap = Native.CreateDIBSection(context, &header, 0, out var bits, 0, 0);
        var before = Native.SelectObject(context, bitmap);
        var points = new byte[side * side * 4];
        if (Native.DrawIconEx(context, 0, 0, icon, side, side, 0, 0, 3)) Marshal.Copy(bits, points, 0, points.Length);
        // Icons from before there was transparency have none anywhere.
        if (!points.Where((_, i) => i % 4 == 3).Any(a => a != 0)) for (var i = 0; i < points.Length; i += 4) if (points[i] + points[i + 1] + points[i + 2] > 0) points[i + 3] = 255;
        Native.SelectObject(context, before);
        Native.DeleteObject(bitmap);
        Native.DeleteDC(context);
        Native.DestroyIcon(icon);
        points.CopyTo(picture.PixelBuffer);
        picture.Invalidate();
        return made[(index, wanted, isLink)] = picture;
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Runtime.CompilerServices;
using System.Runtime.InteropServices;

namespace Fleet.App;

/// <summary>The few functions of Windows that the Windows App SDK has nothing for.</summary>
internal static unsafe partial class Native
{
    public const uint CallbackMessage = 0x8001, RightClick = 0x007B, Select = 0x0400, KeySelect = 0x0401;

    [StructLayout(LayoutKind.Sequential)]
    public struct Point { public int X, Y; }

    [StructLayout(LayoutKind.Sequential)]
    public struct Rect { public int Left, Top, Right, Bottom; }

    [StructLayout(LayoutKind.Sequential)]
    public struct IconData
    {
        public uint Size;
        public nint Window;
        public uint Id, Flags, Callback;
        public nint Icon;
        public Tip Tip;
        public uint State, StateMask;
        public Info Info;
        public uint Version;
        public Title Title;
        public uint InfoFlags;
        public Guid Guid;
        public nint BalloonIcon;
    }
    [InlineArray(128)] public struct Tip { private char first; }
    [InlineArray(256)] public struct Info { private char first; }
    [InlineArray(64)] public struct Title { private char first; }

    [LibraryImport("kernel32")]
    private static partial nint GetCurrentProcess();
    [LibraryImport("kernel32")]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static partial bool TerminateProcess(nint process, uint status);

    /// <summary>Ends the app now, whatever its windows and the browser in them are doing.</summary>
    public static void End(int status)
    {
        Console.Out.Flush();
        TerminateProcess(GetCurrentProcess(), (uint)status);
    }

    [LibraryImport("shell32", EntryPoint = "Shell_NotifyIconW")]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static partial bool NotifyIcon(uint message, IconData* data);

    [LibraryImport("comctl32")]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static partial bool SetWindowSubclass(nint window, delegate* unmanaged[Stdcall]<nint, uint, nuint, nint, nuint, nuint, nint> procedure, nuint id, nuint data);
    [LibraryImport("comctl32")]
    public static partial nint DefSubclassProc(nint window, uint message, nuint w, nint l);

    [LibraryImport("user32", EntryPoint = "RegisterWindowMessageW", StringMarshalling = StringMarshalling.Utf16)]
    public static partial uint RegisterWindowMessage(string name);
    [LibraryImport("user32", EntryPoint = "LoadImageW", StringMarshalling = StringMarshalling.Utf16)]
    public static partial nint LoadImage(nint instance, string name, uint type, int width, int height, uint load);
    [LibraryImport("user32")]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static partial bool DestroyIcon(nint icon);
    [LibraryImport("user32")]
    public static partial int GetSystemMetricsForDpi(int index, uint dpi);
    [LibraryImport("user32")]
    public static partial int GetSystemMetrics(int index);
    [LibraryImport("user32")]
    public static partial nint WindowFromPoint(Point at);
    [LibraryImport("user32")]
    public static partial nint GetAncestor(nint window, uint which);
    [LibraryImport("user32")]
    public static partial uint GetDpiForWindow(nint window);
    [LibraryImport("user32")]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static partial bool SetForegroundWindow(nint window);
    [LibraryImport("user32")]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static partial bool GetCursorPos(out Point point);

    [LibraryImport("user32")]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static partial bool MessageBeep(uint kind);

    [LibraryImport("user32")]
    public static partial nint CreatePopupMenu();
    [LibraryImport("user32", EntryPoint = "AppendMenuW", StringMarshalling = StringMarshalling.Utf16)]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static partial bool AppendMenu(nint menu, uint flags, nuint id, string? text);
    [LibraryImport("user32")]
    public static partial int TrackPopupMenuEx(nint menu, uint flags, int x, int y, nint window, nint parameters);
    [LibraryImport("user32")]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static partial bool DestroyMenu(nint menu);

    // For the tests with the keyboard and the mouse.
    [LibraryImport("user32")]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static partial bool SetCursorPos(int x, int y);
    [LibraryImport("user32", EntryPoint = "mouse_event")]
    public static partial void Mouse(uint flags, int x, int y, uint data, nuint extra);
    [LibraryImport("user32")]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static partial bool ClientToScreen(nint window, ref Point point);
    [LibraryImport("user32", EntryPoint = "keybd_event")]
    public static partial void Key(byte key, byte scan, uint flags, nuint extra);

    // The icons and words the system has for files.
    [StructLayout(LayoutKind.Sequential)]
    public struct FileInfo
    {
        public nint Icon;
        public int Index;
        public uint Attributes;
        public LongName DisplayName;
        public TypeName TypeName;
    }
    [InlineArray(260)] public struct LongName { private char first; }
    [InlineArray(80)] public struct TypeName { private char first; }

    [LibraryImport("shell32", EntryPoint = "SHGetFileInfoW", StringMarshalling = StringMarshalling.Utf16)]
    public static partial nint FileInfoOf(string path, uint attributes, FileInfo* info, uint size, uint flags);
    [LibraryImport("shell32", EntryPoint = "SHGetFileInfoW")]
    public static partial nint FileInfoOf(nint place, uint attributes, FileInfo* info, uint size, uint flags);
    [LibraryImport("shell32")]
    public static partial int SHGetKnownFolderIDList(in Guid folder, uint flags, nint token, out nint place);
    [LibraryImport("shell32")]
    public static partial int SHGetImageList(int list, in Guid type, out nint images);
    [LibraryImport("shell32", EntryPoint = "SHGetIconOverlayIndexW", StringMarshalling = StringMarshalling.Utf16)]
    public static partial int IconOverlay(string? path, int icon);
    [StructLayout(LayoutKind.Sequential)]
    public struct StockIcon
    {
        public uint Size;
        public nint Icon;
        public int Index, IconIndex;
        public LongName Path;
    }
    [LibraryImport("shell32")]
    public static partial int SHGetStockIconInfo(int which, uint flags, StockIcon* info);
    [LibraryImport("comctl32")]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static partial bool ImageList_GetIconSize(nint images, out int width, out int height);
    [LibraryImport("comctl32")]
    public static partial nint ImageList_GetIcon(nint images, int index, uint flags);
    [LibraryImport("user32")]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static partial bool DrawIconEx(nint context, int x, int y, nint icon, int width, int height, uint step, nint brush, uint flags);

    // For the pictures of the screens.
    [LibraryImport("dwmapi")]
    public static partial int DwmGetWindowAttribute(nint window, uint attribute, out Rect value, uint size);
    [LibraryImport("user32.dll")]
    public static partial uint GetGuiResources(nint process, uint kind);
    [LibraryImport("user32")]
    public static partial nint GetDC(nint window);
    [LibraryImport("user32")]
    public static partial int ReleaseDC(nint window, nint context);
    [LibraryImport("gdi32")]
    public static partial nint CreateCompatibleDC(nint context);
    [LibraryImport("gdi32")]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static partial bool DeleteDC(nint context);
    [LibraryImport("gdi32")]
    public static partial nint SelectObject(nint context, nint item);
    [LibraryImport("gdi32")]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static partial bool DeleteObject(nint item);
    [LibraryImport("gdi32")]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static partial bool BitBlt(nint to, int x, int y, int width, int height, nint from, int fromX, int fromY, uint how);
    [LibraryImport("gdi32")]
    public static partial nint CreateDIBSection(nint context, BitmapHeader* header, uint usage, out nint bits, nint section, uint offset);

    [StructLayout(LayoutKind.Sequential)]
    public struct BitmapHeader
    {
        public uint Size;
        public int Width, Height;
        public ushort Planes, BitCount;
        public uint Compression, ImageSize;
        public int XPerMeter, YPerMeter;
        public uint Used, Important;
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Runtime.InteropServices;

namespace Fleet.App;

/// <summary>The icon in the notification area. It turns red when a server needs somebody.</summary>
internal sealed unsafe class Tray : IDisposable
{
    private const uint Add = 0, Modify = 1, Remove = 2, SetVersion = 4;
    private const uint HasMessage = 1, HasIcon = 2, HasTip = 4, ShowTip = 0x80;
    private static Tray? current;
    private static uint taskbarCreated;
    private readonly nint window;
    private nint icon;
    private string text = "Fleet";
    private bool alarm;

    /// <summary>Whether Windows has taken the icon.</summary>
    public bool IsThere { get; private set; }
    public event Action? Clicked;
    public event Action? Open;
    public event Action? Quit;

    public Tray(nint window)
    {
        this.window = window;
        current = this;
        taskbarCreated = Native.RegisterWindowMessage("TaskbarCreated");
        Native.SetWindowSubclass(window, &Procedure, 1, 0);
        Load();
        Put(Add);
    }

    public void Show(string now, bool isAlarm)
    {
        if (now == text && isAlarm == alarm) return;
        text = now;
        if (isAlarm != alarm) { alarm = isAlarm; Load(); }
        Put(Modify);
    }

    public void Dispose()
    {
        Put(Remove);
        if (icon != 0) Native.DestroyIcon(icon);
        icon = 0;
        current = null;
    }

    private void Load()
    {
        var old = icon;
        var dpi = Native.GetDpiForWindow(window);
        int width = Native.GetSystemMetricsForDpi(49, dpi), height = Native.GetSystemMetricsForDpi(50, dpi);
        icon = Native.LoadImage(0, Path.Combine(AppContext.BaseDirectory, "Assets", alarm ? "FleetAlarm.ico" : "Fleet.ico"), 1, width, height, 0x10);
        if (old != 0) Native.DestroyIcon(old);
    }

    private void Put(uint message)
    {
        var data = new Native.IconData { Size = (uint)sizeof(Native.IconData), Window = window, Id = 1, Flags = HasMessage | HasIcon | HasTip | ShowTip, Callback = Native.CallbackMessage, Icon = icon };
        var tip = text.Length > 127 ? text[..127] : text;
        tip.CopyTo(MemoryMarshal.CreateSpan(ref System.Runtime.CompilerServices.Unsafe.As<Native.Tip, char>(ref data.Tip), 128));
        var done = Native.NotifyIcon(message, &data);
        if (message != Add) return;
        IsThere = done;
        data.Version = 4;
        Native.NotifyIcon(SetVersion, &data);
    }

    [UnmanagedCallersOnly(CallConvs = [typeof(System.Runtime.CompilerServices.CallConvStdcall)])]
    private static nint Procedure(nint window, uint message, nuint w, nint l, nuint id, nuint data)
    {
        // An exception must not leave this function: Windows has called it.
        try
        {
            if (current is { } tray && tray.Handle(message, w, l)) return 0;
        }
        catch (Exception problem) { Log.Write("tray", problem); }
        return Native.DefSubclassProc(window, message, w, l);
    }

    private bool Handle(uint message, nuint w, nint l)
    {
        if (message == Native.CallbackMessage)
        {
            switch ((uint)l & 0xFFFF)
            {
                case Native.Select or Native.KeySelect: Clicked?.Invoke(); break;
                case Native.RightClick: Menu((short)(w & 0xFFFF), (short)(w >> 16 & 0xFFFF)); break;
            }
            return true;
        }
        // Explorer was started again and has forgotten all icons.
        if (message == taskbarCreated) Put(Add);
        return false;
    }

    private void Menu(int x, int y)
    {
        var menu = Native.CreatePopupMenu();
        Native.AppendMenu(menu, 0x1000 /* the default, in bold */, 1, "Open Fleet");
        Native.AppendMenu(menu, 0x0800, 0, null);
        Native.AppendMenu(menu, 0, 2, "Quit");
        Native.SetForegroundWindow(window); // else a click elsewhere does not close it
        var choice = Native.TrackPopupMenuEx(menu, 0x0100 /* tell what was chosen */, x, y, window, 0);
        Native.DestroyMenu(menu);
        if (choice == 1) Open?.Invoke();
        if (choice == 2) Quit?.Invoke();
    }
}

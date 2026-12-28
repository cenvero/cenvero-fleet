// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Windows.ApplicationModel.DataTransfer;
using Windows.Storage;

namespace Fleet.App;

/// <summary>
/// What was cut or copied, or is being dragged. The system knows it as files as well, so that other
/// programs can take them: those of this PC as they are, and those of a server are fetched in the
/// moment in which somebody wants them.
/// </summary>
internal static class FileClip
{
    public sealed record Held(string Server, IReadOnlyList<FileEntry> Files, bool IsCut);

    /// <summary>
    /// Only this app marks something so, while it runs. So whatever has it is what was put there last,
    /// and nothing has to be read from the clipboard to know what it is.
    /// </summary>
    internal static string Mark { get; } = $"Fleet.Files.{Environment.ProcessId}";
    private static Held? kept, dragged;

    /// <summary>Something else can be pasted now, or nothing.</summary>
    public static event Action? Changed;
    static FileClip() => Clipboard.ContentChanged += (_, _) => Changed?.Invoke();

    /// <summary>What goes along with the pointer.</summary>
    public static void Drag(DataPackage data, Held held)
    {
        dragged = held;
        Fill(data, held);
    }

    private static void Fill(DataPackage data, Held held)
    {
        data.SetData(Mark, "1");
        // Another program must not think that it can take a file away from a server.
        data.RequestedOperation = held is { IsCut: true, Server.Length: 0 } ? DataPackageOperation.Move : DataPackageOperation.Copy;
        var model = MainWindow.Current.Model;
        var queue = MainWindow.Current.DispatcherQueue;
        Task<List<IStorageItem>>? items = null;
        data.SetDataProvider(StandardDataFormats.StorageItems, request =>
        {
            var wait = request.GetDeferral();
            // It may be asked for more than once, and from anywhere.
            if (!queue.TryEnqueue(async () =>
            {
                try { request.SetData(await (items ??= Items(model, held))); }
                catch (Exception problem) { items = null; if (problem is not OperationCanceledException) model.Report(problem); }
                finally { wait.Complete(); }
            })) wait.Complete();
        });
    }

    private static async Task<List<IStorageItem>> Items(AppModel model, Held held)
    {
        List<(string Path, bool IsFolder)> here = held.Server.Length == 0 && !model.IsDemo ? [.. held.Files.Select(f => (f.Path, f.IsFolder))] : [.. (await model.Moving.Fetch(held.Server, held.Files)).Zip(held.Files, (path, file) => (path, file.IsFolder))];
        List<IStorageItem> items = [];
        foreach (var (path, isFolder) in here) items.Add(isFolder ? await StorageFolder.GetFolderFromPathAsync(path) : await StorageFile.GetFileFromPathAsync(path));
        return items;
    }

    public static void Put(Held held)
    {
        var data = new DataPackage();
        Fill(data, held);
        var before = kept;
        kept = held;
        // What was there is still there when nothing else could be put in its place.
        if (!Set(data)) kept = before;
    }

    public static void Text(string text)
    {
        var data = new DataPackage();
        data.SetText(text);
        Set(data);
    }

    /// <summary>Another program can have the clipboard open just now.</summary>
    private static bool Set(DataPackage data)
    {
        for (var i = 0; ; i++)
        {
            try { Clipboard.SetContent(data); return true; }
            catch (Exception problem) when (problem is System.Runtime.InteropServices.COMException && i < 5) { Thread.Sleep(20 << i); }
            catch (Exception problem) { MainWindow.Current.Model.Report(problem); return false; }
        }
    }

    private static DataPackageView? Now { get { try { return Clipboard.GetContent(); } catch (System.Runtime.InteropServices.COMException) { return null; } } }

    /// <summary>Whether there is something to paste.</summary>
    public static bool IsThere { get { try { return Now is { } view && (view.Contains(Mark) && kept is not null || view.Contains(StandardDataFormats.StorageItems)); } catch (System.Runtime.InteropServices.COMException) { return false; } } }

    /// <summary>What was cut here and not pasted yet, to show it as such.</summary>
    public static Held? Cut => kept is { IsCut: true } held && Now is { } view && view.Contains(Mark) ? held : null;

    /// <summary>What can be pasted now: something of this app, or files of this PC from another program.</summary>
    public static async Task<Held?> Take() => Now is not { } view ? null : view.Contains(Mark) ? kept : await Foreign(view);

    private static async Task<Held?> Foreign(DataPackageView view)
    {
        if (!view.Contains(StandardDataFormats.StorageItems)) return null;
        var files = FileWork.Of((await view.GetStorageItemsAsync()).Select(i => i.Path).Where(p => p.Length > 0));
        return files.Count > 0 ? new("", files, view.RequestedOperation == DataPackageOperation.Move) : null;
    }

    public static bool Has(DataPackageView view) => view.Contains(Mark) || view.Contains(StandardDataFormats.StorageItems);
    /// <summary>What is dragged now, when it is something of this app.</summary>
    public static Held? Dragged(DataPackageView view) => view.Contains(Mark) ? dragged : null;

    /// <summary>
    /// What a drop would do: within a place it moves and between two it copies, unless Ctrl or Shift
    /// says otherwise. What comes from another program is copied. None when it is there already.
    /// </summary>
    public static DataPackageOperation Way(DragEventArgs args, string server, string folder, PathStyle style)
    {
        if (!Has(args.DataView)) return DataPackageOperation.None;
        var held = Dragged(args.DataView);
        var copies = args.Modifiers.HasFlag(Windows.ApplicationModel.DataTransfer.DragDrop.DragDropModifiers.Control);
        var moves = !copies && (args.Modifiers.HasFlag(Windows.ApplicationModel.DataTransfer.DragDrop.DragDropModifiers.Shift) || held is not null && held.Server == server);
        if (held is not null && held.Server == server)
        {
            if (moves && held.Files.All(f => style.IsSame(style.Parent(f.Path), folder))) return DataPackageOperation.None;
            if (held.Files.Any(f => f.IsFolder && style.IsWithin(folder, f.Path))) return DataPackageOperation.None;
        }
        return moves ? DataPackageOperation.Move : DataPackageOperation.Copy;
    }

    /// <summary>Says at the pointer what a drop would do.</summary>
    public static bool Over(DragEventArgs args, string server, string folder, PathStyle style, string name)
    {
        var way = Way(args, server, folder, style);
        args.AcceptedOperation = way;
        args.Handled = true;
        if (way == DataPackageOperation.None) return false;
        args.DragUIOverride.Caption = $"{(way == DataPackageOperation.Move ? "Move" : "Copy")} to {name}";
        return true;
    }

    /// <summary>Does it.</summary>
    public static async void Drop(DragEventArgs args, string server, string folder, PathStyle style)
    {
        args.Handled = true;
        var way = Way(args, server, folder, style);
        if (way == DataPackageOperation.None) return;
        args.AcceptedOperation = way;
        var model = MainWindow.Current.Model;
        Held? held = null;
        var wait = args.GetDeferral();
        try { held = Dragged(args.DataView) ?? await Foreign(args.DataView); }
        catch (Exception problem) { model.Report(problem); }
        finally { wait.Complete(); }
        if (held is not null) await model.Moving.Bring(held.Server, held.Files, server, folder, way == DataPackageOperation.Move);
    }

    /// <summary>What was cut has been moved, so it cannot be pasted again. What somebody has copied or cut meanwhile, here or elsewhere, stays.</summary>
    public static void Done(Held moved)
    {
        if (!ReferenceEquals(kept, moved)) return;
        var isThere = Now is { } view && view.Contains(Mark);
        kept = null;
        if (isThere) try { Clipboard.Clear(); } catch (System.Runtime.InteropServices.COMException) { /* somebody else has it now */ }
        Changed?.Invoke();
    }
}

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

    private const string Mark = "Fleet.Files";
    private sealed record Filled(string Id, Held Held);
    private static Filled? kept, dragged;

    /// <summary>Something else can be pasted now, or nothing.</summary>
    public static event Action? Changed;
    static FileClip() => Clipboard.ContentChanged += (_, _) => Changed?.Invoke();

    /// <summary>What goes along with the pointer.</summary>
    public static void Drag(DataPackage data, Held held) => dragged = Fill(data, held);

    private static Filled Fill(DataPackage data, Held held)
    {
        var id = Guid.NewGuid().ToString("N");
        data.SetData(Mark, id);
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
        return new(id, held);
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
        kept = Fill(data, held);
        Set(data);
    }

    public static void Text(string text)
    {
        var data = new DataPackage();
        data.SetText(text);
        Set(data);
    }

    /// <summary>Another program can have the clipboard open just now.</summary>
    private static void Set(DataPackage data)
    {
        for (var i = 0; ; i++)
        {
            try { Clipboard.SetContent(data); return; }
            catch (Exception problem) when (problem is System.Runtime.InteropServices.COMException && i < 5) { Thread.Sleep(20 << i); }
            catch (Exception problem) { MainWindow.Current.Model.Report(problem); return; }
        }
    }

    private static DataPackageView? Now { get { try { return Clipboard.GetContent(); } catch (System.Runtime.InteropServices.COMException) { return null; } } }

    /// <summary>Whether there is something to paste.</summary>
    public static bool IsThere { get { try { return Now is { } view && (view.Contains(Mark) && kept is not null || view.Contains(StandardDataFormats.StorageItems)); } catch (System.Runtime.InteropServices.COMException) { return false; } } }

    /// <summary>What was cut here and not pasted yet, to show it as such.</summary>
    public static Held? Cut => kept is { Held: { IsCut: true } held } && Now is { } view && view.Contains(Mark) ? held : null;

    public static Task<Held?> Take() => Now is { } view ? Take(view) : Task.FromResult<Held?>(null);

    /// <summary>What a package has in it: something of this app, or files of this PC from another program.</summary>
    public static async Task<Held?> Take(DataPackageView view)
    {
        if (view.Contains(Mark) && await view.GetDataAsync(Mark) is string id && (kept?.Id == id ? kept : dragged?.Id == id ? dragged : null) is { } own) return own.Held;
        if (!view.Contains(StandardDataFormats.StorageItems)) return null;
        var files = FileWork.Of((await view.GetStorageItemsAsync()).Select(i => i.Path).Where(p => p.Length > 0));
        return files.Count > 0 ? new("", files, view.RequestedOperation == DataPackageOperation.Move) : null;
    }

    public static bool Has(DataPackageView view) => view.Contains(Mark) || view.Contains(StandardDataFormats.StorageItems);
    /// <summary>What is dragged now, when it is something of this app.</summary>
    public static Held? Dragged(DataPackageView view) => view.Contains(Mark) ? dragged?.Held : null;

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
        try { held = await Take(args.DataView); }
        catch (Exception problem) { model.Report(problem); }
        finally { wait.Complete(); }
        if (held is not null) await model.Moving.Bring(held.Server, held.Files, server, folder, way == DataPackageOperation.Move);
    }

    /// <summary>What was cut has been moved, so it cannot be pasted again.</summary>
    public static void Done()
    {
        kept = null;
        try { Clipboard.Clear(); } catch (System.Runtime.InteropServices.COMException) { /* somebody else has it now */ }
        Changed?.Invoke();
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Input;
using Microsoft.UI.Xaml.Input;
using Microsoft.Windows.Storage.Pickers;
using Windows.ApplicationModel.DataTransfer;
using Windows.Storage;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>The files of a server, one folder at a time.</summary>
public sealed partial class FilesPanel : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly string server;
    private readonly CancellationToken left;
    private readonly Stack<string> back = new();
    private List<FileEntry> entries = [];
    private PathStyle style = new(false);
    private string path = "/", top = "/";
    private bool started;
    /// <summary>Counts what was asked for, so that a late answer to an earlier question is not shown.</summary>
    private int asked;

    /// <summary>The folder to begin with, when something else has led here.</summary>
    private string? wanted;

    public FilesPanel(string server, CancellationToken left, string? folder)
    {
        (this.server, this.left, wanted) = (server, left, folder);
        InitializeComponent();
        Controls.Spoken.Follow(Files);
        SizeChanged += (_, args) =>
        {
            var wide = args.NewSize.Width >= 500;
            ChangedColumn.Width = new GridLength(wide ? 118 : 0);
            Files.ItemTemplate = (DataTemplate)Resources[wide ? "Wide" : "Narrow"];
        };
        Loaded += (_, _) => { if (!started) { started = true; Start(); } };
        if (server.Length > 0) return;
        // On this PC there is nothing to bring here from this PC.
        DownloadButton.Visibility = UploadButton.Visibility = Visibility.Collapsed;
    }

    /// <summary>The place beside this one, which can take what is chosen here.</summary>
    public FilesPanel? Beside
    {
        get;
        set
        {
            field = value;
            AcrossButton.Visibility = value is null ? Visibility.Collapsed : Visibility.Visible;
            AcrossButton.Content = value is null ? "" : $"Copy to {value.Called}";
            // In half the width there is only room for what one is here for.
            CompressButton.Visibility = value is null ? Visibility.Visible : Visibility.Collapsed;
        }
    }

    private string Called => server.Length > 0 ? server : "this PC";

    /// <summary>What is dragged from one place to the other. It never leaves the app.</summary>
    private sealed record Carried(FilesPanel From, IReadOnlyList<FileEntry> Entries);
    private const string Mark = "fleet.files";

    public static Visibility IfFile(bool isFolder, bool isLink) => isFolder || isLink ? Visibility.Collapsed : Visibility.Visible;
    public static string Size(bool isFolder, long size) => isFolder ? "" : Numbers.Bytes(size);

    /// <summary>What is shown, for the test.</summary>
    internal string Folder => path;

    /// <summary>Goes to a folder from outside.</summary>
    public async void Open(string folder)
    {
        if (started) await Load(folder); else wanted = folder;
    }

    private FleetClient? Client => main.Model.Client;
    private List<FileEntry> Chosen => [.. Files.SelectedItems.OfType<FileEntry>()];

    private async void Start()
    {
        if (main.Model.IsDemo)
        {
            var windows = main.Model.Server(server) is { IsWindows: true };
            (style, path, entries) = (new PathStyle(windows), wanted ?? (windows ? @"C:\inetpub\logs\LogFiles" : "/var/log/postgresql"), [.. windows ? Demo.WindowsFiles : Demo.Files]);
            Show(null);
            if (!windows) Files.SelectRange(new Microsoft.UI.Xaml.Data.ItemIndexRange(0, 5));
            return;
        }
        var start = "/";
        try
        {
            var places = await Client!.Places(left);
            if ((server.Length == 0 ? places.Local : places.Servers.Find(p => p.Name == server)) is { } place)
            {
                style = new PathStyle(place.PathStyle == "windows");
                (start, top) = (place.InitialRoot, place.BrowseRoot);
            }
        }
        catch (Exception problem) when (problem is FleetError or OperationCanceledException) { /* the folder says the same in a moment */ }
        await Load(wanted ?? start);
    }

    /// <summary>Shows a folder, and says whether it is shown now.</summary>
    private async Task<bool> Load(string target, bool remember = true)
    {
        if (Client is not { } client) return false;
        var mine = ++asked;
        Busy.IsActive = true;
        try
        {
            var folder = await client.Folder(server, target, stop: left);
            if (mine != asked) return false;
            var selected = folder.Path == path ? Chosen.Select(f => f.Name).ToHashSet() : [];
            if (folder.Path != path && remember && entries.Count + back.Count > 0) back.Push(path);
            path = folder.Path;
            entries = [.. folder.Entries.Select(e => e.ToEntry(DateTimeOffset.Now)).OrderBy(e => !e.IsFolder).ThenBy(e => e.Name, StringComparer.CurrentCultureIgnoreCase)];
            Show(null);
            foreach (var entry in entries.Where(e => selected.Contains(e.Name))) Files.SelectedItems.Add(entry);
            return true;
        }
        catch (OperationCanceledException) { /* the page was left */ }
        catch (FleetError problem) { if (mine == asked) Show(problem.Message); }
        finally { if (mine == asked) Busy.IsActive = false; }
        return false;
    }

    private void Show(string? problem)
    {
        Files.ItemsSource = problem is null ? entries : null;
        Crumbs.ItemsSource = style.Parts(path).Select(p => p.Name).ToList();
        BackButton.IsEnabled = back.Count > 0;
        Nothing.Visibility = problem is not null || entries.Count == 0 ? Visibility.Visible : Visibility.Collapsed;
        Retry.Visibility = problem is null ? Visibility.Collapsed : Visibility.Visible;
        (NothingTitle.Text, NothingText.Text) = problem is null ? ("Empty folder", "Drop files here to upload them.") : ("This folder can’t be shown", problem);
        Summarize();
    }

    private void Summarize()
    {
        var chosen = Chosen;
        Doing.Visibility = chosen.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        Summary.Text = chosen.Count == 0 ? (entries.Count == 1 ? "1 item" : $"{entries.Count} items")
            : $"{chosen.Count} selected" + (chosen.Exists(f => f.IsFolder) ? "" : $", {Numbers.Bytes(chosen.Sum(f => f.Size))}");
    }

    // Going places

    private void Selected(object sender, SelectionChangedEventArgs args) => Summarize();
    private async void OpenCrumb(BreadcrumbBar sender, BreadcrumbBarItemClickedEventArgs args) => await Load(style.Parts(path)[args.Index].Path);
    private async void GoTop(object sender, RoutedEventArgs args) => await Load(top);
    private async void Reload(object sender, RoutedEventArgs args) => await Load(path);
    private async void GoBack(object sender, RoutedEventArgs args) 
    {
        if (!back.TryPeek(out var last) || !await Load(last, remember: false)) return;
        back.Pop();
        BackButton.IsEnabled = back.Count > 0;
    }
    private void OpenTapped(object sender, DoubleTappedRoutedEventArgs args)
    {
        if ((args.OriginalSource as FrameworkElement)?.DataContext is FileEntry entry) Open(entry);
    }
    private void OpenSelected(object sender, RoutedEventArgs args) { if (Chosen is [var entry]) Open(entry); }

    /// <summary>A folder is shown here, a file in a window of its own. A link leads to either; only the server knows.</summary>
    private async void Open(FileEntry entry)
    {
        if (Client is not { } client) return;
        var isFolder = entry.IsFolder;
        if (entry.IsLink)
        {
            try { await client.Folder(server, entry.Path, stop: left); isFolder = true; }
            catch (OperationCanceledException) { return; }
            catch (FleetError) { /* then it is a file, or leads nowhere, which reading it says */ }
        }
        if (isFolder) { await Load(entry.Path); return; }
        // It may have been changed there.
        if (await main.Read(server, entry)) await Load(path);
    }

    private void Key(object sender, KeyRoutedEventArgs args)
    {
        switch (args.Key)
        {
            case VirtualKey.Enter: OpenSelected(sender, args); break;
            case VirtualKey.Back: GoBack(sender, args); break;
            case VirtualKey.Delete: Delete(sender, args); break;
            case VirtualKey.F2: Rename(sender, args); break;
            case VirtualKey.F5: Reload(sender, args); break;
            case VirtualKey.C when InputKeyboardSource.GetKeyStateForCurrentThread(VirtualKey.Control).HasFlag(global::Windows.UI.Core.CoreVirtualKeyStates.Down): CopyPath(sender, args); break;
            default: return;
        }
        args.Handled = true;
    }

    /// <summary>The menu is about what the pointer is on, or about all that is chosen when that is one of them.</summary>
    private void ShowContext(UIElement sender, ContextRequestedEventArgs args)
    {
        if (Controls.Spoken.Row(args.OriginalSource) is { IsSelected: false, Content: FileEntry entry }) Files.SelectedItem = entry;
        if (Chosen is { Count: > 0 } chosen) Controls.Bars.Open(What(chosen), Files, args);
    }

    /// <summary>What can be done with files.</summary>
    private MenuFlyout What(List<FileEntry> chosen)
    {
        var menu = new MenuFlyout();
        void Add(string text, string glyph, RoutedEventHandler act, bool isThere = true, string key = "")
        {
            if (!isThere) return;
            var item = new MenuFlyoutItem { Text = text, Icon = new FontIcon { Glyph = glyph }, KeyboardAcceleratorTextOverride = key };
            item.Click += act;
            menu.Items.Add(item);
        }
        Add(chosen[0].IsFolder ? "Open" : "Read or change…", "\uE838", OpenSelected, chosen.Count == 1);
        // On this PC there is nothing to bring here from this PC.
        Add("Download", "\uE896", Download, server.Length > 0);
        Add($"Move to {Beside?.Called}", "\uE8DE", MoveAcross, Beside is not null);
        Add("Unpack here", "\uE7B8", Unpack, chosen is [{ IsArchive: true }]);
        Add("Pack into an archive", "\uE7B8", Compress);
        Add("Copy path", "\uE8C8", CopyPath);
        menu.Items.Add(new MenuFlyoutSeparator());
        Add("Rename", "\uE8AC", Rename, chosen.Count == 1, "F2");
        Add("Delete", "\uE74D", Delete, key: "Del");
        return menu;
    }

    // Changing things

    /// <summary>The folder is read again also when something failed half way.</summary>
    private void Change(Func<FleetClient, Task> work)
    {
        if (Client is not { } client) return;
        main.Model.Attempt(async () =>
        {
            try { await work(client); }
            finally { await Load(path); }
        });
    }

    private async void NewFolder(object sender, RoutedEventArgs args)
    {
        if (await main.Ask("New folder", "", "Create") is { } name) Change(client => client.MakeFolder(server, path, name));
    }

    private async void Rename(object sender, RoutedEventArgs args)
    {
        if (Chosen is [var entry] && await main.Ask($"Rename “{entry.Name}”", entry.Name, "Rename") is { } name && name != entry.Name) Change(client => client.Rename(server, entry.Path, name));
    }

    private async void Delete(object sender, RoutedEventArgs args)
    {
        var chosen = Chosen;
        if (chosen.Count == 0) return;
        var title = chosen.Count == 1 ? $"Delete “{chosen[0].Name}”?" : $"Delete {chosen.Count} items?";
        if (await main.Confirm(title, $"There is no recycle bin for files on {Called}. This can’t be undone.", "Delete")) Change(async client => { foreach (var entry in chosen) await client.Delete(server, entry.Path, entry.IsFolder); });
    }

    /// <summary>Fleet packs on this PC. Every Windows has a tar, and none has a zip.</summary>
    internal const string Packs = "tar.gz";

    private void Compress(object sender, RoutedEventArgs args)
    {
        List<string> names = [.. Chosen.Select(f => f.Name)];
        if (names.Count == 0) return;
        Change(client => client.Compress(server, path, names, $"{(names.Count == 1 ? names[0] : "Archive")}.{Packs}", Packs));
    }

    /// <summary>What is in it comes into the folder it is in.</summary>
    private void Unpack(object sender, RoutedEventArgs args) { if (Chosen is [{ IsArchive: true } entry]) Change(client => client.Unpack(server, entry.Path)); }

    private void CopyPath(object sender, RoutedEventArgs args)
    {
        if (Chosen.Count == 0) return;
        var text = new DataPackage();
        text.SetText(string.Join(Environment.NewLine, Chosen.Select(f => f.Path)));
        Clipboard.SetContent(text);
    }

    // Between this computer and the server

    private void Download(object sender, RoutedEventArgs args)
    {
        if (Client is not { } client) return;
        var chosen = Chosen;
        var folder = UserDataPaths.GetDefault().Downloads;
        main.Model.Attempt(async () =>
        {
            foreach (var entry in chosen)
            {
                // Never over a file that is there already, and only a name this computer can have.
                var name = string.Join('_', entry.Name.Split(Path.GetInvalidFileNameChars())).TrimEnd('.', ' ') is { Length: > 0 } good ? good : "file";
                string plain = Path.GetFileNameWithoutExtension(name), kind = Path.GetExtension(name), target = Path.Combine(folder, name);
                for (var n = 1; Path.Exists(target); n++) target = Path.Combine(folder, $"{plain} ({n}){kind}");
                await main.Model.Transfer(await client.Copy(server, entry.Path, "", target, entry.IsFolder));
            }
        }, chosen.Count == 1 ? "Saved to Downloads" : $"{chosen.Count} items saved to Downloads");
    }

    private async void PickFiles(object sender, RoutedEventArgs args)
    {
        var picker = new FileOpenPicker(main.AppWindow.Id) { CommitButtonText = "Upload" };
        picker.FileTypeFilter.Add("*");
        if (await picker.PickMultipleFilesAsync() is { Count: > 0 } files) Upload([.. files.Select(f => f.Path)]);
    }

    private void CopyAcross(object sender, RoutedEventArgs args) => Beside?.Take(this, Chosen);
    private void MoveAcross(object sender, RoutedEventArgs args) => Beside?.Take(this, Chosen, moves: true);

    private void Drag(object sender, DragItemsStartingEventArgs args)
    {
        args.Data.Properties[Mark] = new Carried(this, [.. args.Items.OfType<FileEntry>()]);
        args.Data.RequestedOperation = DataPackageOperation.Copy;
    }

    /// <summary>Copies files of another place into the folder that is shown, or moves them. They go straight from there to here.</summary>
    private async void Take(FilesPanel from, IReadOnlyList<FileEntry> files, bool moves = false)
    {
        if (files.Count == 0 || !await Agreed([.. files.Select(f => f.Name)])) return;
        Change(async client =>
        {
            try { foreach (var file in files) await main.Model.Transfer(await client.Copy(from.server, file.Path, server, style.Child(path, file.Name), file.IsFolder, moves)); }
            finally { if (moves) await from.Load(from.path); }
            main.Model.Notice = new($"{(moves ? "Moved" : "Copied")} to {Called}");
        });
    }

    private async Task<bool> Agreed(IReadOnlyList<string> names)
    {
        var taken = entries.Select(e => e.Name).ToHashSet(style.Windows ? StringComparer.OrdinalIgnoreCase : StringComparer.Ordinal);
        List<string> clashes = [.. names.Where(taken.Contains)];
        return clashes.Count == 0 || await main.Confirm(clashes.Count == 1 ? $"Replace “{clashes[0]}” on {Called}?" : $"Replace {clashes.Count} items on {Called}?", "This folder already has something with the same name.", "Replace");
    }

    private void OverDrop(object sender, DragEventArgs args)
    {
        if (args.DataView.Properties.TryGetValue(Mark, out var carried) && carried is Carried { From: { } from })
        {
            if (from == this) return;
            args.AcceptedOperation = DataPackageOperation.Copy;
            args.DragUIOverride.Caption = $"Copy to {Called}";
            Outside.BorderBrush = Controls.Paint.Brush("InkText3");
            return;
        }
        if (!args.DataView.Contains(StandardDataFormats.StorageItems)) return;
        args.AcceptedOperation = DataPackageOperation.Copy;
        args.DragUIOverride.Caption = $"Copy to {Called}";
        Outside.BorderBrush = Controls.Paint.Brush("InkText3");
    }

    private void NoDrop(object sender, DragEventArgs args) => Outside.ClearValue(Border.BorderBrushProperty);

    private async void Dropped(object sender, DragEventArgs args)
    {
        NoDrop(sender, args);
        if (args.DataView.Properties.TryGetValue(Mark, out var carried) && carried is Carried { From: { } from, Entries: var files }) { if (from != this) Take(from, files); return; }
        if (args.DataView.Contains(StandardDataFormats.StorageItems)) Upload([.. (await args.DataView.GetStorageItemsAsync()).Select(i => i.Path).Where(p => p.Length > 0)]);
    }

    private async void Upload(List<string> files)
    {
        if (!await Agreed([.. files.Select(f => Path.GetFileName(f)!)])) return;
        Change(async client =>
        {
            foreach (var file in files) await main.Model.Transfer(await client.Copy("", file, server, style.Child(path, Path.GetFileName(file)), Directory.Exists(file)));
        });
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Collections.ObjectModel;
using Fleet.App.Views;

namespace Fleet.App;

public sealed partial class AppModel
{
    /// <summary>The files of this PC and of all servers: those of the daemon, or the made-up ones.</summary>
    public IFiles? Files => IsDemo ? DemoFiles.All : Client;
    public FileWork Moving => field ??= new(this);
}

/// <summary>Files that are on their way, one line at the lower edge of the files.</summary>
public sealed partial class FileJob(string title) : Observable
{
    public string Title { get; } = title;
    public double Percent { get; private set => Set(ref field, value); }
    public string More { get; private set => Set(ref field, value); } = "";
    public string StopName => $"Stop: {Title}";
    internal CancellationTokenSource Ends { get; } = new();
    internal IFiles? Files { get; set; }
    internal string? Transfer { get; set; }

    /// <summary>What comes next, of how many.</summary>
    internal void Say(int at, int count, string name, double share, long done = 0, long size = 0)
    {
        Percent = 100.0 * (at + share) / count;
        More = $"{(count > 1 ? $"{at + 1} of {count}, " : "")}{name}{(size > 0 ? $", {Numbers.Bytes(done)} of {Numbers.Bytes(size)}" : "")}";
    }

    public async void Stop()
    {
        Ends.Cancel();
        // What the daemon copies goes on without the app, so that has to be told as well.
        try { if (Transfer is { } id && Files is { } files) await files.CancelTransfer(id); }
        catch (FleetError) { /* it was over already */ }
    }
}

/// <summary>What to do with something whose name is taken.</summary>
public enum Clash { Replace, Both, Skip }

/// <summary>Copies and moves files between all places, and asks where a name is taken.</summary>
public sealed class FileWork(AppModel model)
{
    private Api.Places? places;
    private DateTimeOffset read;

    public ObservableCollection<FileJob> Jobs { get; } = [];
    /// <summary>What is in a folder of a place has changed.</summary>
    public event Action<string, string>? Changed;
    /// <summary>The test answers what a person would be asked.</summary>
    internal Func<FileEntry, FileEntry, int, Task<(Clash, bool)?>>? Asks { get; set; }

    public void Tell(string server, string folder) => Changed?.Invoke(server, folder);

    /// <summary>How the paths of a place look, and where it begins.</summary>
    public async Task<Api.Place> Place(string server, CancellationToken stop = default)
    {
        var files = model.Files ?? throw FleetError.Unreachable();
        if (places is null || DateTimeOffset.Now - read > TimeSpan.FromSeconds(20) || server.Length > 0 && !places.Servers.Exists(p => p.Name == server)) (places, read) = (await files.Places(stop), DateTimeOffset.Now);
        return server.Length == 0 ? places.Local : places.Servers.Find(p => p.Name == server) ?? throw new FleetError(404, "not-found", $"There is no server {server} any more.");
    }

    /// <summary>The same, when it is known already; asks for it otherwise, so that it is the next time.</summary>
    public Api.Place? Known(string server)
    {
        if (places is { } known && (server.Length == 0 ? known.Local : known.Servers.Find(p => p.Name == server)) is { } place) return place;
        model.Attempt(async () => await Place(server));
        return null;
    }

    public static PathStyle Style(Api.Place place) => new(place.PathStyle == "windows");

    /// <summary>Of files of this PC there are only paths, when they come from another program.</summary>
    public static List<FileEntry> Of(IEnumerable<string> paths) =>
    [
        .. paths.Select(path => path.TrimEnd('\\')).Where(path => Path.Exists(path)).Select(path =>
        {
            var isFolder = Directory.Exists(path);
            return new FileEntry(Path.GetFileName(path), path, isFolder, false, isFolder ? 0 : new FileInfo(path).Length, "") { At = File.GetLastWriteTime(path) };
        }),
    ];

    private sealed record Way(FileEntry File, string Name, bool Replaces);

    /// <summary>Brings files into a folder of a place. True when all of them are there.</summary>
    public async Task<bool> Bring(string from, IReadOnlyList<FileEntry> files, string to, string folder, bool moves, Clash? always = null)
    {
        if (files.Count == 0 || model.Files is not { } all) return false;
        FileJob? job = null;
        List<string> wrong = [];
        PathStyle? origin = null;
        try
        {
            var there = await Place(to);
            var style = Style(there);
            origin = Style(await Place(from));
            var isHere = from == to;
            // Into the folder it is in already: a copy gets another name, and moving it there changes nothing.
            if (isHere && moves) files = [.. files.Where(f => !style.IsSame(style.Parent(f.Path), folder))];
            if (files.Count == 0) return true;
            if (isHere && files.FirstOrDefault(f => f.IsFolder && style.IsWithin(folder, f.Path)) is { } loop) throw new FleetError(0, "into-itself", $"“{loop.Shown}” can’t go into itself", "Choose a folder outside of it.");
            var inside = (await all.Folder(to, folder, hidden: true)).Entries.Select(e => e.ToEntry(model.Now)).ToList();
            HashSet<string> taken = new(inside.Select(e => e.Name), there.CaseInsensitive ? StringComparer.OrdinalIgnoreCase : StringComparer.Ordinal);
            var clashes = files.Count(f => taken.Contains(f.Name) && !(isHere && !moves && style.IsSame(style.Parent(f.Path), folder)));
            // Before anything is asked or copied.
            if (!style.Windows) foreach (var file in files) _ = style.Child(folder, file.Name);
            List<Way> ways = [];
            foreach (var file in files)
            {
                // What Windows cannot call a file gets a name it can have.
                var name = style.Windows ? FileNames.Here(file.Name) : file.Name;
                if (!taken.Contains(name)) { taken.Add(name); ways.Add(new(file, name, false)); continue; }
                if (isHere && !moves && style.IsSame(style.Parent(file.Path), folder)) { name = FileNames.Beside(name, file.IsFolder, taken); taken.Add(name); ways.Add(new(file, name, false)); continue; }
                var old = inside.Find(e => string.Equals(e.Name, name, there.CaseInsensitive ? StringComparison.OrdinalIgnoreCase : StringComparison.Ordinal)) ?? file;
                if (always is not { } answer)
                {
                    if (await Ask(file, old, clashes, from, to) is not { } said) return false;
                    answer = said.Item1;
                    if (said.Item2) always = answer;
                }
                clashes--;
                if (answer == Clash.Skip) continue;
                if (answer == Clash.Both) { name = FileNames.Free(name, file.IsFolder, taken); taken.Add(name); }
                else if (old.IsFolder != file.IsFolder) { wrong.Add($"“{file.Shown}” is a {(old.IsFolder ? "folder" : "file")} there"); continue; }
                ways.Add(new(file, name, answer == Clash.Replace));
            }
            if (ways.Count == 0) return wrong.Count == 0;
            var what = ways.Count == 1 ? $"“{ways[0].File.Shown}”" : $"{ways.Count} items";
            job = new($"{(moves ? "Moving" : "Copying")} {what} to {(to.Length > 0 ? to : "this PC")}") { Files = all };
            Jobs.Add(job);
            foreach (var (at, way) in ways.Index())
            {
                job.Ends.Token.ThrowIfCancellationRequested();
                job.Say(at, ways.Count, way.File.Shown, 0);
                try { await One(all, job, from, way, to, style.Child(folder, way.Name), moves, (share, done, size) => job.Say(at, ways.Count, way.File.Shown, share, done, size)); }
                catch (FleetError problem) when (ways.Count > 1 && !problem.IsUnreachable) { wrong.Add($"{way.File.Shown}: {problem.Message}"); }
            }
        }
        catch (OperationCanceledException) { return false; }
        catch (Exception problem) { model.Report(problem); return false; }
        finally
        {
            if (job is not null) Jobs.Remove(job);
            Tell(to, folder);
            if (moves && origin is not null) foreach (var old in files.Select(f => origin.Parent(f.Path)).Distinct()) Tell(from, old);
        }
        if (wrong.Count > 0) model.Notice = new(wrong.Count == 1 ? wrong[0] : $"{wrong.Count} items did not get there", wrong.Count == 1 ? null : string.Join("\n", wrong.Take(4)), IsProblem: true);
        return wrong.Count == 0;
    }

    private static async Task One(IFiles all, FileJob job, string from, Way way, string to, string target, bool moves, Action<double, long, long> each)
    {
        var (file, isHere) = (way.File, from == to);
        if (isHere && moves && !way.Replaces)
        {
            try { await all.Relocate(from, file.Path, target); return; }
            // On another disk of the server it has to be copied.
            catch (FleetError problem) when (problem.Code != "exists" && !problem.IsUnreachable) { }
        }
        // Nothing goes over something by moving in the same place. So it is copied over it first, and only then deleted.
        var deletes = moves && isHere;
        job.Transfer = await all.Copy(from, file.Path, to, target, file.IsFolder, moves && !deletes);
        try { await all.Follow(job.Transfer, t => each(t.Percent / 100, t.BytesDone, t.TotalBytes), job.Ends.Token); }
        finally { job.Transfer = null; }
        if (deletes) await all.Delete(from, file.Path, file.IsFolder);
    }

    private async Task<(Clash, bool)?> Ask(FileEntry file, FileEntry old, int count, string from, string to)
    {
        if (Asks is { } asks) return await asks(file, old, count);
        var dialog = new ClashDialog(file, old, count, from, to);
        await MainWindow.Current.Present(dialog);
        return dialog.Answer is { } answer ? (answer, dialog.ForAll) : null;
    }

    /// <summary>Brings files of a server to a folder of this PC that belongs to nobody else, for another program.</summary>
    public async Task<List<string>> Fetch(string server, IReadOnlyList<FileEntry> files)
    {
        var all = model.Files ?? throw FleetError.Unreachable();
        var folder = Directory.CreateDirectory(Path.Combine(Temporary, Guid.NewGuid().ToString("N"))).FullName;
        var job = new FileJob($"Fetching {(files.Count == 1 ? $"“{files[0].Shown}”" : $"{files.Count} items")} from {server}") { Files = all };
        Jobs.Add(job);
        List<string> here = [];
        try
        {
            HashSet<string> taken = new(StringComparer.OrdinalIgnoreCase);
            foreach (var (at, file) in files.Index())
            {
                var name = FileNames.Free(FileNames.Here(file.Name), file.IsFolder, taken);
                taken.Add(name);
                var target = Path.Combine(folder, name);
                job.Transfer = await all.Fetch(server, file.Path, file.IsFolder, target);
                await all.Follow(job.Transfer, t => job.Say(at, files.Count, file.Shown, t.Percent / 100, t.BytesDone, t.TotalBytes), job.Ends.Token);
                here.Add(target);
            }
            return here;
        }
        finally { Jobs.Remove(job); }
    }

    private static string Temporary => Path.Combine(Path.GetTempPath(), "Fleet files");

    /// <summary>What was fetched for other programs is not needed the next day.</summary>
    public static void CleanUp() => Task.Run(() =>
    {
        try { foreach (var old in new DirectoryInfo(Temporary) is { Exists: true } folder ? folder.GetDirectories() : []) if (old.CreationTimeUtc < DateTime.UtcNow.AddDays(-1)) old.Delete(recursive: true); }
        catch (Exception problem) when (problem is IOException or UnauthorizedAccessException) { /* the next time */ }
    });

    /// <summary>Whether something of this PC can go to the recycle bin. Drives that are taken along and shares have none.</summary>
    public bool HasBin(string server, IReadOnlyList<FileEntry> files)
    {
        if (server.Length > 0 || model.IsDemo) return false;
        // Fleet itself keeps its own files, and says so when somebody deletes them.
        var own = Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.UserProfile), ".cenvero-fleet");
        var style = new PathStyle(true);
        return files.All(f => f.Path.Length > 3 && f.Path[1] == ':' && new DriveInfo(f.Path[..1]).DriveType == DriveType.Fixed && !style.IsWithin(own, f.Path) && !style.IsWithin(f.Path, own));
    }

    /// <summary>Deletes them; on this PC they go to the recycle bin where there is one.</summary>
    public async Task Delete(string server, IReadOnlyList<FileEntry> files, bool toBin)
    {
        var all = model.Files ?? throw FleetError.Unreachable();
        var folder = files.Count > 0 ? Style(await Place(server)).Parent(files[0].Path) : "";
        try
        {
            foreach (var file in files)
            {
                if (!toBin) { await all.Delete(server, file.Path, file.IsFolder && !file.IsLink); continue; }
                await Task.Run(() =>
                {
                    const Microsoft.VisualBasic.FileIO.RecycleOption bin = Microsoft.VisualBasic.FileIO.RecycleOption.SendToRecycleBin;
                    const Microsoft.VisualBasic.FileIO.UIOption quiet = Microsoft.VisualBasic.FileIO.UIOption.OnlyErrorDialogs;
                    if (file.IsFolder) Microsoft.VisualBasic.FileIO.FileSystem.DeleteDirectory(file.Path, quiet, bin); else Microsoft.VisualBasic.FileIO.FileSystem.DeleteFile(file.Path, quiet, bin);
                });
            }
        }
        finally { Tell(server, folder); }
    }
}

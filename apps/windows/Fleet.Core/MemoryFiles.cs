// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text;

namespace Fleet.Core;

/// <summary>
/// Files that are only in memory, for trying the app without a server: all of it works as it does
/// with real ones, and is gone when the app ends.
/// </summary>
public sealed class MemoryFiles(Func<DateTimeOffset> now) : IFiles
{
    private sealed class Node(string name, bool isFolder)
    {
        public string Name { get; set; } = name;
        public bool IsFolder { get; } = isFolder;
        public List<Node> Inside { get; } = [];
        public byte[]? Content { get; set; }
        public long Size { get; set; }
        public DateTimeOffset At { get; set; }
        public uint Mode { get; set; }
        /// <summary>What an archive has in it.</summary>
        public List<Node>? Packed { get; set; }

        public Node Again(string name)
        {
            var copy = new Node(name, IsFolder) { Content = Content, Size = Size, At = At, Mode = Mode, Packed = Packed };
            copy.Inside.AddRange(Inside.Select(n => n.Again(n.Name)));
            return copy;
        }
        public long Whole => Size + Inside.Sum(n => n.Whole);
    }

    private sealed record Spot(PathStyle Style, string Start, Node Top, bool IsReachable);
    private readonly Dictionary<string, Spot> spots = [];
    private readonly Dictionary<string, (Action Do, long Size, CancellationTokenSource Stop)> transfers = [];
    private int made;

    /// <summary>A place with nothing in it. "" is this computer.</summary>
    public void Add(string server, bool isWindows, string start, bool isReachable = true) => spots[server] = new(new(isWindows), start, new("", true), isReachable);
    public bool Has(string server) => spots.ContainsKey(server);

    /// <summary>Something that is there from the beginning, with the folders it is in. A path that ends with a slash is a folder.</summary>
    public void Seed(string server, string path, long size = 0, DateTimeOffset? at = null, string? text = null, byte[]? content = null, string mode = "", params IReadOnlyList<(string Name, string Text)> packed)
    {
        var spot = spots[server];
        var isFolder = path.EndsWith(spot.Style.Windows ? '\\' : '/');
        var folder = spot.Top;
        var parts = spot.Style.Parts(path);
        foreach (var (i, (name, _)) in parts.Index())
        {
            var isLast = i == parts.Count - 1;
            var next = folder.Inside.Find(n => Same(spot, n.Name, name));
            if (next is null) folder.Inside.Add(next = new(name, isFolder || !isLast) { At = at ?? now(), Mode = isFolder || !isLast ? 0x1EDu : 0x1A4u });
            folder = next;
        }
        (folder.At, folder.Content) = (at ?? now(), content ?? (text is null ? null : Encoding.UTF8.GetBytes(text)));
        folder.Size = size > 0 ? size : folder.Content?.Length ?? 0;
        if (mode.Length > 0) folder.Mode = Convert.ToUInt32(mode, 8);
        if (packed.Count > 0) folder.Packed = [.. packed.Select(f => new Node(f.Name, false) { Content = Encoding.UTF8.GetBytes(f.Text), Size = Encoding.UTF8.GetByteCount(f.Text), At = folder.At, Mode = 0x1A4 })];
    }

    private static bool Same(Spot spot, string a, string b) => string.Equals(a, b, spot.Style.Windows ? StringComparison.OrdinalIgnoreCase : StringComparison.Ordinal);

    private Spot At(string server)
    {
        if (!spots.TryGetValue(server, out var spot)) throw new FleetError(404, "not-found", $"There is no server {server}.");
        return spot.IsReachable ? spot : throw new FleetError(502, "unreachable-server", $"{server} did not answer.", "Check that it is switched on and that its agent runs.");
    }

    private Node Find(string server, string path)
    {
        var spot = At(server);
        var item = spot.Top;
        foreach (var (name, _) in spot.Style.Parts(path)) item = item.Inside.Find(n => Same(spot, n.Name, name)) ?? throw new FleetError(404, "not-found", $"{path}: there is no such file or folder.");
        return item;
    }

    private (Node Folder, Node Item) Both(string server, string path)
    {
        if (At(server).Style is var style && style.Parts(path).Count == 0) throw new FleetError(400, "bad-path", "This is the top of the place.");
        // The only thing at the top of a Windows computer is a drive.
        return (style.Parts(path).Count == 1 ? At(server).Top : Find(server, style.Parent(path)), Find(server, path));
    }

    private Node Folder(string server, string path) => Find(server, path) is { IsFolder: true } folder ? folder : throw new FleetError(400, "not-a-folder", $"{path} is not a folder.");

    private Node Fresh(string server, string folder, string name)
    {
        if (FileNames.Problem(name, At(server).Style) is { } problem) throw new FleetError(400, "bad-name", problem);
        var place = Folder(server, folder);
        if (place.Inside.Exists(n => Same(At(server), n.Name, name))) throw new FleetError(409, "exists", $"“{name}” already exists there.");
        place.At = now();
        return place;
    }

    public Task<Api.Places> Places(CancellationToken stop = default)
    {
        Api.Place Place(string name, Spot spot) => new() { Name = name, Reachable = spot.IsReachable, PathStyle = spot.Style.Windows ? "windows" : "posix", InitialRoot = spot.Start, BrowseRoot = spot.Style.Windows ? @"C:\" : "/", CaseInsensitive = spot.Style.Windows };
        return Task.FromResult(new Api.Places { Local = Place("", spots[""]), Servers = [.. spots.Where(s => s.Key.Length > 0).Select(s => Place(s.Key, s.Value))] });
    }

    async Task<Api.Folder> IFiles.Folder(string server, string path, bool hidden, CancellationToken stop)
    {
        // As long as a server that is near.
        await Task.Delay(server.Length > 0 ? 40 : 5, stop);
        var folder = Folder(server, path);
        var style = At(server).Style;
        var parts = style.Parts(path);
        var plain = parts.Count == 0 ? "/" : parts[^1].Path;
        return new() { Path = plain, Entries = [.. folder.Inside.Where(n => hidden || !n.Name.StartsWith('.')).Select(n => new Api.FolderEntry { Name = n.Name, Path = style.Child(plain, n.Name), IsDir = n.IsFolder, Size = n.Size, ModTime = n.At, Mode = n.Mode, Type = n.IsFolder ? "directory" : "regular" })] };
    }

    private byte[] Bytes(string server, string path) => Find(server, path) is { IsFolder: false } file ? file.Content ?? [] : throw new FleetError(400, "not-a-file", "This is a folder.");

    public Task<Api.Preview> Preview(string server, string path, CancellationToken stop = default)
    {
        var file = Find(server, path);
        var bytes = Bytes(server, path);
        if (bytes.Length == 0 && file.Size > 0) return Task.FromResult(new Api.Preview { Binary = true });
        return Task.FromResult(new Api.Preview { Content = Encoding.UTF8.GetString(bytes), Binary = bytes.Contains((byte)0), Truncated = file.Size > bytes.Length });
    }

    public Task<byte[]> Picture(string server, string path, CancellationToken stop = default) => Task.FromResult(Bytes(server, path));

    private static string Print(byte[] content) => Convert.ToHexString(System.Security.Cryptography.SHA256.HashData(content));
    public Task<Api.TextFile> ReadText(string server, string path, CancellationToken stop = default)
    {
        var bytes = Bytes(server, path);
        return Task.FromResult(new Api.TextFile { Content = Encoding.UTF8.GetString(bytes), Sha256 = Print(bytes) });
    }

    public Task WriteText(string server, string path, string content, string read, bool inPlace = false)
    {
        var file = Find(server, path);
        if (Print(Bytes(server, path)) != read) throw new FleetError(409, "conflict", "This file has changed.");
        (file.Content, file.At) = (Encoding.UTF8.GetBytes(content), now());
        file.Size = file.Content.Length;
        return Task.CompletedTask;
    }

    public Task MakeFolder(string server, string folder, string name) { Fresh(server, folder, name).Inside.Add(new(name, true) { At = now(), Mode = 0x1ED }); return Task.CompletedTask; }
    public Task MakeFile(string server, string folder, string name) { Fresh(server, folder, name).Inside.Add(new(name, false) { At = now(), Mode = 0x1A4, Content = [] }); return Task.CompletedTask; }

    public Task Rename(string server, string path, string name)
    {
        var (folder, item) = Both(server, path);
        if (!Same(At(server), item.Name, name)) Fresh(server, At(server).Style.Parent(path), name);
        else if (FileNames.Problem(name, At(server).Style) is { } problem) throw new FleetError(400, "bad-name", problem);
        (item.Name, folder.At) = (name, now());
        return Task.CompletedTask;
    }

    public Task Relocate(string server, string from, string to)
    {
        var style = At(server).Style;
        if (style.IsWithin(to, from)) throw new FleetError(400, "into-itself", "A folder can’t go into itself.");
        var (folder, item) = Both(server, from);
        var there = Fresh(server, style.Parent(to), style.Name(to));
        folder.Inside.Remove(item);
        folder.At = now();
        item.Name = style.Name(to);
        there.Inside.Add(item);
        return Task.CompletedTask;
    }

    public Task Delete(string server, string path, bool isFolder) { var (folder, item) = Both(server, path); folder.Inside.Remove(item); folder.At = now(); return Task.CompletedTask; }
    public Task SetMode(string server, string path, string mode) { Find(server, path).Mode = Convert.ToUInt32(mode, 8); return Task.CompletedTask; }

    public Task Compress(string server, string folder, IEnumerable<string> names, string archive, string format)
    {
        var place = Folder(server, folder);
        List<Node> packed = [.. names.Select(name => place.Inside.Find(n => Same(At(server), n.Name, name)) ?? throw new FleetError(404, "not-found", $"{name} is not there any more.")).Select(n => n.Again(n.Name))];
        Fresh(server, folder, archive).Inside.Add(new(archive, false) { At = now(), Mode = 0x1A4, Packed = packed, Size = Math.Max(120, packed.Sum(n => n.Whole) / 3) });
        return Task.CompletedTask;
    }

    public Task Unpack(string server, string path)
    {
        var (folder, item) = Both(server, path);
        if (item.Packed is not { } packed) throw new FleetError(400, "not-an-archive", "This archive is damaged.");
        foreach (var one in packed) Put(At(server), folder, one.Again(one.Name));
        return Task.CompletedTask;
    }

    /// <summary>Folders grow together, and a file takes the place of the one before.</summary>
    private void Put(Spot spot, Node folder, Node item)
    {
        folder.At = now();
        if (folder.Inside.Find(n => Same(spot, n.Name, item.Name)) is not { } there) { folder.Inside.Add(item); return; }
        if (there.IsFolder != item.IsFolder) throw new FleetError(409, "exists", $"“{item.Name}” is something else there.");
        if (!item.IsFolder) { folder.Inside[folder.Inside.IndexOf(there)] = item; return; }
        foreach (var one in item.Inside) Put(spot, there, one);
    }

    public Task<string> Copy(string fromServer, string fromPath, string toServer, string toPath, bool isFolder, bool moves = false)
    {
        var item = Find(fromServer, fromPath);
        var spot = At(toServer);
        if (fromServer == toServer && spot.Style.IsWithin(toPath, fromPath)) throw new FleetError(400, "into-itself", "A folder can’t be copied into itself.");
        Folder(toServer, spot.Style.Parent(toPath));
        return Task.FromResult(Begin(item.Whole, () =>
        {
            var copy = item.Again(spot.Style.Name(toPath));
            Put(spot, Folder(toServer, spot.Style.Parent(toPath)), copy);
            if (moves && Both(fromServer, fromPath) is var (folder, old)) folder.Inside.Remove(old);
        }));
    }

    private string Begin(long size, Action act)
    {
        var id = $"{++made}";
        transfers[id] = (act, size, new());
        return id;
    }

    public async Task Follow(string transfer, Action<Api.Transfer> each, CancellationToken stop = default)
    {
        var (act, size, ends) = transfers[transfer];
        using var both = CancellationTokenSource.CreateLinkedTokenSource(stop, ends.Token);
        // Long enough to see it, and to stop it.
        var steps = size > 100 << 20 ? 24 : size > 1 << 20 ? 8 : 2;
        try
        {
            for (var i = 0; i < steps; i++)
            {
                each(new() { Id = transfer, Percent = 100.0 * i / steps, BytesDone = size * i / steps, TotalBytes = size });
                await Task.Delay(90, both.Token);
            }
            act();
            each(new() { Id = transfer, Percent = 100, BytesDone = size, TotalBytes = size, Done = true });
        }
        finally { transfers.Remove(transfer); }
    }

    public Task CancelTransfer(string transfer) { if (transfers.TryGetValue(transfer, out var one)) one.Stop.Cancel(); return Task.CompletedTask; }

    /// <summary>What is made up becomes real only when it is brought to another program.</summary>
    public Task<string> Fetch(string server, string path, bool isFolder, string target)
    {
        var item = Find(server, path);
        return Task.FromResult(Begin(item.Whole, () => Write(item, target)));
    }

    private static void Write(Node item, string target)
    {
        if (!item.IsFolder) { File.WriteAllBytes(target, item.Content ?? []); return; }
        Directory.CreateDirectory(target);
        foreach (var one in item.Inside) Write(one, Path.Combine(target, FileNames.Here(one.Name)));
    }
}

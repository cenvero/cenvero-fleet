// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.Core.Tests;

public sealed class FileTests
{
    private static HashSet<string> Taken(params string[] names) => new(names, StringComparer.OrdinalIgnoreCase);

    [Theory]
    [InlineData("a.txt", false, "a (2).txt", "a.txt")]
    [InlineData("a.txt", false, "a (3).txt", "a.txt", "A (2).TXT")]
    [InlineData("a (2).txt", false, "a (3).txt", "a (2).txt")]
    [InlineData("shop.tar.gz", false, "shop (2).tar.gz", "shop.tar.gz")]
    [InlineData(".env", false, ".env (2)", ".env")]
    [InlineData("v1.2", true, "v1.2 (2)", "v1.2")]
    [InlineData("free.txt", false, "free.txt", "other.txt")]
    [InlineData("(2).txt", false, "(2) (2).txt", "(2).txt")]
    public void BothAreKept(string name, bool isFolder, string free, params string[] taken) => Assert.Equal(free, FileNames.Free(name, isFolder, Taken(taken)));

    [Fact]
    public void ACopyStandsBesideItsOriginal()
    {
        Assert.Equal("a - Copy.txt", FileNames.Beside("a.txt", false, Taken("a.txt")));
        Assert.Equal("a - Copy (2).txt", FileNames.Beside("a.txt", false, Taken("a.txt", "a - Copy.txt")));
        Assert.Equal("site - Copy", FileNames.Beside("site", true, Taken("site")));
    }

    [Theory]
    [InlineData("a.txt", true, true)]
    [InlineData("a:b", true, false)]
    [InlineData("a:b", false, true)]
    [InlineData("a/b", false, false)]
    [InlineData("a\\b", false, false)]
    [InlineData("a\nb", false, false)]
    [InlineData("..config", false, true)]
    [InlineData("..", false, false)]
    [InlineData("nul.txt", true, false)]
    [InlineData("nul.txt", false, true)]
    [InlineData("end.", true, false)]
    [InlineData(" ", false, false)]
    public void ANameHasToFitItsPlace(string name, bool isWindows, bool isGood) => Assert.Equal(isGood, FileNames.Problem(name, new(isWindows)) is null);

    [Theory]
    [InlineData("/srv", "a.txt", "/srv/a.txt")]
    [InlineData("/", "a.txt", "/a.txt")]
    [InlineData("/srv", "../a.txt", null)]
    [InlineData("/srv", "sub/a.txt", null)]
    [InlineData("/srv", "..", null)]
    [InlineData("/srv", "", null)]
    [InlineData(@"C:\srv", "a.txt", @"C:\srv\a.txt")]
    [InlineData(@"C:\srv", @"..\a.txt", null)]
    [InlineData(@"C:\srv", "D:a.txt", null)]
    public void WhatIsJoinedToAFolderStaysInIt(string folder, string name, string? path)
    {
        PathStyle style = new(folder.Contains('\\'));
        if (path is null) Assert.Throws<FleetError>(() => style.Child(folder, name)); else Assert.Equal(path, style.Child(folder, name));
    }

    [Fact]
    public void WhatCannotBeSeenInANameIsWrittenOut()
    {
        Assert.Equal("Größe 1 \U0001F468‍\U0001F469.txt", FileNames.Shown("Größe 1 \U0001F468‍\U0001F469.txt"));
        Assert.Equal(@"a\u202etxt.exe\u000a", FileNames.Shown("a\u202etxt.exe\n"));
    }

    [Theory]
    [InlineData("a:b?.txt", "a_b_.txt")]
    [InlineData("con.log", "_con.log")]
    [InlineData("...", "file")]
    [InlineData("../../x", ".._.._x")]
    [InlineData("plain.txt", "plain.txt")]
    public void NamesOfServersBecomeNamesOfThisComputer(string name, string here) => Assert.Equal(here, FileNames.Here(name));

    [Fact]
    public void AProgramIsKnownByItsEnding() => Assert.Equal([true, true, true, true, false, false], new[] { "a.EXE", "b.lnk", "c.docm", "d.appref-ms", "c.txt", "exe" }.Select(FileNames.Runs));

    private static FileEntry File(string name, long size = 0, int day = 1, bool isFolder = false) => new(name, "/" + name, isFolder, false, size, "") { At = new DateTimeOffset(2026, 1, day, 0, 0, 0, TimeSpan.Zero) };
    private static string Sorted(FileOrder order, params FileEntry[] files) => string.Join(' ', order.Sort(files, f => f, f => f.IsFolder ? "File folder" : f.Name[(f.Name.LastIndexOf('.') + 1)..]).Select(f => f.Name));

    [Fact]
    public void AFolderIsSortedAsOneExpects()
    {
        FileEntry[] files = [File("a10.txt", 5, 3), File("a2.txt", 9, 1), File("B.log", 7, 2), File("sub10", 0, 1, true), File("sub9", 0, 5, true)];
        Assert.Equal("sub9 sub10 a2.txt a10.txt B.log", Sorted(new(FileColumn.Name, false), files));
        Assert.Equal("sub10 sub9 B.log a10.txt a2.txt", Sorted(new(FileColumn.Name, true), files));
        Assert.Equal("sub9 sub10 a10.txt B.log a2.txt", Sorted(new(FileColumn.Date, true), files));
        Assert.Equal("sub9 sub10 a10.txt B.log a2.txt", Sorted(new(FileColumn.Size, false), files));
        Assert.Equal("sub9 sub10 B.log a2.txt a10.txt", Sorted(new(FileColumn.Type, false), files));
    }

    [Fact]
    public void AClickTurnsTheOrderRound()
    {
        var order = new FileOrder(FileColumn.Name, false);
        Assert.Equal(new(FileColumn.Name, true), order.Click(FileColumn.Name));
        Assert.Equal(new(FileColumn.Date, true), order.Click(FileColumn.Date));
        Assert.Equal(new(FileColumn.Type, false), order.Click(FileColumn.Date).Click(FileColumn.Type));
    }

    [Fact]
    public void AnAddressHasItsParts()
    {
        PathStyle windows = new(true), other = new(false);
        Assert.Equal([("C:", @"C:\"), ("inetpub", @"C:\inetpub"), ("logs", @"C:\inetpub\logs")], windows.Parts(@"C:\inetpub\logs"));
        Assert.Equal([(@"\\nas\media", @"\\nas\media\"), ("films", @"\\nas\media\films")], windows.Parts(@"\\nas\media\films"));
        Assert.Equal([("var", "/var"), ("log", "/var/log")], other.Parts("/var/log"));
        Assert.Empty(other.Parts("/"));
        Assert.Equal((@"\\nas\media\", @"\\nas\media\films"), (windows.Parent(@"\\nas\media\"), windows.Parent(@"\\nas\media\films\old")));
        Assert.Equal(("log", "C:", "logs"), (other.Name("/var/log"), windows.Name(@"C:\"), windows.Name(@"C:\inetpub\logs\")));
    }

    [Theory]
    [InlineData(true, @"C:\Users", "d:/work", @"D:\work")]
    [InlineData(true, @"C:\Users", "D:", @"D:\")]
    [InlineData(true, @"C:\Users", @"ada\Desktop", @"C:\Users\ada\Desktop")]
    [InlineData(true, @"C:\Users\ada", "..", @"C:\Users")]
    [InlineData(true, @"C:\Users", @"\Windows", @"C:\Windows")]
    [InlineData(true, @"C:\Users", "\"C:\\Program Files\"", @"C:\Program Files")]
    [InlineData(true, @"C:\Users", @"~\Desktop", @"C:\Home\Desktop")]
    [InlineData(true, @"C:\Users", @"C:\..\..", @"C:\")]
    [InlineData(true, @"C:\", "1:", null)]
    [InlineData(false, "/var/log", "/etc/", "/etc")]
    [InlineData(false, "/var/log", "../www", "/var/www")]
    [InlineData(false, "/var/log", "nginx", "/var/log/nginx")]
    [InlineData(false, "/", "srv", "/srv")]
    [InlineData(false, "/var", "~", "/root")]
    [InlineData(false, "/var", "/../..", "/")]
    [InlineData(false, "/var", "  ", null)]
    public void AnAddressCanBeTyped(bool isWindows, string folder, string typed, string? path) => Assert.Equal(path, new PathStyle(isWindows).Typed(typed, folder, isWindows ? @"C:\Home" : "/root"));

    [Fact]
    public void AFolderIsNotInItsNeighbour()
    {
        PathStyle windows = new(true), other = new(false);
        Assert.True(windows.IsWithin(@"c:\A\b", @"C:\a"));
        Assert.True(other.IsWithin("/a", "/a/"));
        Assert.False(other.IsWithin("/ab", "/a"));
        Assert.False(other.IsWithin("/A/b", "/a"));
        Assert.True(other.IsWithin("/a", "/"));
    }

    [Fact]
    public void TypingJumpsToAName()
    {
        string[] names = ["access.log", "auth.log", "backup", "boot.log"];
        Assert.Equal(0, TypeAhead.Find(names, -1, "a"));
        Assert.Equal(1, TypeAhead.Find(names, 0, "a"));
        Assert.Equal(0, TypeAhead.Find(names, 1, "aa"));
        Assert.Equal(3, TypeAhead.Find(names, 2, "BO"));
        Assert.Equal(2, TypeAhead.Find(names, 2, "ba"));
        Assert.Equal(-1, TypeAhead.Find(names, 0, "x"));
    }

    [Fact]
    public void AFrameTouchesWhatIsInIt()
    {
        var lines = new FileGrid(300, 20, 1, false);
        Assert.Equal([1, 2], lines.In(10, 25, 40, 45, 10));
        Assert.Empty(lines.In(310, 0, 400, 100, 10));
        Assert.Equal([9], lines.In(0, 180, 10, 900, 10));
        var icons = new FileGrid(100, 100, 3, false);
        Assert.Equal([1, 2, 4, 5], icons.In(120, 50, 290, 150, 20));
        var columns = new FileGrid(200, 20, 5, true);
        Assert.Equal([3, 4, 8, 9], columns.In(150, 70, 250, 99, 12));
    }

    [Fact]
    public void RightsAreTicksAndDigits()
    {
        var rights = new FileRights(0b110_100_100);
        Assert.Equal(("644", "rw-r--r--"), (rights.Octal, $"{rights}"));
        Assert.Equal("754", new FileRights(0b111_100_100).With(1, 2, true).Octal);
        Assert.Equal("600", rights.With(1, 0, false).With(2, 0, false).Octal);
        // What a program runs as is not lost by a tick somewhere else.
        Assert.Equal("4755", new FileRights((1u << 23) | 0b111_101_101).Octal);
        Assert.Equal("1777", new FileRights((1u << 31) | (1u << 20) | 0b111_111_111).Octal);
    }

    [Fact]
    public void SizesInAListAreWholeKilobytes() => Assert.Equal(["0 KB", "1 KB", "1 KB", "2 KB"], new long[] { 0, 1, 1024, 1025 }.Select(Numbers.Kilobytes));

    private static MemoryFiles Made()
    {
        var files = new MemoryFiles(() => new DateTimeOffset(2026, 12, 26, 14, 41, 0, TimeSpan.Zero));
        files.Add("", true, @"C:\Users\ada");
        files.Add("web", false, "/root");
        files.Seed("", @"C:\Users\ada\site\index.html", text: "hello");
        files.Seed("web", "/srv/site/index.html", text: "old");
        files.Seed("web", "/srv/site/old.css", text: "x");
        files.Seed("web", "/srv/.hidden", text: "x");
        return files;
    }

    private static async Task<string> Names(IFiles files, string server, string path, bool hidden = false) => string.Join(' ', (await files.Folder(server, path, hidden)).Entries.Select(e => e.Name));
    private static async Task Copy(IFiles files, string from, string path, string to, string target, bool isFolder, bool moves = false)
    {
        var last = 0.0;
        await files.Follow(await files.Copy(from, path, to, target, isFolder, moves), t => last = t.Percent);
        Assert.Equal(100, last);
    }

    [Fact]
    public async Task TheMadeUpFilesWork()
    {
        var files = Made();
        IFiles all = files;
        Assert.Equal("site", await Names(all, "web", "/srv"));
        Assert.Equal("site .hidden", await Names(all, "web", "/srv", hidden: true));
        await Copy(all, "", @"C:\Users\ada\site", "web", "/srv/site", isFolder: true);
        Assert.Equal("hello", (await all.ReadText("web", "/srv/site/index.html")).Content);
        Assert.Equal("index.html old.css", await Names(all, "web", "/srv/site"));
        await all.MakeFolder("web", "/srv", "new");
        await Copy(all, "web", "/srv/site/old.css", "web", "/srv/new/a.css", isFolder: false, moves: true);
        Assert.Equal(("index.html", "a.css"), (await Names(all, "web", "/srv/site"), await Names(all, "web", "/srv/new")));
        await all.Rename("web", "/srv/new/a.css", "b.css");
        await all.Relocate("web", "/srv/new/b.css", "/srv/b.css");
        await all.Compress("web", "/srv", ["b.css", "site"], "all.tar.gz", "tar.gz");
        await all.Delete("web", "/srv/site", isFolder: true);
        await all.Delete("web", "/srv/b.css", isFolder: false);
        await all.Unpack("web", "/srv/all.tar.gz");
        Assert.Equal("new all.tar.gz b.css site", await Names(all, "web", "/srv"));
        await all.SetMode("web", "/srv/b.css", "600");
        Assert.Equal("600", new FileRights((await all.Folder("web", "/srv")).Entries.First(e => e.Name == "b.css").Mode).Octal);
    }

    [Fact]
    public async Task NothingIsLostInTheMadeUpFiles()
    {
        IFiles all = Made();
        Assert.Equal("exists", (await Assert.ThrowsAsync<FleetError>(() => all.MakeFolder("web", "/srv", "site"))).Code);
        Assert.Equal("exists", (await Assert.ThrowsAsync<FleetError>(() => all.Relocate("web", "/srv/site/old.css", "/srv/site/index.html"))).Code);
        Assert.Equal("into-itself", (await Assert.ThrowsAsync<FleetError>(() => all.Copy("web", "/srv", "web", "/srv/site/srv", true))).Code);
        Assert.Equal("bad-name", (await Assert.ThrowsAsync<FleetError>(() => all.Rename("", @"C:\Users\ada\site", "a?b"))).Code);
        var read = await all.ReadText("web", "/srv/site/index.html");
        await all.WriteText("web", "/srv/site/index.html", "mine", read.Sha256);
        Assert.Equal("conflict", (await Assert.ThrowsAsync<FleetError>(() => all.WriteText("web", "/srv/site/index.html", "late", read.Sha256))).Code);
        // What is stopped has done nothing.
        var id = await all.Copy("web", "/srv/site/old.css", "", @"C:\Users\ada\old.css", false);
        await Assert.ThrowsAnyAsync<OperationCanceledException>(() => all.Follow(id, _ => all.CancelTransfer(id)));
        Assert.Equal("site", await Names(all, "", @"C:\Users\ada"));
    }
}

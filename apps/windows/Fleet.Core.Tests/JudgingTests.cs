// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Xunit;

namespace Fleet.Core.Tests;

public sealed class JudgingTests
{
    private static readonly DateTimeOffset Now = new(2026, 12, 26, 14, 41, 0, TimeSpan.Zero);

    private static Server Server(string name, double? disk = 0.4, Health health = Health.Ok) => new(name, "Production", "Debian 13", "", health, 0.4, 0.5, disk, "2 days", []);
    private static Insight Insight(string server, InsightKind kind, string title, string detail = "") => new(server + kind, server, kind, title, detail, [], []);
    private static Activity Event(string server, ActivityKind kind, int minutesAgo, string title = "", string detail = "") => new(Now.AddMinutes(-minutesAgo), kind, server, title, detail);
    private static Past Events(params Activity[] events) => new(Now.AddDays(-1), Now, [], [.. events.OrderBy(e => e.At)]);

    [Fact]
    public void TheUsualRangeNeedsEnoughReadings()
    {
        Assert.Null(Reading.Range([.. Enumerable.Repeat<double?>(0.4, 11), null, null]));
        // One peak and one gap do not make the range wider.
        var range = Reading.Range([0.95, null, .. Enumerable.Range(0, 20).Select(i => (double?)(0.30 + i * 0.01))]);
        Assert.NotNull(range);
        Assert.InRange(range.Value.Low, 0.31, 0.33);
        Assert.InRange(range.Value.High, 0.46, 0.49);
        Assert.True(new Reading(0.91, Limits.Usual.Disk) is { IsHigh: true, IsUrgent: false });
        Assert.False(new Reading(null, Limits.Usual.Disk).IsHigh);
        Assert.True(new Reading(0.85, Limits.Usual.Disk).IsHigh);
        Assert.False(new Reading(0.849, Limits.Usual.Disk).IsHigh);
        Assert.True(new Reading(0.95, Limits.Usual.Disk).IsUrgent);
        Assert.Equal("96%, above the limit of 95%", new Reading(0.96, Limits.Usual.Disk).Words);
        Assert.Equal("91%, above the limit of 85%, usually 58% to 63%", new Reading(0.91, Limits.Usual.Disk, (0.58, 0.63)).Words);
        Assert.Equal("no reading", new Reading(null, Limits.Usual.Disk).Words);
    }

    [Fact]
    public void AProblemSaysWhatAndSinceWhen()
    {
        List<Server> servers = [Server("db-01", 0.91), Server("backup-01", null, Health.Offline), Server("web-01")];
        var lines = Problem.Of(
            [Insight("db-01", InsightKind.DiskFull, "db-01 will be full in about 3 days", "It grew."), Insight("backup-01", InsightKind.Offline, "backup-01 stopped answering", "Restarted before."), Insight("gone-01", InsightKind.Alert, "gone")],
            servers, Events(Event("backup-01", ActivityKind.Offline, 169), Event("db-01", ActivityKind.Alert, 331, "Disk above 85%")), Now);
        Assert.Equal(["backup-01", "db-01"], lines.Select(l => l.Name));
        Assert.Equal((true, $"Unreachable since {Wording.Clock(Now.AddMinutes(-169))}", "Restarted before.", "2 h 49 min"), (lines[0].IsLost, lines[0].Text, lines[0].Why, lines[0].Since));
        Assert.Equal((false, "Disk 91%, full in about 3 days"), (lines[1].IsLost, lines[1].Text));
        Assert.StartsWith("since ", lines[1].Since);
        // How much is in use is said once.
        Problem One(InsightKind kind, string title, string detail) => Assert.Single(Problem.Of([Insight("db-01", kind, title, detail)], servers, Events(), Now));
        Assert.Equal(("Disk 91%", "9:10 AM: a command was run."), (One(InsightKind.DiskFull, "The disk of db-01 is nearly full", "91% in use. 9:10 AM: a command was run.").Text, One(InsightKind.DiskFull, "The disk of db-01 is nearly full", "91% in use. 9:10 AM: a command was run.").Why));
        Assert.Equal(("Memory 50%", ""), (One(InsightKind.Memory, "The memory of db-01 is nearly full", "50% in use").Text, One(InsightKind.Memory, "The memory of db-01 is nearly full", "50% in use").Why));
        Assert.Equal(("The CPU is busy", "98% in use"), (One(InsightKind.Alert, "The CPU of db-01 is busy", "98% in use").Text, One(InsightKind.Alert, "The CPU of db-01 is busy", "98% in use").Why));
        Assert.Equal("The CPU is busy", Problem.Title(Insight("web-01", InsightKind.Alert, "The CPU of web-01 is busy"), Server("web-01")));
        Assert.Equal("Uses much memory", Problem.Title(Insight("web-01", InsightKind.Alert, "web-01 uses much memory"), Server("web-01")));
    }

    /// <summary>One cable that was pulled is one problem, not seven.</summary>
    [Fact]
    public void WhatWasLostTogetherIsOneProblem()
    {
        List<Server> servers = [.. Enumerable.Range(1, 15).Select(i => Server($"web-{i:00}", null, Health.Offline)), Server("db-01", null, Health.Offline)];
        List<Insight> insights = [.. servers.Select(s => Insight(s.Name, InsightKind.Offline, $"{s.Name} stopped answering"))];
        var lines = Problem.Of(insights, servers, Events([.. servers.SkipLast(1).Select((s, i) => Event(s.Name, ActivityKind.Offline, 60 + i / 10)), Event("db-01", ActivityKind.Offline, 5)]), Now);
        Assert.Equal(2, lines.Count);
        Assert.Equal((15, "15 servers"), (lines[0].Servers.Count, lines[0].Name));
        Assert.StartsWith("15 servers lost their connection at ", lines[0].Text);
        Assert.EndsWith(" and 3 more", lines[0].Why);
        Assert.Equal("db-01", lines[1].Name);
        // Of several alerts the one about the disk says since when.
        var full = Problem.Of([Insight("db-01", InsightKind.DiskFull, "db-01 will be full in about 3 days")], [Server("db-01", 0.91)], Events(new(Now.AddMinutes(-300), ActivityKind.Alert, "db-01", "Disk above 85%", ""), new(Now.AddMinutes(-40), ActivityKind.Alert, "db-01", "node-exporter failed", "")), Now);
        Assert.Equal($"since {Wording.Moment(Now.AddMinutes(-300), Now)}", full[0].Since);
        // Two at once are still two; without a time nothing is guessed.
        Assert.Equal(2, Problem.Of(insights.Take(2), servers, Events(Event("web-01", ActivityKind.Offline, 9), Event("web-02", ActivityKind.Offline, 9)), Now).Count);
        Assert.Equal(["Unreachable", ""], new[] { Problem.Of(insights.Take(5), servers, Events(), Now)[0] }.SelectMany(l => new[] { l.Text, l.Since }));
        Assert.Equal(5, Problem.Of(insights.Take(5), servers, Events(), Now).Count);
    }

    [Fact]
    public void NewsSinceSomebodyLooked()
    {
        var (now, before) = News.Since(Events(
            Event("web-01", ActivityKind.Deploy, 500, "Release 4.12"), Event("web-02", ActivityKind.Deploy, 500, "Release 4.12"), Event("backup-01", ActivityKind.Offline, 169, "backup-01"),
            Event("db-01", ActivityKind.Playbook, 160, "Playbook failed", "patch-debian.yml"), Event("cache-01", ActivityKind.Reboot, 20, "cache-01")), Now.AddMinutes(-180));
        Assert.Equal([("backup-01 stopped answering", "", true), ("Playbook failed", "db-01, patch-debian.yml", false), ("cache-01 restarted", "", false)], now.Select(n => (n.Text, n.Where, n.IsTrouble)));
        Assert.Equal(("Release 4.12", "2 servers"), (Assert.Single(before).Text, before[0].Where));
        Assert.Equal(["web-01", "web-02"], before[0].Servers);
        // What an alert says stands once, and of a path only the end.
        News One(string title, string detail) => Assert.Single(News.Since(Events(Event("web-01", ActivityKind.Alert, 5, title, detail)), Now.AddDays(-1)).New);
        Assert.Equal(("The CPU is busy", "web-01, 98% in use"), (One("The CPU is busy", "98% in use").Text, One("The CPU is busy", "98% in use").Where));
        Assert.Equal(("web-01, a.conf", "/srv/shop/a.conf"), (One("Changed a file", "/srv/shop/a.conf").Where, One("Changed a file", "/srv/shop/a.conf").Whole));
    }

    [Theory]
    [InlineData(41, "41 s")]
    [InlineData(18 * 60, "18 min")]
    [InlineData(10140, "2 h 49 min")]
    [InlineData(7200, "2 h")]
    [InlineData(100000, "1 day")]
    [InlineData(300000, "3 days")]
    public void SpansInWords(int seconds, string words) => Assert.Equal(words, Wording.Span(TimeSpan.FromSeconds(seconds)));

    [Fact]
    public void TheSameOnSeveralServersWithinMinutesIsOneThing()
    {
        var told = Told.All([
            Event("db-01", ActivityKind.Playbook, 180, "Playbook started", "patch.yml"), Event("web-01", ActivityKind.Playbook, 176, "Playbook started", "patch.yml"), Event("web-02", ActivityKind.Playbook, 172, "Playbook started", "patch.yml"),
            Event("web-02", ActivityKind.Playbook, 171, "Playbook started", "patch.yml"), Event("web-03", ActivityKind.Playbook, 165, "Playbook started", "patch.yml"), Event("db-01", ActivityKind.Playbook, 175, "Playbook started", "other.yml")]);
        // Ten minutes count from the first one, so that a long row of them does not become one.
        Assert.Equal([3, 1, 1], told.Select(t => t.Servers.Count));
        Assert.Equal(["db-01", "web-01", "web-02"], told[0].Servers);
        Assert.Equal(("Playbook started", "3 servers, patch.yml"), News.Since(Events([.. told[0].Servers.Select(s => Event(s, ActivityKind.Playbook, 100, "Playbook started", "patch.yml"))]), Now.AddDays(-1)).New.Select(n => (n.Text, n.Where)).Single());
        Assert.Equal(("Added the server", "2 servers"), News.Since(Events([Event("db-01", ActivityKind.Config, 100, "Added the server", "10.0.0.5:2222"), Event("web-01", ActivityKind.Config, 99, "Added the server", "10.0.0.6:2222")]), Now.AddDays(-1)).New.Select(n => (n.Text, n.Where)).Single());
    }

    [Fact]
    public void TheFleetInPlainSentences()
    {
        List<Server> servers = [Server("db-01", 0.91), Server("backup-01", null, Health.Offline), .. Enumerable.Range(1, 10).Select(i => Server($"web-{i:00}"))];
        var problems = Problem.Of([Insight("db-01", InsightKind.DiskFull, "db-01 will be full in about 3 days"), Insight("backup-01", InsightKind.Offline, "backup-01 stopped answering")], servers, Events(Event("backup-01", ActivityKind.Offline, 169)), Now);
        var both = $"backup-01 stopped answering at {Wording.Clock(Now.AddMinutes(-169))}, and db-01 will be full in about 3 days";
        Assert.Equal(("Ten of your twelve servers are fine", both), Plainly.Fleet(servers, problems));
        Assert.Equal(("All ten servers are fine", ""), Plainly.Fleet(servers[2..], []));
        Assert.Equal(("Both servers are fine", ""), Plainly.Fleet(servers[2..4], []));
        Assert.Equal(("Your server is fine", ""), Plainly.Fleet(servers[2..3], []));
        Assert.Equal(("No servers yet", "Add the first one, and it shows up here"), Plainly.Fleet([], []));
        Assert.Equal(("One of your two servers is fine", "b needs a look"), Plainly.Fleet([Server("a"), Server("b", 0.4, Health.Attention)], []));
        // Lost without a word from the daemon counts, too, and nothing is counted twice.
        Assert.Equal(("Your server needs you", "backup-01 does not answer"), Plainly.Fleet(servers[1..2], []));
        Assert.Equal(("Both servers need you", both), Plainly.Fleet(servers[..2], problems));
        Assert.Equal(["Your server needs you", "Both servers need you", "All three servers need you"], new[] { 1, 2, 3 }.Select(n => Plainly.Fine(0, n)));
        string Plain(string title) => Problem.Plain(new("i", "db-01", InsightKind.Alert, title, "", [], []), Server("db-01"));
        Assert.Equal(["Will be full in about 3 days", "The CPU is busy", "Nginx has failed", "Db-012 is slow"], new[] { "db-01 will be full in about 3 days", "The CPU of db-01 is busy", "nginx has failed on db-01", "db-012 is slow" }.Select(Plain));
        Assert.Equal("a is slow, and the CPU of b is busy", Plainly.Both(["a is slow", "The CPU of b is busy", "never said"]));
        Assert.All(new[] { InsightKind.Offline, InsightKind.DiskFull, InsightKind.Memory, InsightKind.ServiceFailed }, kind => Assert.NotNull(Advice.Of(kind)));
        Assert.Null(Advice.Of(InsightKind.Update));
    }

    [Fact]
    public void ServersAreNamedWithTheirGroup()
    {
        List<Server> servers = [Server("web-01"), Server("web-02"), Server("stage-01") with { Group = "Staging" }];
        Assert.Equal("web-01, web-02 (Production), stage-01 (Staging)", Wording.Where(["stage-01", "web-02", "web-01"], servers));
        Assert.Equal("web-01 (Production) and 2 more", Wording.Where(["stage-01", "web-02", "web-01"], servers, 1));
        Assert.Equal("gone-01", Wording.Where(["gone-01"], servers));
        Assert.Equal(["340 ms", "3 min 12 s"], new[] { Wording.Took(340), Wording.Took(192_000) });
        Assert.Equal("someone", Wording.Who(null));
    }

    [Fact]
    public void ARunSaysWhatBecameOfEachStep()
    {
        Ansible.PlayTask first = new() { Id = 1, Name = "one", Results = [new() { Task = 1, Server = "a", Status = "changed" }, new() { Task = 1, Server = "b", Status = "failed", Undo = new() { Status = "undone" } }] };
        Ansible.PlayTask ask = new() { Id = 2, Action = "ask", Results = [new() { Task = 2, Server = "a", Status = "running" }, new() { Task = 2, Server = "b", Status = "unreachable" }] };
        Ansible.Run run = new() { State = "running", Servers = ["a", "b"], Plays = [new() { Tasks = [first, ask] }] };
        RunMark Of(Ansible.PlayTask task, string server, bool isAnsible = false) => RunMarks.Of(run, task, task.Results.Find(r => r.Server == server), isAnsible);
        Assert.Equal([RunMark.Changed, RunMark.Back, RunMark.Asking, RunMark.Failed], [Of(first, "a"), Of(first, "b"), Of(ask, "a"), Of(ask, "b")]);
        Assert.Equal((2, "b"), RunMarks.First(run, false));
        ask.Results.Clear();
        Assert.Equal((RunMark.Waiting, RunMark.Running), (Of(ask, "a"), Of(ask, "a", isAnsible: true)));
        run.State = "failed";
        Assert.Equal((RunMark.Never, null), (Of(ask, "a", isAnsible: true), RunMarks.First(run, false)));
        Assert.Equal(("Would change", "Changed"), (RunMark.Changed.Words(true), RunMark.Changed.Words(false)));
    }

    private static List<(string, IReadOnlyList<string>)> Groups(params int[] counts) => [.. counts.Select((count, g) => ($"g{g}", (IReadOnlyList<string>)[.. Enumerable.Range(0, count).Select(i => $"s{g}-{i}")]))];

    [Theory]
    [InlineData(912, 7, 3, 2)]
    [InlineData(700, 7, 3, 2)]
    [InlineData(700, 1, 1, 1)]
    [InlineData(1300, 12, 1, 1, 6)]
    public void TheTreeHasRoomForEveryServer(double width, params int[] counts)
    {
        var tree = TreeShape.Of(Groups(counts), width);
        Assert.NotNull(tree);
        Assert.False(tree.IsFolded);
        Assert.Equal(counts, tree.Groups.Select(g => g.Servers.Count));
        List<double> places = [.. tree.Groups.SelectMany(g => g.Servers).Select(s => s.X)];
        Assert.Equal(places.Order(), places);
        Assert.All(places.Zip(places.Skip(1)), pair => Assert.True(pair.Second - pair.First >= 2 * TreeShape.Radius));
        Assert.All(tree.Groups, g => Assert.True(g.Width >= 111));
        Assert.All(tree.Groups, g => Assert.InRange(g.X, 0, width));
        // Each line ends at its circle.
        Assert.All(tree.Groups.SelectMany(g => g.Servers), s => Assert.Equal((s.X, TreeShape.RowServers - TreeShape.Radius), (s.Line.X3, s.Line.Y3)));
    }

    [Fact]
    public void TheTreeFoldsWithManyServersAndGoesWithoutRoom()
    {
        var many = TreeShape.Of(Groups(100, 120, 80), 912);
        Assert.NotNull(many);
        Assert.True(many.IsFolded);
        Assert.All(many.Groups, g => Assert.Empty(g.Servers));
        Assert.Equal(912 / 2.0, many.Groups[1].X, 3);
        // A small window has only the groups, and a very narrow one nothing.
        Assert.Equal((true, 3), (TreeShape.Of(Groups(7, 3, 2), 540)?.IsFolded, TreeShape.Of(Groups(7, 3, 2), 540)?.Groups.Count));
        Assert.Null(TreeShape.Of(Groups(7, 3, 2), 300));
        Assert.Null(TreeShape.Of([], 900));
        Assert.Null(TreeShape.Of(Groups([.. Enumerable.Repeat(30, 20)]), 900));
        Assert.False(TreeShape.Of(Groups(7, 3, 2), 660)?.HasNames ?? false);
    }

    [Fact]
    public void ASignalKeepsItsSpeed()
    {
        var (points, length) = new Curve(450, 60, 450, 100, 100, 84, 100, 109).Even(24);
        Assert.Equal((24, (450.0, 60.0)), (points.Count, points[0]));
        Assert.Equal(100, points[^1].X, 3);
        Assert.All(points.Zip(points.Skip(1)), pair => Assert.InRange(Math.Sqrt(Math.Pow(pair.Second.X - pair.First.X, 2) + Math.Pow(pair.Second.Y - pair.First.Y, 2)), length / 23 * 0.9, length / 23 * 1.1));
    }
}

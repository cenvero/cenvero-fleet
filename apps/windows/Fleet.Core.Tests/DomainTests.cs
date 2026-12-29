// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Collections.ObjectModel;
using System.Globalization;
using System.Text.Json;

namespace Fleet.Core.Tests;

public sealed class DomainTests
{
    private static readonly DateTimeOffset Now = new(2026, 12, 26, 14, 41, 0, TimeSpan.Zero);

    /// <summary>Does something as on a computer with other settings.</summary>
    private static void In(string culture, Action work)
    {
        var before = CultureInfo.CurrentCulture;
        CultureInfo.CurrentCulture = CultureInfo.GetCultureInfo(culture);
        try { work(); } finally { CultureInfo.CurrentCulture = before; }
    }

    [Fact]
    public void TimesAndNumbersAreAsTheUserHasThem()
    {
        var at = new DateTimeOffset(new DateTime(2026, 12, 24, 15, 5, 0, DateTimeKind.Local));
        In("de-DE", () => Assert.Equal(("15:05", "24. Dez", "1,5 KB"), (Wording.Clock(at), Wording.Day(at).TrimEnd('.'), Numbers.Bytes(1536))));
        In("en-US", () =>
        {
            Assert.Matches("^3:05\\sPM$", Wording.Clock(at));
            Assert.Equal("Dec 24", Wording.Day(at));
        });
    }

    [Theory]
    [InlineData("/srv/shop/a.conf", "a.conf")]
    [InlineData("/tmp/from.bin -> /srv/a & b/copy 1.bin (3 MB)", "copy 1.bin (3 MB)")]
    [InlineData(@"/srv/log.txt -> C:\Users\ada\log 1.txt", "log 1.txt")]
    [InlineData(@"C:\up\from.bin -> /srv/to.bin", "to.bin")]
    [InlineData("/srv/nothing: open /srv/nothing: no such file", "nothing: open /srv/nothing: no such file")]
    [InlineData(@"C:\x\nothing: no such file", "nothing: no such file")]
    [InlineData("/srv/shop/", "shop")]
    [InlineData("/", "/")]
    [InlineData("echo a\necho /b", "echo a echo /b")]
    [InlineData("98% in use", "98% in use")]
    [InlineData("", "")]
    public void ALongPathIsShortInAList(string detail, string brief) => Assert.Equal(brief, new Activity(DateTimeOffset.UnixEpoch, ActivityKind.Transfer, null, "", detail).Brief);

    [Theory]
    [InlineData("direct", "linux", true, true)]
    [InlineData("direct", "windows", false, true)]
    [InlineData("reverse", "linux", false, false)]
    [InlineData("", "linux", true, true)]
    public void AServerThatConnectsByItselfHasNoShellAndNoTunnels(string mode, string os, bool terminal, bool tunnels)
    {
        var server = Read($$"""{"name":"a","status":"online","mode":"{{mode}}","os":"{{os}}"}""");
        Assert.Equal((terminal, tunnels), (server.HasTerminal, server.HasTunnels));
    }

    private static Server Read(string json) => JsonSerializer.Deserialize(json, Json.Default.ServerRow)!.ToServer();

    [Fact]
    public void ServersGetGroupsAndPlainWords()
    {
        var web = Read("""{"name":"w","status":"online","os":"linux","arch":"arm64","tags":{"env":"prod","role":"web"},"metrics":{"cpu_percent":12.5,"disk_percent":40,"uptime_seconds":180000}}""");
        Assert.Equal(("Production", "web", "Linux on arm64", 0.125, null, "2 days", Health.Ok), (web.Group, web.Doing, web.Platform, web.Cpu, web.Memory, web.Uptime, web.Health));
        var gone = Read("""{"name":"g","status":"offline","metrics":{"cpu_percent":12.5}}""");
        Assert.Equal(("No group", "No answer", null, Health.Offline), (gone.Group, gone.Doing, gone.Cpu, gone.Health));
        Assert.Equal(Health.Attention, Read("""{"name":"a","status":"online","alerts":{"critical":0,"warning":1,"info":0}}""").Health);
    }

    [Fact]
    public void AnEventOnSeveralServersIsOnEachRow()
    {
        var several = JsonSerializer.Deserialize("""{"at":"2026-12-26T10:00:00Z","kind":"exec","server":"","servers":["a","b"],"title":"Ran a command","detail":"uptime"}""", Json.Default.Event)!;
        Assert.Equal(["a", "b"], several.ToActivities().Select(e => e.Server));
        var own = JsonSerializer.Deserialize("""{"at":"2026-12-26T10:00:00Z","kind":"config","server":"","title":"x"}""", Json.Default.Event)!;
        Assert.Null(Assert.Single(own.ToActivities()).Server);
        // The list under the time line has it once.
        var past = new Past(Now.AddHours(-24), Now, [], [.. several.ToActivities()]);
        Assert.Equal(["a", "b"], Assert.Single(Told.All(past.Events)).Servers);
    }

    [Fact]
    public void PositionsStayInsideTheHistory()
    {
        var past = new Past(Now, Now.AddSeconds(100), [], []);
        Assert.Equal(0.25, past.Position(Now.AddSeconds(25)));
        Assert.Equal(0, past.Position(Now.AddSeconds(-5)));
        Assert.Equal(1, past.Position(Now.AddSeconds(500)));
        Assert.Equal(0, new Past(Now, Now, [], []).Position(Now));
    }

    [Fact]
    public void ChecksSpeakToAWindow()
    {
        Assert.Equal(("Ansible isn’t on this PC yet", "Fleet can install it. Everything it needs is there."), new Ansible.Check { Name = "ansible-playbook", Detail = "not installed", Hint = "`fleet ansible install` sets it up" }.Words(true));
        Assert.Equal(("This computer runs Windows", "Playbooks cannot be run"), new Ansible.Check { Name = "system", Detail = "this computer runs Windows", Hint = "playbooks cannot be run" }.Words(false));
        Assert.Equal("Your server can run playbooks", new Ansible.Check { Name = "servers", Ok = true, Detail = "all 1 can run playbooks" }.Words(true).Title);
    }

    [Fact]
    public void SentencesAreRight()
    {
        Answer same = new(["a", "b"], "ok", 0, "x"), other = new(["c"], "ok", 0, "y");
        Assert.Equal("Two agree, one is different", Wording.Answers([same, other], 3));
        Assert.Equal("The two differ", Wording.Answers([new(["a"], "ok", 0, "x"), other], 2));
        Assert.Equal("Every server says something else", Wording.Answers([new(["a"], "ok", 0, "x"), new(["b"], "ok", 0, "z"), other], 3));
        Assert.Equal("All agree", Wording.Answers([same], 2));
        Assert.Equal("It did not work", Wording.Answers([new(["a"], "failed", 1, "")], 1));
        Assert.Equal("5 minutes ago", Wording.Ago(Now.AddMinutes(-5), Now));
        Assert.Equal("1 hour ago", Wording.Ago(Now.AddMinutes(-61), Now));
        Assert.Equal("4 days ago", Wording.Ago(Now.AddDays(-4), Now));
    }

    [Fact]
    public void AnswersThatOnlyEndTheirLinesDifferentlyAreTheSame()
    {
        Api.ExecGroup Group(string server, string output) => new() { Servers = [server], Status = "ok", ExitCode = 0, Stdout = output };
        var answers = new[] { Group("windows", "a\r\nb\r\n"), Group("other", "c\n"), Group("linux", "a\nb\n") }.ToAnswers();
        Assert.Equal(["a\nb", "c"], answers.Select(a => a.Output));
        Assert.Equal(["windows", "linux"], answers[0].Servers);
    }

    [Fact]
    public void HiddenCharactersBecomeVisible()
    {
        Assert.Equal("rm -rf \\u{202E}x\\u{000A}ü\\u{00A0}", Wording.Escaped("rm -rf \u202Ex\nü\u00A0"));
    }

    [Theory]
    [InlineData(1, "1 byte")]
    [InlineData(1023, "1023 bytes")]
    [InlineData(1536, "1.5 KB")]
    [InlineData(12_600_000_000, "11.7 GB")]
    [InlineData(354_812_000_000, "330 GB")]
    [InlineData(1_048_540, "1 MB")]
    public void SizesAreShownAsWindowsDoes(long size, string text) => In("en-US", () => Assert.Equal(text, Numbers.Bytes(size)));

    [Fact]
    public void SharesAreWholePercent() => Assert.Equal(("42%", "100%", "–"), (0.416.Percent(), 1.0.Percent(), ((double?)null).Percent()));

    [Fact]
    public void PathsOfBothKindsCanBeWalked()
    {
        Assert.Equal([("var", "/var"), ("log", "/var/log")], new PathStyle(false).Parts("/var/log"));
        Assert.Equal([("C:", @"C:\"), ("Users", @"C:\Users")], new PathStyle(true).Parts(@"C:\Users"));
        Assert.Equal(@"C:\a", new PathStyle(true).Child(@"C:\", "a"));
        Assert.Equal("/srv/a", new PathStyle(false).Child("/srv", "a"));
        Assert.Equal("ada in the app", Wording.Who(@"PC\ada (app)"));
        Assert.Equal(("the token “deploy”", "ada"), (Wording.Who("token:deploy"), Wording.Who("ada")));
        Assert.Equal(("/srv", "/", @"C:\a", @"C:\"), (new PathStyle(false).Parent("/srv/a"), new PathStyle(false).Parent("/srv"), new PathStyle(true).Parent(@"C:\a\b"), new PathStyle(true).Parent(@"C:\a")));
    }

    [Fact]
    public void AnOfflineServerCanBeReconnected()
    {
        var insight = JsonSerializer.Deserialize("""{"id":"offline:a","server":"a","kind":"offline","title":"a is offline","detail":"","actions":[{"id":"ack-alerts","label":"Acknowledge","alert_ids":["x"]}]}""", Json.Default.InsightItem)!.ToInsight();
        Assert.Equal(["reconnect", "ack-alerts"], insight.Steps.Select(s => s.Id));
        Assert.Equal(["x"], insight.Steps[1].Alerts!);
    }

    [Fact]
    public void InsightsHaveTheirTimesAsTheUserReadsThem()
    {
        var insight = JsonSerializer.Deserialize("""{"id":"memory:a","server":"a","kind":"memory","title":"t","detail":"Seen 14:19.","pattern":"Seen {0}, then {1}.","times":["2026-12-26T14:19:00Z","2026-12-20T08:05:00Z"],"actions":[]}""", Json.Default.InsightItem)!.ToInsight();
        string At(string time) => Wording.Moment(DateTimeOffset.Parse(time, System.Globalization.CultureInfo.InvariantCulture), DateTimeOffset.Now);
        Assert.Equal($"Seen {At("2026-12-26T14:19:00Z")}, then {At("2026-12-20T08:05:00Z")}.", insight.Detail);
    }

    /// <summary>A run built from its events is the same as one that was read whole.</summary>
    [Fact]
    public void ARunGrowsWithItsEvents()
    {
        const string head = "\"id\":\"r\",\"playbook\":\"/p/site.yml\",\"name\":\"site.yml\",\"servers\":[\"a\",\"b\"],\"created_at\":\"2026-12-26T10:15:00Z\"";
        var run = JsonSerializer.Deserialize("{" + head + ",\"state\":\"running\",\"recap\":[]}", Json.Default.PlaybookRun)!;
        foreach (var text in new[]
        {
            """{"seq":1,"play":{"id":1,"name":"Web"}}""",
            """{"seq":2,"task":{"id":2,"play":1,"name":"Config"}}""",
            """{"seq":2,"task":{"id":2,"play":1,"name":"Config"}}""",
            """{"seq":3,"result":{"task":2,"server":"a","status":"changed"}}""",
            """{"seq":4,"result":{"task":2,"server":"b","status":"failed","message":"no"}}""",
            """{"seq":5,"output":{"stream":"stderr","text":"warning"}}""",
            "{\"seq\":6,\"run\":{" + head + ",\"state\":\"failed\",\"recap\":[{\"server\":\"b\",\"status\":\"failed\"}]}}",
        }) run = run.Apply(JsonSerializer.Deserialize(text, Json.Default.RunEvent)!);
        Assert.True(run is { IsOver: true, LastSeq: 6, Output.Count: 1, Recap.Count: 1 });
        Assert.Equal(["changed", "failed"], Assert.Single(run.Tasks).Results.Select(r => r.Status));
        Assert.Equal("Run 4 hours ago. 1 of 2 servers finished.", Wording.Run(run, Now));
        run.Recap.Add(new Ansible.Recap { Server = "a", Status = "skipped" });
        Assert.Equal("Run 4 hours ago. 0 of 2 servers finished.", Wording.Run(run, Now));
        (run.State, run.Error) = ("canceled", "the answer to “Go on?” was no");
        Assert.Equal("Run 4 hours ago. It stopped, because the answer to “Go on?” was no.", Wording.Run(run, Now));
        run.Error = null;
        Assert.Equal("Run 4 hours ago, stopped", Wording.Run(run, Now));
    }

    [Fact]
    public void APlaybookRequestUsesTheNamesOfTheDaemonAndHidesItsPassword()
    {
        var request = new Ansible.RunRequest { Playbook = "/p/site.yml", Servers = ["a"], BecomePassword = "hush" };
        Assert.Equal("""{"playbook":"/p/site.yml","servers":["a"],"check":false,"diff":true,"become":false,"become_password":"hush","confirm":false}""", JsonSerializer.Serialize(request, Json.Default.PlaybookRunRequest));
        Assert.DoesNotContain("hush", request.ToString());
    }

    [Fact]
    public void AListChangesOnlyWhereItHasTo()
    {
        ObservableCollection<string> shown = ["a", "b", "c", "d"];
        var changes = 0;
        shown.CollectionChanged += (_, _) => changes++;
        void Become(params string[] wanted) => shown.Become(wanted, s => s[..1], s => s[..1], s => s, (_, _) => { });
        Become("a", "c", "d", "e");
        Assert.Equal(["a", "c", "d", "e"], shown);
        Assert.Equal(2, changes);
        Become("e", "a");
        Assert.Equal(["e", "a"], shown);
    }

    [Fact]
    public void ACourseInWords()
    {
        static List<double?> Day(double value, params (int From, int To, double Value)[] peaks) => [.. Enumerable.Range(0, 48).Select(i => (double?)(peaks.Where(p => i >= p.From && i < p.To).Select(p => (double?)p.Value).FirstOrDefault() ?? value + i % 3 * 0.01))];
        Assert.Equal("Two short peaks today", Wording.Course(Day(0.3, (10, 14, 0.8), (30, 33, 0.7)), 0.3));
        Assert.Equal("Busier than usual", Wording.Course(Day(0.3, (44, 48, 0.8)), 0.8));
        Assert.Equal("Quiet all day", Wording.Course(Day(0.04), 0.04));
        Assert.Equal("High all day", Wording.Course(Day(0.8), 0.8));
        Assert.Equal("Slowly rising", Wording.Course([.. Enumerable.Range(0, 48).Select(i => (double?)(0.4 + i * 0.002))], 0.5));
        Assert.Equal("The curve starts with the next readings", Wording.Course([null, 0.3], 0.3));
        Assert.Equal("No reading yet", Wording.Course(null, null));
    }

    [Fact]
    public void WhatTakesTheSpaceInWords()
    {
        JobItem Item(string path, long gigabytes) => new() { Path = path, Bytes = gigabytes << 30, Folder = true };
        var parts = Known.Largest([Item("/var/log/postgresql", 67), Item("/var/log/journal", 3), Item("/var/lib/postgresql", 45), Item("/usr", 4)], 136L << 30);
        Assert.Equal([("Logs", 70L << 30), ("Databases", 45L << 30), ("The rest", 21L << 30)], parts);
        Assert.Equal(("Windows", "Programs", "data", "Logs"), (Known.Folder(@"C:\Windows"), Known.Folder(@"C:\Program Files (x86)"), Known.Folder("/data"), Known.Folder("/var/log")));
        Assert.Equal((0.5, null), (Wording.Share("Installing 7 of 14"), Wording.Share("Installing updates")));
    }

    private static Server Of(string name, string group, Health health = Health.Ok) => new(name, group, "Debian 13", "", health, 0.1, 0.2, 0.3, "2 days", []);

    [Fact]
    public void AServerHasOneThatBelongsBesideIt()
    {
        List<Server> all = [Of("db-01", "Production"), Of("web-01", "Production", Health.Offline), Of("web-02", "Production"), Of("web-03", "Production"), Of("stage-01", "Staging"), Of("store-01", "Storage", Health.Offline), Of("store-02", "Storage")];
        // Of its group, and as much like it as there is; one that does not answer comes last.
        Assert.Equal("web-03", Pairs.Partner(all, "web-02"));
        Assert.Equal("web-02", Pairs.Partner(all, "web-01"));
        Assert.Equal("web-02", Pairs.Partner(all, "db-01"));
        // Without another one in its group that answers it is any that does.
        Assert.Equal("store-02", Pairs.Partner(all, "stage-01"));
        Assert.NotEqual("store-01", Pairs.Partner(all, "store-02"));
        // The one it was beside last, as long as that is there.
        Assert.Equal("stage-01", Pairs.Partner(all, "db-01", ["db-01", "stage-01"]));
        Assert.Equal("db-01", Pairs.Partner(all, "stage-01", ["db-01", "stage-01"]));
        Assert.Equal("web-02", Pairs.Partner(all, "db-01", ["db-01", "gone"]));
        Assert.Null(Pairs.Partner([all[0]], "db-01"));
    }

    [Fact]
    public void TwoServersAreRemembered()
    {
        List<Server> all = [Of("db-01", "Production"), Of("web-01", "Production", Health.Offline), Of("web-02", "Production"), Of("web-03", "Production")];
        Assert.Equal(("web-03", "web-02"), Pairs.Of(all, ["web-03", "web-02"]));
        // One of them is gone: the other one stays.
        Assert.Equal(("web-03", "web-02"), Pairs.Of(all, ["gone", "web-03"]));
        Assert.Equal(("db-01", "web-02"), Pairs.Of(all, null));
        Assert.Equal(("web-01", "web-02"), Pairs.Of([all[1], all[2]], ["web-01", "web-01"]));
        Assert.Null(Pairs.Of([all[0]], null));
        Assert.Null(Pairs.Of([], ["a", "b"]));
    }
}

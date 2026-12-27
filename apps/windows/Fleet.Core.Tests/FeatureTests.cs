// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json;
using System.Text.Json.Serialization.Metadata;

namespace Fleet.Core.Tests;

/// <summary>The examples of the contract with the daemon have to be readable here, and what the app sends has to be what it says.</summary>
public sealed class FeatureTests
{
    private static FeatureJson All => FeatureJson.Default;
    private static T Read<T>(string json, JsonTypeInfo<T> type) => JsonSerializer.Deserialize(json, type)!;
    private static readonly DateTimeOffset Now = new(2026, 12, 26, 14, 41, 0, TimeSpan.Zero);

    [Fact]
    public void AGlanceComesInParts()
    {
        var glance = Read("""{"tunnels":{"open":3,"first":{"name":"PostgreSQL","server":"db-01","port":5432,"local_port":15432}},"schedules":{"total":6,"servers":4,"as_of":"2026-12-26T10:00:00Z","next":{"name":"backup","server":"db-01","at":"2026-12-27T02:00:00+05:30"}},"files":{"moving":1,"syncs":2},"keys":{"algorithm":"ml-dsa-87","post_quantum":true},"tags":{"env":{"prod":7}},"later":{"unknown":true}}""", All.Glance);
        Assert.Equal((15432, "db-01", true, 2), (glance.Tunnels?.First?.LocalPort, glance.Schedules?.Next?.Server, glance.Keys?.PostQuantum, glance.Files?.Syncs));
        Assert.Null(glance.Secrets);
        Assert.Null(Read("{}", All.Glance).Tunnels);
    }

    [Fact]
    public void TheLimitsOfTheUserCount()
    {
        var limits = Read("""{"cpu":{"warning":70,"critical":92.5},"memory":{"warning":85,"critical":95},"disk":{"warning":85,"critical":95},"repeat_hours":6,"usual":{"cpu":{"warning":80,"critical":90}}}""", ManageJson.Default.Limits);
        Assert.Equal(Limits.Usual with { Cpu = new(70, 92.5) }, limits);
        Assert.Equal([false, true, false], new[] { new Reading(0.69, limits.Cpu).IsHigh, new Reading(0.70, limits.Cpu).IsHigh, new Reading(0.92, limits.Cpu).IsUrgent });
    }

    [Fact]
    public void WhatHappensNow()
    {
        var items = Read("""{"items":[{"id":"a","kind":"guard","title":"New firewall rules","server":"web-02","state":"waiting","until":"2026-12-26T10:04:32Z"},{"id":"7","kind":"job","title":"Import","servers":["a","b"],"state":"running","started":"2026-12-26T10:00:00Z"}]}""", All.NowList).Items!;
        Assert.NotNull(items[0].Until);
        Assert.Null(items[0].Progress);
        Assert.Equal(["a", "b"], items[1].Servers!);
    }

    [Fact]
    public void WorkingThings()
    {
        var tunnel = Read("""{"tunnels":[{"id":"t1","name":"PostgreSQL","server":"db-01","host":"127.0.0.1","port":5432,"local_port":15432,"state":"open","since":"2026-12-26T10:00:00Z","keep":true,"connections":2,"sent":120400,"received":8812000}]}""", All.TunnelList).Tunnels![0];
        Assert.True(tunnel is { IsOpen: true, IsActive: true, Keep: true, Address: "127.0.0.1:15432", Traffic: 8932400 });
        var schedules = Read("""{"schedules":[{"server":"db-01","name":"backup","schedule":"0 2 * * *","command":"/usr/local/bin/backup","words":"Every day at 02:00","next":["2026-12-27T02:00:00+05:30"],"zone":"Asia/Kolkata","managed":true}],"servers":[{"server":"db-01","as_of":"2026-12-26T10:00:00Z"},{"server":"backup-01","error":"No answer"}],"refreshing":false}""", All.ScheduleList);
        Assert.True(schedules.Schedules![0] is { Id: "db-01/backup", Times: "0 2 * * *", Managed: true });
        Assert.Equal("No answer", schedules.Servers![1].Error);
        Assert.True(Read("""{"guards":[{"id":"web-02-1","server":"web-02","state":"waiting"}]}""", All.GuardList).Guards![0].IsWaiting);
    }

    [Theory]
    [InlineData("\"status\":\"running\"", "Running", false)]
    [InlineData("\"status\":\"done\",\"exit_code\":0", "Done", false)]
    [InlineData("\"status\":\"done\",\"exit_code\":3", "Failed, exit 3", true)]
    [InlineData("\"status\":\"stopped\",\"stopped_by\":\"ada\"", "Stopped", false)]
    [InlineData("\"status\":\"lost\"", "Lost", true)]
    public void AJobSaysHowItEnded(string rest, string words, bool failed)
    {
        var job = Read($$$"""{"job":{"id":7,"name":"","server":"a","command":"sleep 5","started":"2026-12-26T10:00:00Z",{{{rest}}}}}""", All.BackgroundJobAnswer).Job;
        Assert.Equal((words, failed, "sleep 5", words != "Running"), (job.Words, job.Failed, job.Title, job.IsOver));
    }

    [Fact]
    public void ANewScheduleSaysThatItIsNew()
    {
        Assert.Equal("""{"servers":["a"],"name":"n","schedule":"0 2 * * *","command":"c","previous":null,"confirmed":false}""", JsonSerializer.Serialize(new Feature.ScheduleOrder(["a"], "n", "0 2 * * *", "c"), All.ScheduleOrder));
        Assert.Contains("\"previous\":{\"server\":\"a\",\"name\":\"n\",\"schedule\":\"0 1 * * *\",\"command\":\"b\"}", JsonSerializer.Serialize(new Feature.ScheduleOrder(["a"], "n", "0 2 * * *", "c") { Previous = new("a", "n", "0 1 * * *", "b") }, All.ScheduleOrder), StringComparison.Ordinal);
        Assert.Equal("""{"name":"n","value":"v","new":true}""", JsonSerializer.Serialize(new Feature.SecretValue("n", "v", true), All.SecretValue));
    }

    [Theory]
    [InlineData("0 2 * * *", "daily", "Every day at 02:00")]
    [InlineData("30 4 * * 0", "weekly", null)]
    [InlineData("15 6 31 * *", "monthly", "Day 31 of each month at 06:15")]
    [InlineData("0 * * * *", "hourly", "Every hour")]
    [InlineData("5 * * * *", "hourly", "Every hour at minute 5")]
    [InlineData("*/5 * * * *", "custom", "*/5 * * * *")]
    [InlineData("0 2 * 1 *", "custom", "0 2 * 1 *")]
    [InlineData("0 24 * * *", "custom", "0 24 * * *")]
    [InlineData("@daily", "custom", "@daily")]
    public void TimesAreChosenOrWrittenDown(string expression, string every, string? words)
    {
        var timing = Timing.Read(expression);
        Assert.Equal((every, expression), (timing.Every, timing.Expression));
        if (words is not null) Assert.Equal(words, timing.Words);
    }

    [Fact]
    public void TheNextRunIsSaidByTheClockOfTheServer()
    {
        // 02:00 in India is still the evening of the same day here.
        Assert.Equal("Tomorrow 02:00", Timing.When(DateTimeOffset.Parse("2026-12-27T02:00:00+05:30", null), Now));
        Assert.Equal("Today 02:00", Timing.When(DateTimeOffset.Parse("2026-12-27T02:00:00+05:30", null), Now.AddHours(6)));
    }

    /// <summary>What an access is said to do has to be what Fleet lets it do.</summary>
    [Fact]
    public void RightsAreSaidAsTheyAre()
    {
        // On its list, but whoever may not change anything cannot run a command.
        var useless = new Rights(["exec", "logs"], [], true, false, true);
        Assert.Equal(["Read logs"], useless.May);
        Assert.Equal(["Run commands", "Change anything"], useless.MayNot);
        var pipeline = new Rights(["exec", "job", "service"], ["tunnel"], true, true, true);
        Assert.Equal(["Run commands", "Start, stop and restart services"], pipeline.May);
        Assert.Equal(["Open tunnels"], pipeline.MayNot);
        Assert.Equal("Read only", new Rights([], [], true, false, true).Short);
        Assert.Equal("Everything", new Rights([], [], false, false, false).Short);
        Assert.Equal("Nothing", new Rights(["exec"], ["exec"], false, true, true).Short);
        // Each tick is said back with the same words.
        foreach (var right in Right.All)
        {
            var back = new Rights(right.Commands, [], true, right.Changes, true);
            Assert.Contains(right.Title, back.May);
            if (!right.Changes) Assert.Equal([right.Title], back.May);
        }
        Assert.Equal(["files", "playbooks", "commands"], Right.All.Where(r => r.IsFullControl).Select(r => r.Id));
    }

    [Fact]
    public void Safety()
    {
        var token = Read("""{"tokens":[{"prefix":"a1b2c3d4","name":"Build assistant","kind":"agent","servers":["build-01"],"groups":[],"allow_commands":["logs"],"deny_commands":[],"allow_secrets":[],"read_only_default":true,"destructive_allowed":false,"scoped":true,"created":"2026-12-26T10:00:00Z","expires":"2027-01-02T14:41:00Z","use":{"count":41,"last":"2026-12-26T09:00:00Z"}}]}""", All.TokenList).Tokens![0];
        Assert.Equal((41, "AI agent", "build-01", "in 7 days", "Expired"), (token.Use?.Count, token.Who, token.Where([]), token.Expiry(Now), token.Expiry(Now.AddDays(8))));
        // A group is called by its name, and tags without one are said as they are.
        var shop = new Server("a", "", "", "", Health.Ok, null, null, null, "", []).Retag(new TagSet { ["group"] = "shop" });
        Assert.Equal("Shop, role=db, build-01", (token with { Groups = ["group=shop", "role=db"] }).Where(ServerGroup.Of([shop])));
        Assert.Equal("""{"servers":["a","b"],"tags":{"group":"Shop","env":""}}""", JsonSerializer.Serialize(new(["a", "b"], new TagSet { ["group"] = "Shop", ["env"] = "" }), All.TagOrder));
        // One from before there were limits says nothing about them.
        Assert.Equal("Everything", Read("""{"prefix":"a","name":"b","scoped":false,"created":"2026-12-26T10:00:00Z"}""", All.Token).Rights.Short);
        var rules = Read("""{"never":["rm -rf /"],"ask":["reboot"],"hide":["pin=\\d+"],"hide_usual":true}""", All.Rules);
        Assert.True(rules is { HideUsual: true, Count: 3, Hide: [@"pin=\d+"] });
        Assert.Equal(["reboot", "halt"], rules.With("ask", ["reboot", "halt"]).Ask);
        Assert.Equal("Release", Read("""{"secrets":[{"name":"deploy-token","created":"2026-12-26T10:00:00Z","used_by":[{"kind":"playbook","name":"Release"}]}]}""", All.SecretsList).Secrets![0].UsedBy![0].Name);
        var keys = Read("""{"keys":[{"algorithm":"ed25519","post_quantum":false,"fingerprint":"SHA256:i","role":"identity","current":true},{"algorithm":"mldsa44-ed25519","post_quantum":true,"fingerprint":"SHA256:x","role":"sign-in","since":"2026-12-26T10:00:00Z","current":true}],"servers":[{"server":"web-01","state":"current"}]}""", All.KeyReport);
        Assert.Equal("SHA256:x", keys.SignIn?.Fingerprint);
        var plan = Read("""{"algorithm":"ed25519","post_quantum":false,"direct":["a"],"reverse":[],"own":[],"offline":["b"],"on_old_key":[],"interrupted":false,"moving":true,"can_move":true,"blockers":[]}""", All.KeyPlan);
        Assert.True(plan is { CanMove: true, Interrupted: false, Moving: true, Offline: ["b"] });
    }

    [Fact]
    public void TheLogComesInPages()
    {
        var page = Read("""{"entries":[{"id":"80412-f01409ac","at":"2026-12-26T09:00:00Z","who":"ada (app)","action":"Restarted nginx","code":"service.restart","kind":"service","server":"web-01","target":"web-01/nginx","detail":"x"}],"more":true,"next":"80412"}""", All.LogPage);
        Assert.True(page is { More: true, Next: "80412", Entries: [{ Kind: "service" }] });
        Assert.Equal(["Entry 4 is missing"], Read("""{"supported":true,"intact":false,"entries":9,"unchecked":2,"problems":["Entry 4 is missing"],"checked_at":"2026-12-26T09:00:00Z"}""", All.LogProof).Problems!);
    }

    [Fact]
    public void WhatHasChangedInAFile()
    {
        var lines = DiffLine.Read("--- before\n+++ now\n@@ -8,3 +8,4 @@ server\n same\n-old\n+new\n+\n--- a remark\n\\ No newline at end of file\n");
        Assert.Equal("@ -++-", new string([.. lines.Select(l => l.Kind)]));
        Assert.Equal(["Line 8", "same", "old", "new", "", "-- a remark"], lines.Select(l => l.Text));
        Assert.Empty(DiffLine.Read(""));
    }

    [Fact]
    public void PortsOfAServer()
    {
        var answer = Read("""{"server":"db-01","ports":[{"port":2222,"protocol":"tcp","open":true,"listening":true,"program":"fleet-agent","name":"Fleet","from":"anywhere","yours":true},{"port":6000,"to":6010,"protocol":"udp","listening":true}],"firewall":{"enabled":true,"kind":"ufw"},"as_of":"2026-12-26T10:00:00Z","refreshing":false}""", All.PortsReport);
        Assert.True(answer.Ports![0] is { Yours: true, Shown: "2222", What: "Fleet", Open: true });
        // Where nobody can tell whether it is open, nothing is claimed.
        Assert.True(answer.Ports[1] is { Open: null, Shown: "6000–6010 UDP" });
        Assert.True(answer.Firewall is { Enabled: true, Kind: "ufw" });
    }

    [Fact]
    public void LookingAfterThings()
    {
        var health = Read("""{"servers":[{"server":"db-01","state":"problem","checks":[{"id":"disk","state":"problem","title":"The disk is nearly full","detail":"91% of 160 GB","fix":{"task":"disk-space"}}],"as_of":"2026-12-26T10:00:00Z"},{"server":"backup-01","state":"unknown","checks":[],"error":"No answer"}],"refreshing":false}""", All.HealthReport);
        Assert.Equal(("disk-space", "No answer"), (health.Servers![0].Checks![0].Fix?.Task, health.Servers[1].Error));
        Assert.Equal("web-01", Read("""{"servers":[{"server":"web-01","state":"ok","checks":[]}],"refreshing":false}""", All.DoctorAnswer).Row?.Server);
        Assert.Equal("web-01", Read("""{"server":"web-01","state":"ok","checks":[]}""", All.DoctorAnswer).Row?.Server);
        var watched = Read("""{"servers":[{"server":"web-01","captured":"2026-12-26T10:00:00Z","files":[{"path":"/etc/a","state":"missing","why":"The agent may not read it"}]}]}""", All.WatchReport);
        Assert.True(watched.Servers![0].Files![0] is { IsAsItWas: false, Why: not null });
        var machine = Read("""{"servers":[{"server":"web-01","os":"Debian GNU/Linux","os_version":"13","cpu_count":4,"memory_bytes":16777216000,"public_ips":["198.51.100.7"],"private_ips":["10.0.0.5"]}]}""", All.MachineList).Servers![0];
        Assert.Equal(("Debian GNU/Linux 13", null), (machine.System, machine.DiskBytes));
        Assert.Equal(["198.51.100.7", "10.0.0.5"], machine.Addresses);
    }

    [Fact]
    public void AWatchedFileSaysWhatIsWithIt()
    {
        var files = Read("""
            {"servers":[{"server":"web-01","files":[
            {"path":"/a","state":"changed","seen":"2026-12-26T09:15:00Z","changes":["belongs to www-data now, not to root","everybody may write to it now (0666, before 0644)"]},
            {"path":"/b","state":"unchanged","link":"/c"},{"path":"/d","state":"unchanged","content_only":true},
            {"path":"/e","state":"changed","why":"The link belongs to ada"},{"path":"/f","state":"unknown","why":"Somebody could have led the name to another file"},{"path":"/g","state":"missing"}]}]}
            """, All.WatchReport).Servers![0].Files!;
        Assert.Equal(["belongs to www-data now, not to root", "everybody may write to it now (0666, before 0644)"], files[0].Changes!);
        Assert.Equal(("/c", null, false, true), (files[1].Link, files[0].Link, files[1].ContentOnly, files[2].ContentOnly));
        // A link of somebody else is neither right nor put back here, and what could not be looked at is no change.
        Assert.Equal([true, false, false, false, false, true], files.Select(f => f.CanBeDecided));
        Assert.Equal([true, false, false, true, false, true], files.Select(f => f.HasChanged));
        Assert.Equal((true, "Only the content was captured"), Read("""{"changed":true,"guard":{"id":"x"},"note":"Only the content was captured"}""", All.ChangeAnswer) is var answer ? (answer.Changed, answer.Note) : default);
    }

    [Fact]
    public void Folders()
    {
        var diff = Read("""{"only_a":[{"path":"new","folder":true,"files":12,"bytes":48000}],"only_b":[],"different":[{"path":"index.html","bytes_a":2048,"bytes_b":2050,"folder_a":true}],"same":[],"unsure":[],"counts":{"only_a":1,"only_b":0,"different":1,"same":0,"unsure":0},"more":false,"skipped":0}""", All.FolderDiff);
        Assert.True(diff is { OnlyA: [{ Files: 12, Folder: true }], Different: [{ BytesB: 2050, FolderA: true }], Counts.OnlyA: 1 });
        var sync = Read("""{"syncs":[{"id":"k3","server":"web-01","local":"/a","remote":"/b","from":"local","no_delete":false,"keep":true,"state":"held","held":300,"held_why":"That is a lot"}]}""", All.SyncList).Syncs![0];
        Assert.True(sync is { Held: 300, HeldWhy: "That is a lot", NoDelete: false, Keep: true });
    }

    [Fact]
    public void AQuestionSaysWhatAYesMeans()
    {
        var error = JsonSerializer.Deserialize("""{"error":{"code":"confirm-required","message":"Really?","conditions":[{"label":"This would run","value":"reboot","code":true}]}}""", Json.Default.ErrorAnswer)!.Error!;
        Assert.Equal(("This would run", "reboot"), (error.Conditions![0].Label, error.Conditions[0].Value));
    }
}

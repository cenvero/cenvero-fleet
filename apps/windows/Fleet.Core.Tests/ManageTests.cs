// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json;
using System.Text.Json.Serialization.Metadata;

namespace Fleet.Core.Tests;

/// <summary>What one arranges once: the examples of the contract can be read, and what the app sends is what it asks for.</summary>
public sealed class ManageTests
{
    private static ManageJson All => ManageJson.Default;
    private static T Read<T>(string json, JsonTypeInfo<T> type) => JsonSerializer.Deserialize(json, type)!;

    private static string Write<T>(T value, JsonTypeInfo<T> type) => JsonSerializer.Serialize(value, type);

    [Fact]
    public void ASettingIsOnOrOffANumberOrAText()
    {
        var settings = Read("""
            {"settings":[{"key":"metrics-interval","section":"Servers","title":"Measure servers","help":"How often","kind":"choice","value":"1m","default":"1m","choices":[{"value":"30s","title":"Every 30 seconds"},{"value":"1m","title":"Every minute"}],"restart":true},
            {"key":"edit-backups","section":"Files","title":"Earlier versions","help":"How many","kind":"number","value":3,"default":3,"min":0,"max":100},
            {"key":"app.enabled","section":"This computer","title":"Apps may connect","help":"The apps","kind":"switch","value":true,"default":true,"warning":"No app can connect then"}]}
            """, All.SettingList).Settings!;
        Assert.True(settings[0] is { Text: "1m", Restart: true, Choices: [_, { Title: "Every minute" }], Min: null });
        Assert.True(settings[1] is { Number: 3, Min: 0, Max: 100, Restart: false, IsOn: false });
        Assert.True(settings[2] is { IsOn: true, Number: 0, Warning.Length: > 0 });
        // What was there before goes back exactly as it was read.
        Assert.Equal("""{"key":"edit-backups","value":5,"previous":3,"confirmed":false}""", Write(new(settings[1].Key, ManageJson.Value(5), settings[1].Value, false), All.SettingOrder));
        Assert.Equal("""{"key":"app.enabled","value":false,"previous":true,"confirmed":true}""", Write(new(settings[2].Key, ManageJson.Value(false), settings[2].Value, true), All.SettingOrder));
        Assert.True(Read("""{"setting":{"key":"a","section":"b","title":"c","help":"d","kind":"text","value":"0.0.0.0:9443"},"restart":true}""", All.SettingAnswer) is { Restart: true, Setting.Text: "0.0.0.0:9443" });
    }

    [Fact]
    public void LimitsGoWithThoseThatWereRead()
    {
        var limits = Read("""{"cpu":{"warning":80,"critical":90},"memory":{"warning":85,"critical":95},"disk":{"warning":85,"critical":95},"repeat_hours":6,"usual":{"cpu":{"warning":80,"critical":90}}}""", All.WarnLimits);
        var now = limits with { Disk = limits.Disk with { Warning = 71 } };
        Assert.NotEqual(limits, now);
        Assert.Equal(limits, now with { Disk = limits.Disk with { } });
        Assert.Equal("""{"cpu":{"warning":80,"critical":90},"memory":{"warning":85,"critical":95},"disk":{"warning":71,"critical":95},"repeat_hours":6,"previous":{"cpu":{"warning":80,"critical":90},"memory":{"warning":85,"critical":95},"disk":{"warning":85,"critical":95},"repeat_hours":6}}""",
            Write(new(now.Cpu, now.Memory, now.Disk, now.RepeatHours, limits), All.WarnLimitsOrder));
    }

    [Fact]
    public void AnAddressIsOnlySentWhenItIsNew()
    {
        var list = Read("""{"targets":[{"id":"k3v9q2mxw7ab","kind":"webhook","shown":"127.0.0.1:8080/…","events":["offline","job-failed","later"],"internal":true,"signed":false}],"events":[{"id":"offline","title":"A server stops answering"},{"id":"job-failed","title":"A job fails"}]}""", All.NoticeList);
        var target = list.Targets![0];
        // A kind of news that this app does not know has no words.
        Assert.Equal(("A server stops answering, A job fails", true), (list.About(target), target.Internal));
        Assert.Equal("""{"id":"k3v9q2mxw7ab","kind":"webhook","events":["offline"],"internal":true}""", Write(new(target.Id, target.Kind, null, ["offline"], target.Internal), All.NoticeOrder));
        Assert.Equal("""{"kind":"slack","url":"https://hooks.example.com/x","events":["offline"],"internal":false}""", Write(new(null, "slack", "https://hooks.example.com/x", ["offline"], false), All.NoticeOrder));
        Assert.True(Read("""{"arrived":false,"error":"403"}""", All.NoticeTest) is { Arrived: false, Error: "403" });
    }

    [Fact]
    public void Backups()
    {
        var list = Read("""{"backups":[{"file":"/b/fleet-backup-20261226-020000.tar.gz","created":"2026-12-26T02:00:00Z","bytes":48000000,"scheduled":true}],"schedule":{"every":"day","keep":7,"folder":"/b","next":"2026-12-27T02:00:00Z"},"making":false}""", All.BackupList);
        Assert.True(list is { Making: false, Backups: [{ Bytes: 48000000, Scheduled: true }], Schedule: { Every: "day", Keep: 7, Next: not null, Error: null } });
        Assert.Equal("{}", Write(new(), All.BackupPlace));
        Assert.Equal("Can be restored: 12 servers, keys, secrets, made with Fleet v3.0.0", Read("""{"created":"2026-12-26T02:00:00Z","bytes":48000000,"version":"v3.0.0","alias":"fleet","servers":12,"keys":true,"secrets":true}""", All.BackupContents).Words);
        Assert.Equal("Can be restored: 1 server", Read("""{"created":"2026-12-26T02:00:00Z","bytes":1,"servers":1}""", All.BackupContents).Words);
        Assert.Equal("It is from a newer Fleet", Read("""{"created":"2026-12-26T02:00:00Z","bytes":1,"servers":1,"keys":true,"problem":"It is from a newer Fleet"}""", All.BackupContents).Words);
    }

    [Fact]
    public void ANewScriptSaysThatItIsNew()
    {
        var script = Read("""{"scripts":[{"name":"backup-postgres","title":"Back up PostgreSQL","lines":14,"changed":"2026-12-20T09:00:00Z"},{"name":"plain","lines":1,"changed":"2026-12-20T09:00:00Z"}]}""", All.ScriptList).Scripts!;
        Assert.Equal(("Back up PostgreSQL", "plain", null), (script[0].Heading, script[1].Heading, script[0].Text));
        Assert.Equal("""{"name":"a","text":"b","new":true}""", Write(new("a", "b", true, null), All.ScriptOrder));
        Assert.Equal("""{"name":"a","text":"b","new":false,"previous":"c"}""", Write(new("a", "b", false, "c"), All.ScriptOrder));
        Assert.Equal("""{"name":"a","servers":["db-01"],"confirmed":false}""", Write(new("a", ["db-01"], false), All.ScriptRun));
    }

    [Fact]
    public void ATemplateComesBackAsItWas()
    {
        Assert.True(Read("""{"templates":[{"name":"web","description":"Web server basics","services":2,"ports":[80,443],"rules":0,"used_by":["web-01"]}]}""", All.TemplateList).Templates is [{ Services: 2, Ports: [80, 443], UsedBy: ["web-01"], Error: null }]);
        var json = """{"name":"web","description":"Basics","services":[{"name":"nginx","critical":true,"log_path":"/var/log/nginx/access.log","action":"restart"}],"ports":[80,443],"rules":[],"firewall":true}""";
        var template = Read($$"""{"template":{{json}}}""", All.TemplateAnswer).Template;
        Assert.Equal(json, Write(template, All.TemplateText));
        var order = Write(new("web", null, [new("cron")], [], [], null, true, null), All.TemplateOrder);
        // What stays as it is and what is not there is left out.
        Assert.Equal("""{"name":"web","services":[{"name":"cron","critical":false}],"ports":[],"rules":[],"new":true}""", order);
        Assert.EndsWith($$""","new":false,"previous":{{json}}}""", Write(new("web", "Mine", [], [], [], null, false, template), All.TemplateOrder), StringComparison.Ordinal);
        var plan = Read("""{"steps":[{"title":"Open port 80","state":"same"},{"title":"Look after the service nginx","state":"new"}],"changes":1}""", All.TemplatePlan);
        Assert.Equal([true, false], plan.Steps!.Select(s => s.IsThere));
    }

    [Theory]
    [InlineData("\"updated\":2,\"current\":10,\"failed\":0", "2 updated")]
    [InlineData("\"updated\":2,\"current\":9,\"failed\":1", "1 did not work")]
    [InlineData("\"updated\":0,\"current\":12,\"failed\":0", "all were up to date")]
    public void ARoundSaysHowItWent(string round, string words)
    {
        var rounds = Read($$$"""{"enabled":true,"updates":true,"running":false,"next":"2026-12-26T11:00:00Z","last":{"at":"2026-12-26T10:00:00Z",{{{round}}},"left":0,"failed_on":[]}}""", All.AgentRounds);
        Assert.Equal((words, true, null), (rounds.Last?.Words, rounds.Enabled, rounds.Why));
    }

    [Fact]
    public void AgentsAndThoseWhoConnect()
    {
        var agents = Read("""{"version":"v3.0.0","agents":[{"server":"web-01","version":"v2.7.0","state":"old","seen":"2026-12-26T09:58:00Z"},{"server":"db-01","state":"unknown","offline":true}]}""", All.AgentList);
        Assert.True(agents is { Version: "v3.0.0", Agents: [{ State: "old", Offline: false }, { Version: null, Offline: true }] });
        Assert.Equal("""{"servers":["web-01"],"at_once":1,"confirmed":true}""", Write(new(["web-01"], 1, true), All.AgentOrder));
        var waiting = Read("""{"servers":[{"server":"web-09","state":"waiting","until":"2026-12-27T10:00:00Z"},{"server":"web-08","state":"arrived","arrived":"2026-12-26T10:00:00Z"}],"listening":true,"port":9443,"addresses":["192.0.2.10"]}""", All.Enrolling);
        Assert.Equal((false, true, false), (waiting.HasArrived("web-09"), waiting.HasArrived("web-08"), waiting.HasArrived("web-07")));
        // A build without a release has no line, only the way by hand.
        var byHand = Read("""{"server":"web-09","code":"c","until":"2026-12-27T10:00:00Z","controller":"fleet.example.com:9443","fingerprint":"SHA256:x","note":"This is a development build","by_hand":"sudo fleet-agent reverse"}""", All.Enrollment);
        Assert.Equal(("sudo fleet-agent reverse", null), (byHand.Paste, byHand.Line));
        Assert.Equal("f=x", Read("""{"server":"a","code":"c","until":"2026-12-27T10:00:00Z","line":"f=x","script":"#!/bin/sh","by_hand":"b"}""", All.Enrollment).Paste);
        Assert.Equal("""{"name":"web-09","confirmed":false}""", Write(new("web-09", null, false), All.EnrollOrder));
    }

    [Theory]
    [InlineData("current", "Knows Fleet")]
    [InlineData("old", "Knows an older Fleet")]
    [InlineData("changed", "Somebody has changed its instructions")]
    [InlineData("none", "Does not know Fleet")]
    public void AHelperSaysWhatItKnows(string state, string words) =>
        Assert.Equal(words, Read($$$"""{"agents":[{"id":"claude","name":"Claude Code","found":true,"state":"{{{state}}}","files":[]}]}""", All.HelperList).Agents![0].Words);
}

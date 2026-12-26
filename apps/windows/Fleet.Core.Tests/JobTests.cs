// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json;

namespace Fleet.Core.Tests;

public sealed class JobTests
{
    private static JobRun Run(string json) => JsonSerializer.Deserialize(json, Json.Default.JobRun)!;
    private static JobResult Result(string json) => JsonSerializer.Deserialize(json, Json.Default.JobResult)!;

    [Fact]
    public void ARunFollowsItsResults()
    {
        var now = Run("""{"id":"1","task":"service","title":"Service","params":{"unit":"nginx.service","action":"restart"},"state":"running","started_at":"2026-12-26T10:00:00Z","total":2,"results":[{"server":"a","state":"pending"},{"server":"b","state":"pending"}]}""");
        Assert.Equal(("Restarting nginx", 0.0, false, "2 servers"), (now.Words, now.Progress, now.IsOver, now.Where(now.StartedAt)));
        now.Apply(Result("""{"server":"b","state":"failed","summary":"No answer","value":null}"""));
        now.Apply(Result("""{"server":"a","state":"done","summary":"Restarted"}"""));
        Assert.Equal((1.0, 1), (now.Progress, now.Problems));
        Assert.Equal(["a", "b"], now.Results.Select(r => r.Server));
        now.End(Run("""{"id":"1","task":"service","title":"","state":"done","started_at":"2026-12-26T10:00:00Z","ended_at":"2026-12-26T10:00:03Z","total":2}"""));
        Assert.Equal(("Restarted nginx", 2, JobState.Failed), (now.Words, now.Results.Count, now.Sign));
        Assert.Equal("2 servers, 5 minutes ago, 1 with a problem", now.Where(now.StartedAt.AddMinutes(5)));
    }

    [Theory]
    [InlineData("cancelled", "done", "Stopped: installing updates")]
    [InlineData("done", "failed", "Installing updates did not work")]
    [InlineData("done", "done", "Updates installed")]
    public void AnEndHasItsWords(string state, string result, string words) =>
        Assert.Equal(words, new JobRun { Task = "install-updates", State = state, Total = 1, Results = [new() { Server = "a", StateName = result }] }.Words);

    [Fact]
    public void AStateFromTheFutureIsNoError()
    {
        var result = Result("""{"server":"a","state":"waiting-for-godot"}""");
        Assert.Equal((JobState.Running, "Working"), (result.State, result.Words));
        Assert.Equal("Waiting for its turn", Result("""{"server":"a","state":"pending","summary":""}""").Words);
    }

    [Fact]
    public void TheCommonAnswerComesFirst()
    {
        JobResult Has(string server, string? text) => new() { Server = server, StateName = text is null ? "failed" : "done", Value = new() { Text = text } };
        var answers = Jobs.Compared([Has("c", "1.28"), Has("a", "1.30"), Has("x", null), Has("b", "1.30")]);
        Assert.Equal(["1.30", "1.28"], answers.Select(a => a.Text));
        Assert.Equal(["a", "b"], answers[0].Servers);
        Assert.Equal("c is different", Jobs.Difference(answers));
        Assert.Equal("All the same", Jobs.Difference(Jobs.Compared([Has("a", "1"), Has("b", "1")])));
        Assert.Equal("Every one is different", Jobs.Difference(Jobs.Compared([Has("a", "1"), Has("b", "2")])));
        Assert.Equal("Two are different", Jobs.Difference(Jobs.Compared([Has("a", "1"), Has("b", "1"), Has("c", "2"), Has("d", "3")])));
    }

    private static Server Server(string name, Health health = Health.Ok) => new(name, "", "", "", health, null, null, null, "", []);
    private static JobRun Updates(string task, int hour, string json) => new() { Task = task, State = "done", StartedAt = new(2026, 12, 26, hour, 0, 0, TimeSpan.Zero), Total = 1, Results = [Result(json)] };

    [Fact]
    public void UpdatesAreToldInOneLine()
    {
        var found = Updates("check-updates", 10, """{"server":"a","state":"done","summary":"31 updates","value":{"count":31,"security":9,"restart_needed":true,"names":["nginx","openssl","linux-image","vim"]}}""");
        var row = UpdateRow.Of(Server("a"), [found]);
        Assert.Equal((31, 9, true, "9 for security: nginx, openssl, linux-image and 28 more"), (row.Count, row.Security, row.NeedsRestart, row.Words));

        // While they are installed the number stays; afterwards it is gone, until somebody looks again.
        var going = Updates("install-updates", 11, """{"server":"a","state":"running","summary":"Installing 9 of 31"}""");
        row = UpdateRow.Of(Server("a"), [going, found]);
        Assert.Equal((31, true, false, "Installing 9 of 31"), (row.Count, row.IsInstalling, row.NeedsRestart, row.Words));
        var done = Updates("install-updates", 11, """{"server":"a","state":"done","summary":"31 updates installed","value":{"count":31,"restart_needed":true}}""");
        row = UpdateRow.Of(Server("a"), [done, found]);
        Assert.Equal((0, true, "31 updates installed"), (row.Count, row.NeedsRestart, row.Words));
        var again = Updates("check-updates", 12, """{"server":"a","state":"done","summary":"Up to date","value":{"count":0,"security":null}}""");
        Assert.Equal((0, false, "Up to date"), (UpdateRow.Of(Server("a"), [again, done, found]).Count, UpdateRow.Of(Server("a"), [again, done, found]).NeedsRestart, UpdateRow.Of(Server("a"), [again, done, found]).Words));
        Assert.Equal("Not asked yet", UpdateRow.Of(Server("b"), [found]).Words);
        Assert.Equal("No answer", UpdateRow.Of(Server("b", Health.Offline), [found]).Words);
    }

    [Fact]
    public void ServicesAndPortsHaveNamesForPeople()
    {
        Assert.Equal(("SSH", "my-app", "HTTPS", "Port 4711"), (Known.Service("ssh.service"), Known.Service("my-app.service"), Known.Port(443), Known.Port(4711)));
        Assert.True(Known.Matters(new() { Name = "nginx.service", ActiveState = "active" }));
        Assert.True(Known.Matters(new() { Name = "my-app.service", Failed = true }));
        Assert.False(Known.Matters(new() { Name = "my-app.service", ActiveState = "active" }));
    }

    [Fact]
    public void ANewServersPasswordIsOnlyInTheRequest()
    {
        var server = new NewServer { Name = "a", Address = "b", User = "root", Password = "hush" };
        Assert.Equal("""{"name":"a","address":"b","port":22,"user":"root","password":"hush","sudo":false}""", JsonSerializer.Serialize(server, Json.Default.NewServer));
        Assert.DoesNotContain("hush", server.ToString());
    }

    [Theory]
    [InlineData("verify release manifest: download manifest signature: unexpected manifest signature status 404 Not Found", "There is no release for this PC yet. Try again another day.")]
    [InlineData("download the app's archive: Get \"https://x\": dial tcp: lookup x: no such host", "The update server can’t be reached. Is this PC online?")]
    [InlineData("the app's archive does not have the SHA-256 of the manifest", "The download did not pass the check of its signatures. Nothing was changed.")]
    [InlineData("you may not change the folder C:\\x: mkdir: Access is denied.", "Windows does not let you change the folder it is in.")]
    [InlineData("something else", "That did not work. Nothing was changed.")]
    public void UpdateProblemsAreInPlainWords(string text, string words) => Assert.Equal(words, Wording.UpdateProblem(text));

    [Fact]
    public void WhatCanWaitCanBePutOff()
    {
        Insight Read(string kind) => JsonSerializer.Deserialize($$"""{"id":"x","server":"a","kind":"{{kind}}","title":"","alert_ids":["d"],"actions":[{"id":"open-files","label":"Show files"},{"id":"ack-alerts","label":"Acknowledge"}]}""", Json.Default.InsightItem)!.ToInsight();
        Assert.Equal(["open-files", "later"], Read("disk-full").Steps.Select(s => s.Id));
        Assert.Equal(["d"], Read("disk-full").Alerts);
        Assert.Equal(["reconnect", "open-files", "ack-alerts"], Read("offline").Steps.Select(s => s.Id));
    }

    [Fact]
    public void RefusedIsNoFailure()
    {
        static JobResult Result(string server, string state) => new() { Server = server, StateName = state, Summary = state };
        static JobRun Run(string task, string state, params JobResult[] results) => new() { Task = task, State = state, Total = results.Length, Results = [.. results] };
        var none = Run("restart", "done", Result("a", "refused"), Result("b", "refused"));
        Assert.Equal((JobState.Refused, 0, "Not done: restarting"), (none.Sign, none.Problems, none.Words));
        var some = Run("restart", "done", Result("a", "done"), Result("b", "refused"));
        Assert.Equal((JobState.Done, 0, "Restarted"), (some.Sign, some.Problems, some.Words));
        Assert.EndsWith(", 1 left out", some.Where(DateTimeOffset.Now));
        Assert.False(some.Results[1].IsBad);
        // Looking can be stopped at any time, a restart only where it has not begun.
        Assert.True(Run("compare", "running", Result("a", "running")).CanStop);
        Assert.False(Run("restart", "running", Result("a", "running")).CanStop);
        Assert.True(Run("restart", "running", Result("a", "running"), Result("b", "pending")).CanStop);
        Assert.False(Run("compare", "done", Result("a", "done")).CanStop);
    }

    [Fact]
    public void AJobIsOfferedWhereItExists()
    {
        static Server On(string os) => new("a", "", "", "", Health.Ok, null, null, null, "", [], os);
        var offer = JsonSerializer.Deserialize("""{"id":"service","title":"t","systems":["linux"]}""", Json.Default.Offer)!;
        Assert.Equal((true, false, true), (offer.Works(On("linux")), offer.Works(On("windows")), offer.Works(On(""))));
        Assert.True(new Offer().Works(On("windows")));
    }

    [Fact]
    public void AnEventNamesItsJob()
    {
        var done = JsonSerializer.Deserialize("""{"at":"2026-12-26T10:00:00Z","kind":"exec","server":"a","title":"Compared servers","task":"compare"}""", Json.Default.Event)!.ToActivities().Single();
        Assert.Equal(("compare", false), (done.Task, done.IsCommand));
        var typed = JsonSerializer.Deserialize("""{"at":"2026-12-26T10:00:00Z","kind":"exec","server":"a","title":"Ran a command","detail":"ls"}""", Json.Default.Event)!.ToActivities().Single();
        Assert.True(typed.IsCommand);
    }

    [Fact]
    public void AJobSaysHowFarItReallyIs()
    {
        var run = JsonSerializer.Deserialize("""{"id":"x","task":"install-updates","state":"running","at_once":1,"total":4,"results":[{"server":"a","state":"done"},{"server":"b","state":"running","progress":0.5},{"server":"c","state":"running","summary":"Installing 1 of 4"},{"server":"d","state":"pending","progress":0.9}]}""", Json.Default.JobRun)!;
        Assert.Equal((1, (1 + 0.5 + 0.25) / 4), (run.AtOnce, run.Progress));
        var order = JsonSerializer.Serialize(new JobOrder { Task = "install-updates", Servers = ["a"], Params = new Dictionary<string, string>(), AtOnce = 1, StopOnFailure = true }, Json.Default.JobOrder);
        Assert.Contains("\"at_once\":1", order);
        Assert.Contains("\"stop_on_failure\":true", order);
        Assert.DoesNotContain("at_once", JsonSerializer.Serialize(new JobOrder { Task = "restart", Servers = ["a"], Params = new Dictionary<string, string>() }, Json.Default.JobOrder));
        var preview = JsonSerializer.Deserialize("""{"commands":[{"system":"Linux","servers":["a"],"command":"systemctl reboot"}]}""", Json.Default.JobPreview)!;
        Assert.Equal(("Linux", "systemctl reboot"), (preview.Commands[0].System, preview.Commands[0].Command));
    }
}

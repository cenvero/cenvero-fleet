// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Net.Sockets;
using System.Text;
using System.Text.Json;

namespace Fleet.Core.Tests;

/// <summary>Adding a server with its group, and changing how it is reached, against a daemon that only remembers what it was asked.</summary>
public sealed class RegistryTests
{
    private const string Known = """
        {"server":"web-01","mode":"direct","address":"192.0.2.10","port":2222,"key":"","identity":"SHA256:x","managed":true,"default_port":2300,
        "login":{"user":"root","port":22,"key":"/home/ada/.ssh/id_ed25519","sudo":false},"transfer":{"folder":"/srv/uploads","streams":4}}
        """;
    private const string Stages = "event: stage\ndata: {\"stage\":\"connect\",\"state\":\"running\"}\n\nevent: stage\ndata: {\"stage\":\"answer\",\"state\":\"done\"}\n\nevent: done\ndata: {\"ok\":true}\n\n";
    private static readonly NewServer Server = new() { Name = "web-04", Address = "192.0.2.14", User = "root", Password = "hush" };

    private static Feature.ServerConnection Read(string json) => JsonSerializer.Deserialize(json, ManageJson.Default.ServerConnection)!;
    private static string Write(Feature.ConnectionOrder? order) => order is null ? "nothing" : JsonSerializer.Serialize(order, ManageJson.Default.ConnectionOrder);

    /// <summary>What the daemon of a usual fleet answers.</summary>
    private static (int, string) Usual(string path) => path switch
    {
        "/api/app/servers/add" or "/api/app/servers/setup" => (200, """{"id":"a1"}"""),
        "/api/app/servers/add/stream" => (200, Stages),
        "/api/app/enroll/start" => (200, """{"server":"far","code":"c","until":"2026-12-29T10:00:00Z","by_hand":"b"}"""),
        "/api/app/connection/server" or "/api/app/connection/save" => (200, Known),
        _ => (200, "{}"),
    };

    [Fact]
    public async Task ANewServerGoesIntoItsGroupAtOnce()
    {
        await using var daemon = new FakeFleet((path, _) => Usual(path));
        using var client = new FleetClient(daemon.Path);
        List<string> seen = [];
        await client.AddInto(Server, Tagging.Blank("web-04").Into("Shop", []), step => seen.Add(step.Stage), _ => Assert.Fail("the group was set"));
        // As soon as it is on the list, and before anything else of it.
        Assert.Equal(["/api/app/servers/add", "/api/app/tags/set", "/api/app/servers/add/stream"], daemon.Asked.Select(a => a.Path));
        Assert.Equal("""{"servers":["web-04"],"tags":{"group":"Shop"}}""", daemon.Asked[1].Body);
        Assert.Equal(["connect", "answer"], seen);
    }

    [Fact]
    public async Task WithoutAGroupNoTagIsSet()
    {
        await using var daemon = new FakeFleet((path, _) => Usual(path));
        using var client = new FleetClient(daemon.Path);
        await client.AddInto(Server, Tagging.Blank("web-04").Into(null, []), _ => { }, _ => { });
        Assert.DoesNotContain(daemon.Asked, a => a.Path == "/api/app/tags/set");
    }

    [Fact]
    public async Task AGroupThatCannotBeSetDoesNotStopAdding()
    {
        await using var daemon = new FakeFleet((path, _) => path == "/api/app/tags/set" ? (409, """{"error":{"code":"conflict","message":"The list is locked"}}""") : Usual(path));
        using var client = new FleetClient(daemon.Path);
        List<string> seen = [], wrong = [];
        await client.AddInto(Server, new() { ["group"] = "Shop" }, step => seen.Add(step.Stage), problem => wrong.Add(problem.Message));
        Assert.Equal((2, "The list is locked"), (seen.Count, string.Join('|', wrong)));
        // The same for one that connects by itself: its code is there all the same.
        var given = await client.EnrollInto("far", "192.0.2.1", yes: false, new() { ["group"] = "Shop" }, problem => wrong.Add(problem.Message));
        Assert.Equal(("c", 2), (given.Code, wrong.Count));
        Assert.Equal(["/api/app/enroll/start", "/api/app/tags/set"], daemon.Asked.TakeLast(2).Select(a => a.Path));
    }

    [Fact]
    public async Task AServerThatIsNotAddedGetsNoGroup()
    {
        await using var daemon = new FakeFleet((_, _) => (409, """{"error":{"code":"exists","message":"There is one"}}"""));
        using var client = new FleetClient(daemon.Path);
        Assert.Equal("exists", (await Assert.ThrowsAsync<FleetError>(() => client.AddInto(Server, new() { ["group"] = "Shop" }, _ => { }, _ => { }))).Code);
        Assert.Single(daemon.Asked);
    }

    /// <summary>A daemon that does not know the port of the agent is never sent one.</summary>
    [Fact]
    public void ThePortOfTheAgentIsOnlySentWhenItIsChosen()
    {
        static string Sent(int? port) => JsonSerializer.Serialize(new NewServer { Name = "a", Address = "b", User = "root", AgentPort = port }, Json.Default.NewServer);
        Assert.DoesNotContain("agent_port", Sent(null));
        Assert.Contains("\"agent_port\":2300", Sent(2300));
        var setup = new ServerSetup { Name = "a", User = "ada", Password = "hush", AgentPort = 2300 };
        Assert.Equal("""{"name":"a","user":"ada","password":"hush","agent_port":2300}""", JsonSerializer.Serialize(setup, ManageJson.Default.ServerSetup));
        Assert.DoesNotContain("hush", setup.ToString());
    }

    [Fact]
    public void OnlyWhatHasChangedIsSent()
    {
        var was = Read(Known);
        Assert.Equal((false, 2300, "192.0.2.10", 4), (was.CallsHome, was.DefaultPort, was.Address, was.Transfer.Streams));
        Assert.Equal("nothing", Write(was.To(was with { Login = was.Login with { }, Address = " 192.0.2.10 " })));
        const string place = "\"previous\":{\"address\":\"192.0.2.10\",\"port\":2222}";
        Assert.Equal($$"""{"server":"web-01","address":"192.0.2.11",{{place}},"confirmed":false}""", Write(was.To(was with { Address = "192.0.2.11" })));
        Assert.Equal($$"""{"server":"web-01","port":2300,{{place}},"confirmed":true}""", Write(was.To(was with { Port = 2300 }, confirmed: true)));
        // What becomes empty is said, too: then Fleet chooses.
        Assert.Equal($$"""{"server":"web-01","login":{"key":"","sudo":true},"transfer":{"folder":"","streams":0},{{place}},"confirmed":false}""",
            Write(was.To(was with { Login = was.Login with { Key = "", Sudo = true }, Transfer = new("", 0) })));
    }

    [Fact]
    public void AServerThatConnectsByItselfHasNoPlace()
    {
        var was = Read("""{"server":"far","mode":"reverse","address":"","port":0,"key":"","identity":"","managed":false,"default_port":2222,"login":{"user":"root","port":22,"key":"","sudo":false},"transfer":{"folder":"","streams":0}}""");
        Assert.True(was.CallsHome);
        Assert.Equal("nothing", Write(was.To(was with { Address = "192.0.2.11", Port = 2300 })));
        Assert.Equal("""{"server":"far","transfer":{"streams":8},"confirmed":false}""", Write(was.To(was with { Transfer = new("", 8) })));
    }

    [Fact]
    public async Task WhereNothingAnswersAYesSavesItAllTheSame()
    {
        await using var daemon = new FakeFleet((path, body) => body.Contains("\"confirmed\":true", StringComparison.Ordinal) ? Usual(path)
            : (409, """{"error":{"code":"confirm-required","message":"web-01 does not answer at 192.0.2.11, port 2222. Save it anyway?","conditions":[{"label":"Why","value":"No route to host"}]}}"""));
        using var client = new FleetClient(daemon.Path);
        var was = Read(Known);
        var now = was with { Address = "192.0.2.11" };
        var asked = await Assert.ThrowsAsync<FleetError>(() => client.Save(was.To(now)!));
        Assert.Equal((true, false, "No route to host"), (asked.WantsConfirmation, asked.IsAnotherServer, asked.Conditions[0].Value));
        Assert.Equal("web-01", (await client.Save(was.To(now, confirmed: true)!)).Server);
    }

    [Fact]
    public async Task AnotherServerIsNeverSaved()
    {
        await using var daemon = new FakeFleet((_, _) => (409, """{"error":{"code":"another-server","message":"Another server than web-01 answers there","hint":"Nothing was saved."}}"""));
        using var client = new FleetClient(daemon.Path);
        var was = Read(Known);
        var refused = await Assert.ThrowsAsync<FleetError>(() => client.Save(was.To(was with { Address = "192.0.2.11" })!));
        Assert.Equal((false, true, "Nothing was saved."), (refused.WantsConfirmation, refused.IsAnotherServer, refused.Hint));
    }

    [Fact]
    public async Task TheAgentIsSetUpAgain()
    {
        await using var daemon = new FakeFleet((path, _) => Usual(path));
        using var client = new FleetClient(daemon.Path);
        Assert.Equal("SHA256:x", (await client.ConnectionOf("web-01")).Identity);
        var last = "";
        await client.Stages(await client.SetUp(new() { Name = "web-01", AgentPort = 2300 }), step => last = step.Stage);
        Assert.Equal("answer", last);
        Assert.Equal(["/api/app/connection/server?name=web-01", "/api/app/servers/setup", "/api/app/servers/add/stream?id=a1"], daemon.Asked.Select(a => a.Target));
        Assert.Equal("""{"name":"web-01","agent_port":2300}""", daemon.Asked[1].Body);
    }

    /// <summary>The made-up fleet does the same in its own memory, and refuses the same.</summary>
    [Fact]
    public async Task TheDemoDoesItForReal()
    {
        IReadOnlyList<Server> all = [Tagging.Blank("web-01"), Tagging.Blank("web-02")];
        var registry = new MemoryRegistry(() => all, now => all = now, name => $"{name}.example.com", (name, address) => new(name, "c", DateTimeOffset.Now, "b"), TimeSpan.FromMilliseconds(5), TimeSpan.FromMilliseconds(5));
        List<string> seen = [];
        await registry.AddInto(new() { Name = "mail-01", Address = "192.0.2.14", User = "ada", Sudo = true, AgentPort = 2300 }, Tagging.Blank("mail-01").Into("Mail", all), step => seen.Add($"{step.Stage} {step.StateName}"), _ => { });
        Assert.Equal(["connect running", "connect done", "install running", "install done", "start running", "start done", "answer running", "answer done"], seen);
        Assert.True(all[2] is { Name: "mail-01", Group: "Mail", Health: Health.Ok });
        var place = await registry.ConnectionOf("mail-01");
        Assert.True(place is { Address: "192.0.2.14", Port: 2300, Login: { User: "ada", Sudo: true } });
        Assert.Equal("exists", (await Assert.ThrowsAsync<FleetError>(async () => await registry.Add(new() { Name = "web-01", Address = "a", User = "root" }))).Code);

        // Moving the agent takes the setup; only saying so asks first, and the place of another one is never taken.
        Assert.True((await Assert.ThrowsAsync<FleetError>(async () => await registry.Save(place.To(place with { Port = 2400 })!))).WantsConfirmation);
        Assert.True((await Assert.ThrowsAsync<FleetError>(async () => await registry.Save(place.To(place with { Address = "web-01.example.com", Port = 2222 }, confirmed: true)!))).IsAnotherServer);
        await registry.Stages(await registry.SetUp(new() { Name = "mail-01", AgentPort = 2400 }), _ => { });
        Assert.True(await registry.ConnectionOf("mail-01") is { Port: 2400, Login.User: "ada" });
        Assert.Equal(8, (await registry.Save(place.To(place with { Transfer = new("", 8) })!)).Transfer.Streams);

        var arrived = new TaskCompletionSource<string>();
        registry.Arrived += arrived.SetResult;
        await registry.EnrollInto("far", "192.0.2.1", yes: false, [], _ => { });
        Assert.True(all[3] is { CallsHome: true, Group: "No group" });
        Assert.Equal("far", await arrived.Task.WaitAsync(TimeSpan.FromSeconds(10)));
        Assert.Equal((Health.Ok, true), (all[3].Health, (await registry.ConnectionOf("far")).CallsHome));
        await Assert.ThrowsAsync<FleetError>(() => registry.ConnectionOf("nobody"));
    }

    [Theory]
    [InlineData("192.0.2.10", 2222, "root", 22, null)]
    [InlineData(" ", 2222, "root", 22, "A server needs an address")]
    [InlineData("a b", 2222, "root", 22, "A server needs an address")]
    [InlineData("a", 0, "root", 22, "The port of the agent is a number from 1 to 65535")]
    [InlineData("a", 22, "root", 22, "The agent and SSH cannot use the same port")]
    [InlineData("a", 2222, "-x", 22, "The user to sign in with is one word")]
    [InlineData("a", 2222, "root", 70000, "The SSH port is a number from 1 to 65535")]
    public void WhatIsWrongIsSaidBeforeAnybodyIsAsked(string address, int port, string user, int ssh, string? problem) =>
        Assert.Equal(problem, new Feature.ServerConnection("a", "direct") { Address = address, Port = port, Login = new(user, ssh) }.Problem);

    /// <summary>Answers as many requests as come, one after the other, and keeps what they were.</summary>
    private sealed class FakeFleet : IAsyncDisposable
    {
        private readonly Socket door = new(AddressFamily.Unix, SocketType.Stream, ProtocolType.Unspecified);
        private readonly CancellationTokenSource over = new();
        private readonly Task work;
        public string Path { get; } = System.IO.Path.Combine(System.IO.Path.GetTempPath(), $"f{Guid.NewGuid():N}.sock");
        /// <summary>The path with and without its query, and what was sent.</summary>
        public List<(string Path, string Target, string Body)> Asked { get; } = [];

        public FakeFleet(Func<string, string, (int Status, string Body)> answer)
        {
            door.Bind(new UnixDomainSocketEndPoint(Path));
            door.Listen();
            work = Task.Run(async () =>
            {
                while (true)
                {
                    using var wire = await door.AcceptAsync(over.Token);
                    var (target, body) = await Take(wire);
                    var path = target.Split('?')[0];
                    Asked.Add((path, target, body));
                    var (status, text) = answer(path, body);
                    var bytes = Encoding.UTF8.GetBytes(text);
                    await wire.SendAsync(Encoding.UTF8.GetBytes($"HTTP/1.1 {status} -\r\nContent-Length: {bytes.Length}\r\nConnection: close\r\n\r\n"), over.Token);
                    await wire.SendAsync(bytes, over.Token);
                    wire.Shutdown(SocketShutdown.Both);
                }
            });
        }

        private async Task<(string Target, string Body)> Take(Socket wire)
        {
            var buffer = new byte[4096];
            using var all = new MemoryStream();
            while (true)
            {
                var count = await wire.ReceiveAsync(buffer, over.Token);
                all.Write(buffer, 0, count);
                var text = Encoding.UTF8.GetString(all.ToArray());
                var head = text.IndexOf("\r\n\r\n", StringComparison.Ordinal);
                if (head < 0 && count > 0) continue;
                var length = text.Split("\r\n").FirstOrDefault(l => l.StartsWith("Content-Length: ", StringComparison.OrdinalIgnoreCase));
                if (count == 0 || all.Length >= Encoding.UTF8.GetByteCount(text[..(head + 4)]) + (length is null ? 0 : int.Parse(length[16..], null))) return (text.Split(' ')[1], text[(head + 4)..]);
            }
        }

        public async ValueTask DisposeAsync()
        {
            await over.CancelAsync();
            try { await work; } catch (Exception problem) when (problem is OperationCanceledException or SocketException) { /* the test is over */ }
            door.Dispose();
            over.Dispose();
            File.Delete(Path);
        }
    }
}

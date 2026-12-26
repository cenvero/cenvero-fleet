// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Net.Sockets;
using System.Text;
using System.Text.Json;

namespace Fleet.Core.Tests;

public sealed class WireTests
{
    [Fact]
    public void ReadsEventsInPiecesOfAnySize()
    {
        var bytes = Encoding.UTF8.GetBytes(": ping\n\nevent: ready\ndata: {\"rev\":1}\n\nid: 7\nevent: data\ndata: a\ndata: ü\r\n\r\ndata: x\n\n");
        foreach (var size in new[] { 1, 4, bytes.Length })
        {
            var parser = new EventParser();
            var events = bytes.Chunk(size).SelectMany(part => parser.Feed(part)).ToList();
            Assert.Equal([new("ready", null, "{\"rev\":1}"), new("data", "7", "a\nü"), new("message", null, "x")], events);
        }
    }

    [Fact]
    public void QueriesAreEscaped()
    {
        Assert.Equal("/api/list?path=%2Fsrv%2Fa%20b%26c%3Dd%2B%C3%BC&server=", Connection.Target("/api/list", [("path", "/srv/a b&c=d+ü"), ("server", "")]));
        Assert.Equal("/x", Connection.Target("/x", []));
    }

    [Theory]
    [InlineData("2026-12-26T12:00:00+02:00", 0)]
    [InlineData("2026-12-26T10:00:00.5Z", 0.5)]
    [InlineData("2026-12-26T10:00:00.123456789Z", 0.1234567)]
    public void ReadsTimesWithAnyFractionAndOffset(string text, double seconds)
    {
        var change = JsonSerializer.Deserialize($$"""{"at":"{{text}}","kind":"exec"}""", Json.Default.Event)!;
        Assert.Equal(seconds, (change.At - DateTimeOffset.Parse("2026-12-26T10:00:00Z", null)).TotalSeconds, 6);
    }

    [Fact]
    public void WhatIsMissingOrNullIsEmpty()
    {
        var row = JsonSerializer.Deserialize("""{"name":"a","status":"online","tags":{"my_tag":"x"},"agent_version":"v3","new_field":{"a":[1]},"metrics":{"cpu_percent":1.5}}""", Json.Default.ServerRow)!;
        Assert.Equal("x", row.Tags["my_tag"]);
        Assert.Equal("v3", row.AgentVersion);
        Assert.Equal(0, row.Alerts.Critical);
        Assert.Null(row.Metrics!.DiskPercent);
        Assert.Empty(JsonSerializer.Deserialize("""{"servers":null}""", Json.Default.Overview)!.Servers);
    }

    [Fact]
    public async Task TalksOverTheSocket()
    {
        await using var daemon = new FakeDaemon("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n9\r\n{\"id\":\"é\r\n3\r\n1\"}\r\n0\r\n\r\n");
        using var client = new FleetClient(daemon.Path);
        Assert.Equal("é1", await client.Run("echo \"ü\"", ["a", "b"]));
        Assert.StartsWith("POST /api/app/exec HTTP/1.1\r\n", daemon.Request);
        Assert.DoesNotContain("Origin", daemon.Request);
        Assert.EndsWith("""{"servers":["a","b"],"command":"echo \u0022\u00FC\u0022","confirm":false}""", daemon.Request);
    }

    [Fact]
    public async Task AnErrorSaysWhatTheDaemonSaid()
    {
        const string body = """{"error":{"code":"confirm-required","message":"Really?","hint":"Say yes."}}""";
        await using var daemon = new FakeDaemon($"HTTP/1.1 409 Conflict\r\nContent-Length: {body.Length}\r\n\r\n{body}");
        using var client = new FleetClient(daemon.Path);
        var error = await Assert.ThrowsAsync<FleetError>(() => client.Run("reboot", ["a"]));
        Assert.Equal((409, "Really?", "Say yes.", true), (error.Status, error.Message, error.Hint, error.WantsConfirmation));
    }

    [Fact]
    public async Task ACutOffAnswerIsALostConnection()
    {
        await using var daemon = new FakeDaemon("HTTP/1.1 200 OK\r\nContent-Length: 500\r\n\r\n{\"api\":1");
        using var client = new FleetClient(daemon.Path);
        Assert.Equal("unreachable", (await Assert.ThrowsAsync<FleetError>(() => client.Hello())).Code);
    }

    [Fact]
    public async Task ReadingIsTriedAgainAndChangingIsNot()
    {
        const string answer = "HTTP/1.1 200 OK\r\nContent-Length: 11\r\n\r\n{\"id\":\"e1\"}";
        await using (var daemon = new FakeDaemon(answer, drops: 1))
        {
            using var client = new FleetClient(daemon.Path);
            await client.Exec("e1");
        }
        await using var other = new FakeDaemon(answer, drops: 1);
        using var changing = new FleetClient(other.Path);
        Assert.Equal("unreachable", (await Assert.ThrowsAsync<FleetError>(() => changing.Run("reboot", ["a"]))).Code);
    }

    [Fact]
    public async Task ADaemonThatIsNotThereYetIsWaitedFor()
    {
        var path = Path.Combine(Path.GetTempPath(), $"f{Guid.NewGuid():N}.sock");
        using var client = new FleetClient(path);
        var asked = client.Run("uptime", ["a"]);
        await Task.Delay(100);
        await using var daemon = new FakeDaemon("HTTP/1.1 200 OK\r\nContent-Length: 11\r\n\r\n{\"id\":\"e1\"}", path: path);
        Assert.Equal("e1", await asked);
    }

    [Fact]
    public async Task NobodyThereIsALostConnection()
    {
        using var client = new FleetClient(Path.Combine(Path.GetTempPath(), "nobody.sock"));
        Assert.Equal(0, (await Assert.ThrowsAsync<FleetError>(() => client.Hello())).Status);
    }

    [Fact]
    public async Task SilenceIsALostConnectionAndStoppingIsNot()
    {
        await using var daemon = new FakeDaemon("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\nevent: ready\ndata: {}\n\n", stays: true);
        using var connection = new Connection(daemon.Path, TimeSpan.FromMilliseconds(300));
        List<string> seen = [];
        await Assert.ThrowsAsync<FleetError>(async () => { await foreach (var item in connection.Stream("/api/app/events")) seen.Add(item.Event); });
        Assert.Equal(["ready"], seen);

        await using var other = new FakeDaemon("HTTP/1.1 200 OK\r\n\r\n", stays: true);
        using var patient = new Connection(other.Path);
        using var stop = new CancellationTokenSource(200);
        await Assert.ThrowsAnyAsync<OperationCanceledException>(async () => { await foreach (var item in patient.Stream("/x", null, stop.Token)) seen.Add(item.Event); });
    }

    /// <summary>Takes one request on a socket and gives a fixed answer, after it has hung up on some.</summary>
    private sealed class FakeDaemon : IAsyncDisposable
    {
        private readonly Socket door = new(AddressFamily.Unix, SocketType.Stream, ProtocolType.Unspecified);
        private readonly CancellationTokenSource over = new();
        private readonly Task work;
        public string Path { get; }
        public string Request { get; private set; } = "";

        public FakeDaemon(string answer, bool stays = false, int drops = 0, string? path = null)
        {
            Path = path ?? System.IO.Path.Combine(System.IO.Path.GetTempPath(), $"f{Guid.NewGuid():N}.sock");
            door.Bind(new UnixDomainSocketEndPoint(Path));
            door.Listen();
            work = Task.Run(async () =>
            {
                for (; drops > 0; drops--) (await door.AcceptAsync(over.Token)).Dispose();
                using var wire = await door.AcceptAsync(over.Token);
                var buffer = new byte[4096];
                using var all = new MemoryStream();
                while (true)
                {
                    all.Write(buffer, 0, await wire.ReceiveAsync(buffer, over.Token));
                    Request = Encoding.UTF8.GetString(all.ToArray());
                    var head = Request.IndexOf("\r\n\r\n", StringComparison.Ordinal);
                    if (head < 0) continue;
                    var length = Request.Split("\r\n").FirstOrDefault(l => l.StartsWith("Content-Length: ", StringComparison.OrdinalIgnoreCase));
                    if (all.Length >= Encoding.UTF8.GetByteCount(Request[..(head + 4)]) + (length is null ? 0 : int.Parse(length[16..], null))) break;
                }
                await wire.SendAsync(Encoding.UTF8.GetBytes(answer), over.Token);
                if (stays) await Task.Delay(Timeout.Infinite, over.Token);
                wire.Shutdown(SocketShutdown.Both);
                // Nobody else is let in, or a second try would wait here.
                door.Dispose();
            });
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

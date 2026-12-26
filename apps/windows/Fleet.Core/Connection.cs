// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Diagnostics;
using System.Net.Http.Headers;
using System.Net.Sockets;
using System.Runtime.CompilerServices;
using System.Text;

namespace Fleet.Core;

/// <summary>HTTP over the daemon's private socket, one connection per request.</summary>
public sealed class Connection : IDisposable
{
    private const int MaxAnswer = 64 << 20;
    private readonly HttpClient http;
    /// <summary>Longest silence before a connection counts as lost.</summary>
    private readonly TimeSpan patience;

    public Connection(string socket, TimeSpan? patience = null)
    {
        this.patience = patience ?? TimeSpan.FromSeconds(45);
        var handler = new SocketsHttpHandler
        {
            AllowAutoRedirect = false,
            UseCookies = false,
            UseProxy = false,
            // The daemon may restart between two requests; a kept connection would be a dead one.
            PooledConnectionLifetime = TimeSpan.Zero,
            ConnectCallback = async (_, stop) =>
            {
                // Nothing has been asked yet, so this can be tried again: a busy computer refuses a connection now and then.
                for (var pause = 200; ; pause *= 4)
                {
                    var wire = new Socket(AddressFamily.Unix, SocketType.Stream, ProtocolType.Unspecified);
                    try
                    {
                        await wire.ConnectAsync(new UnixDomainSocketEndPoint(socket), stop);
                        return new NetworkStream(wire, ownsSocket: true);
                    }
                    catch (SocketException) when (pause <= 800) { wire.Dispose(); }
                    catch
                    {
                        wire.Dispose();
                        throw;
                    }
                    await Task.Delay(pause, stop);
                }
            },
        };
        http = new HttpClient(handler) { Timeout = Timeout.InfiniteTimeSpan };
        http.DefaultRequestHeaders.UserAgent.ParseAdd("Fleet-Windows");
    }

    public void Dispose() => http.Dispose();

    /// <summary>Path and query as they go over the wire.</summary>
    internal static string Target(string path, (string Name, string Value)[]? query)
    {
        if (query is not { Length: > 0 }) return path;
        var target = new StringBuilder(path).Append('?');
        foreach (var (name, value) in query) target.Append(Uri.EscapeDataString(name)).Append('=').Append(Uri.EscapeDataString(value)).Append('&');
        return target.ToString(0, target.Length - 1);
    }

    /// <summary>The whole answer. Everything but a status of 2xx is a <see cref="FleetError"/>.</summary>
    public async Task<byte[]> Send(HttpMethod method, string path, (string, string)[]? query = null, byte[]? body = null, string type = "application/json", CancellationToken stop = default)
    {
        var watch = Stopwatch.StartNew();
        try { return await Once(); }
        // Reading twice does no harm, changing something twice may. After a long silence there is no use in asking again.
        catch (FleetError lost) when (lost.IsUnreachable && method == HttpMethod.Get && watch.Elapsed < TimeSpan.FromSeconds(5)) { return await Once(); }

        async Task<byte[]> Once()
        {
            using var answer = await Open(method, path, query, body, type, stop);
            return await Collect(answer, stop);
        }
    }

    /// <summary>The events of a stream, until it ends.</summary>
    public async IAsyncEnumerable<ServerEvent> Stream(string path, (string, string)[]? query = null, [EnumeratorCancellation] CancellationToken stop = default)
    {
        using var answer = await Open(HttpMethod.Get, path, query, null, "", stop);
        var parser = new EventParser();
        await foreach (var part in Read(answer, stop))
            foreach (var item in parser.Feed(part.Span)) yield return item;
    }

    private async Task<HttpResponseMessage> Open(HttpMethod method, string path, (string, string)[]? query, byte[]? body, string type, CancellationToken stop)
    {
        using var request = new HttpRequestMessage(method, "http://fleet" + Target(path, query));
        if (body is not null)
        {
            request.Content = new ByteArrayContent(body);
            request.Content.Headers.ContentType = new MediaTypeHeaderValue(type);
        }
        HttpResponseMessage answer;
        // Sending and waiting for the first byte: the daemon may have to ask a server first.
        using var limit = CancellationTokenSource.CreateLinkedTokenSource(stop);
        limit.CancelAfter(patience * 2);
        try { answer = await http.SendAsync(request, HttpCompletionOption.ResponseHeadersRead, limit.Token); }
        catch (Exception problem) when (Lost(problem, stop)) { throw FleetError.Unreachable(); }
        if (answer.IsSuccessStatusCode) return answer;
        using (answer) throw Failure((int)answer.StatusCode, await Collect(answer, stop));
    }

    private async Task<byte[]> Collect(HttpResponseMessage answer, CancellationToken stop)
    {
        using var all = new MemoryStream();
        await foreach (var part in Read(answer, stop))
        {
            all.Write(part.Span);
            if (all.Length > MaxAnswer) throw new FleetError(0, "too-large", "The answer is too large.");
        }
        return all.ToArray();
    }

    private async IAsyncEnumerable<ReadOnlyMemory<byte>> Read(HttpResponseMessage answer, [EnumeratorCancellation] CancellationToken stop)
    {
        await using var body = await answer.Content.ReadAsStreamAsync(stop);
        var buffer = new byte[64 << 10];
        while (true)
        {
            int count;
            using (var limit = CancellationTokenSource.CreateLinkedTokenSource(stop))
            {
                limit.CancelAfter(patience);
                try { count = await body.ReadAsync(buffer, limit.Token); }
                catch (Exception problem) when (Lost(problem, stop)) { throw FleetError.Unreachable(); }
            }
            if (count == 0) yield break;
            yield return buffer.AsMemory(0, count);
        }
    }

    /// <summary>Whether a problem is about the connection and not a wish to stop.</summary>
    private static bool Lost(Exception problem, CancellationToken stop) =>
        problem is HttpRequestException or IOException or SocketException || (problem is OperationCanceledException && !stop.IsCancellationRequested);

    private static FleetError Failure(int status, byte[] body)
    {
        var detail = Json.Try(Encoding.UTF8.GetString(body), Json.Default.ErrorAnswer)?.Error;
        return detail is { Message.Length: > 0 }
            ? new FleetError(status, detail.Code, detail.Message, detail.Hint) { Step = detail.Step, Field = detail.Field, Conditions = detail.Conditions ?? [] }
            : new FleetError(status, "internal", $"The fleet controller answered with status {status}.");
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App;

/// <summary>What is known about one server besides its readings, and when it was read.</summary>
public sealed record ServerFacts(Api.ServerDetail? Detail, LoadRow? Day, DateTimeOffset From, DateTimeOffset To, IReadOnlyList<Api.Service>? Services, string? Problem, DateTimeOffset ReadAt)
{
    /// <summary>What matters first: failed, then what the server is there for, then what every server has.</summary>
    public List<Api.Service> Telling => [.. (Services ?? []).Where(Known.Matters).OrderBy(s => !s.Failed).ThenBy(s => !s.Tracked).ThenBy(s => s.Name, StringComparer.OrdinalIgnoreCase)];
}

/// <summary>
/// Keeps what was read about each server, so that a page and the details beside a list show at
/// once what is known, and what is newer when it comes.
/// </summary>
public sealed class FactBook(AppModel app)
{
    private static readonly TimeSpan Fresh = TimeSpan.FromSeconds(20);
    private readonly Dictionary<string, ServerFacts> known = [];
    private readonly HashSet<string> asking = [];

    /// <summary>Something new is known about a server.</summary>
    public event Action<string>? Read;

    public ServerFacts? Of(string server) => app.IsDemo ? Demo.Facts(server, app.Registry?.ConnectionOf(server) is { IsCompletedSuccessfully: true, Result: var place } ? place : null) : known.GetValueOrDefault(server);

    /// <summary>Asks again unless the answer is fresh. The server itself is asked last: it may take its time or not answer at all.</summary>
    public async void Look(string server, bool again = false)
    {
        if (app.Client is not { } client || asking.Contains(server) || (!again && known.TryGetValue(server, out var old) && DateTimeOffset.Now - old.ReadAt < Fresh)) return;
        asking.Add(server);
        try
        {
            var day = client.History(24, 96, server);
            var detail = await client.Detail(server);
            var past = await day;
            Learn(server, facts => facts with { Detail = detail, Day = past.Servers.FirstOrDefault()?.ToRow(), From = past.From, To = past.To, ReadAt = DateTimeOffset.Now });
            if (app.Server(server)?.Health == Health.Offline) return;
            var services = await client.Services(server);
            Learn(server, facts => facts with { Services = services.Items, Problem = services.Live ? null : services.Error?.StartsWith("unsupported", StringComparison.Ordinal) == true ? "Fleet cannot look at the services of this system yet" : services.Error });
        }
        catch (FleetError problem) { Learn(server, facts => facts with { Problem = problem.Message, ReadAt = DateTimeOffset.Now }); }
        catch (OperationCanceledException) { /* the connection was closed */ }
        finally { asking.Remove(server); }
    }

    private void Learn(string server, Func<ServerFacts, ServerFacts> change)
    {
        known[server] = change(known.GetValueOrDefault(server) ?? new(null, null, default, default, null, null, default));
        Read?.Invoke(server);
    }
}

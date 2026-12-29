// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json;
using System.Text.Json.Serialization.Metadata;
using Fleet.Core.Books;

namespace Fleet.Core;

/// <summary>The daemon, as the app sees it.</summary>
public sealed partial class FleetClient(string socket) : IDisposable, IFiles, IRegistry
{
    private readonly Connection connection = new(socket);

    public void Dispose() => connection.Dispose();

    // Reading

    public Task<Api.Hello> Hello(CancellationToken stop = default) => Get("/api/app/hello", Json.Default.Hello, stop);
    public Task<Api.Overview> Overview(CancellationToken stop = default) => Get("/api/overview", Json.Default.Overview, stop);
    public Task<Api.Insights> Insights(CancellationToken stop = default) => Get("/api/app/insights", Json.Default.Insights, stop);
    public Task<Api.History> History(int hours, int buckets, string? server = null, CancellationToken stop = default) =>
        Get("/api/app/history", Json.Default.History, stop, server is null
            ? [("hours", $"{hours}"), ("buckets", $"{buckets}")]
            : [("hours", $"{hours}"), ("buckets", $"{buckets}"), ("server", server)]);
    public Task<Api.ServerDetail> Detail(string server, CancellationToken stop = default) => Get("/api/app/server", Json.Default.ServerDetail, stop, ("name", server));
    public Task<Api.Services> Services(string server, CancellationToken stop = default) => Get("/api/app/services", Json.Default.Services, stop, ("server", server));
    public Task<Api.Updates> Updates(bool check = false, CancellationToken stop = default) => Get("/api/app/updates", Json.Default.Updates, stop, check ? [("check", "1")] : []);
    public Task<Api.Places> Places(CancellationToken stop = default) => Get("/api/servers", Json.Default.Places, stop);
    public Task<Api.Folder> Folder(string server, string path, bool hidden = false, CancellationToken stop = default) =>
        Get("/api/list", Json.Default.Folder, stop, hidden ? [("server", server), ("path", path), ("hidden", "1")] : [("server", server), ("path", path)]);
    /// <summary>The first 256 KiB of a file, as text.</summary>
    public Task<Api.Preview> Preview(string server, string path, CancellationToken stop = default) => Get("/api/preview", Json.Default.Preview, stop, ("server", server), ("path", path), ("kind", "text"));
    /// <summary>A picture, up to 25 MB, exactly as it is in its file.</summary>
    public Task<byte[]> Picture(string server, string path, CancellationToken stop = default) => connection.Send(HttpMethod.Get, "/api/preview", [("server", server), ("path", path), ("kind", "image")], stop: stop);
    public async Task<List<Api.Approval>> Approvals(CancellationToken stop = default) => (await Get("/api/app/approvals", Json.Default.Approvals, stop)).Items;

    // Changing

    public Task Act(string server, string unit, string action, bool confirm = false) =>
        Post("/api/app/services", new Api.ServiceAction { Server = server, Unit = unit, Action = action, Confirm = confirm }, Json.Default.ServiceAction);

    /// <summary>Runs a command on servers; returns the id to follow it with.</summary>
    public async Task<string> Run(string command, IReadOnlyList<string> servers, bool confirm = false) =>
        (await Post("/api/app/exec", new Api.ExecRequest { Servers = servers, Command = command, Confirm = confirm }, Json.Default.ExecRequest, Json.Default.IdAnswer)).Id;
    public Task<Api.Exec> Exec(string id, CancellationToken stop = default) => Get("/api/app/exec", Json.Default.Exec, stop, ("id", id));
    public Task CancelExec(string id) => Post("/api/app/exec/cancel", ("id", id));

    public Task Decide(string approval, bool approve, string reason = "") =>
        Post("/api/app/approvals", new Api.Decision { Id = approval, Verdict = approve ? "approve" : "reject", Reason = reason }, Json.Default.Decision);
    public Task Acknowledge(IReadOnlyList<string> alerts) => Post("/api/app/alerts", new Api.AlertChange { Ids = alerts, Action = "ack" }, Json.Default.AlertChange);
    /// <summary>Hides alerts for some time.</summary>
    public Task Snooze(IReadOnlyList<string> alerts, TimeSpan time) => Post("/api/app/alerts", new Api.AlertChange { Ids = alerts, Action = "suppress", Minutes = (int)time.TotalMinutes }, Json.Default.AlertChange);
    /// <summary>Returns the id to follow it with, as Add does.</summary>
    public async Task<string> ApplyUpdate() => Read(await connection.Send(HttpMethod.Post, "/api/app/updates/apply"), Json.Default.IdAnswer).Id;
    public async Task<string> Add(NewServer server) => (await Post("/api/app/servers/add", server, Json.Default.NewServer, Json.Default.IdAnswer)).Id;

    // Jobs

    public async Task<List<Offer>> Offers(CancellationToken stop = default) => (await Get("/api/app/tasks/catalog", Json.Default.Catalog, stop)).Tasks;
    public async Task<string> Start(JobOrder order) => (await Post("/api/app/tasks/run", order, Json.Default.JobOrder, Json.Default.IdAnswer)).Id;
    public Task<JobRun> Job(string id, CancellationToken stop = default) => Get("/api/app/tasks/run", Json.Default.JobRun, stop, ("id", id));
    public async Task<List<JobRun>> JobRuns(CancellationToken stop = default) => (await Get("/api/app/tasks/runs", Json.Default.JobList, stop)).Runs;
    /// <summary>What a job would run. It starts nothing and asks no server.</summary>
    public async Task<List<PreviewCommand>> Preview(JobOrder order, CancellationToken stop = default) => (await Post("/api/app/tasks/preview", order, Json.Default.JobOrder, Json.Default.JobPreview)).Commands;
    public Task CancelJob(string id) => Post("/api/app/tasks/cancel", ("id", id));

    /// <summary>Follows something that goes in stages to its end, and throws when it failed. The hint is then what is technical about it.</summary>
    public async Task Steps(string path, string id, Action<Step> each, CancellationToken stop = default)
    {
        await foreach (var item in connection.Stream(path, [("id", id)], stop))
        {
            if (item.Event == "stage" && Json.Try(item.Data, Json.Default.Step) is { } step) each(step);
            if (item.Event != "done" || Json.Try(item.Data, Json.Default.StepsEnd) is not { } end) continue;
            if (end.Ok) return;
            throw new FleetError(0, end.Error?.Code ?? "failed", string.IsNullOrEmpty(end.Error?.Message) ? "It did not work." : end.Error.Message, end.Error?.Hint, end.Details);
        }
        throw new FleetError(0, "lost", "The connection to Fleet was lost. What was begun goes on.");
    }

    /// <summary>Starts a fleet command, such as "server reconnect". Secrets go in through input, never into the arguments.</summary>
    public async Task<Api.Run> Command(IReadOnlyList<string> path, IReadOnlyList<string> arguments, string input = "") =>
        (await Post("/api/runs", new Api.RunRequest { Path = path, Args = arguments, Stdin = input }, Json.Default.FleetRunRequest, Json.Default.RunAnswer)).Run;

    // Files

    public Task MakeFolder(string server, string folder, string name) => Post("/api/mkdir", ("server", server), ("dir", folder), ("name", name));
    /// <summary>An empty file.</summary>
    public Task MakeFile(string server, string folder, string name) => Post("/api/touch", ("server", server), ("dir", folder), ("name", name));
    public Task Relocate(string server, string from, string to) => Post("/api/mv", ("server", server), ("from", from), ("to", to));
    public Task SetMode(string server, string path, string mode) => Post("/api/chmod", ("server", server), ("path", path), ("mode", mode));
    public Task CancelTransfer(string transfer) => Post("/api/transfers/cancel", ("id", transfer));
    public Task<string> Fetch(string server, string path, bool isFolder, string target) => Copy(server, path, "", target, isFolder);

    /// <summary>A stream ends after half an hour, and a copy can take longer, so then it is followed anew.</summary>
    public async Task Follow(string transfer, Action<Api.Transfer> each, CancellationToken stop = default)
    {
        while (true)
        {
            await foreach (var item in connection.Stream("/api/progress", [("id", transfer)], stop))
            {
                if (item.Event == "gone") throw new FleetError(0, "gone", "Fleet does not know any more how this copy ended. Look into the folder.");
                if (Json.Try(item.Data, Json.Default.Transfer) is not { } now) continue;
                if (now.Cancelled && now.Done) throw new OperationCanceledException();
                if (!string.IsNullOrEmpty(now.Error)) throw new FleetError(0, "failed", now.Error);
                each(now);
                if (now.Done) return;
            }
            stop.ThrowIfCancellationRequested();
            await Task.Delay(500, stop);
        }
    }
    public Task Rename(string server, string path, string name) => Post("/api/mv", ("server", server), ("from", path), ("name", name));
    public Task Delete(string server, string path, bool isFolder) =>
        isFolder ? Post("/api/rm", ("server", server), ("path", path), ("recursive", "true")) : Post("/api/rm", ("server", server), ("path", path));
    public Task Compress(string server, string folder, IEnumerable<string> names, string archive, string format) =>
        Post("/api/compress", [("server", server), ("dir", folder), ("archive", archive), ("format", format), .. names.Select(n => ("name", n))]);
    /// <summary>Unpacks an archive into the folder it is in.</summary>
    public Task Unpack(string server, string path) => Post("/api/extract", ("server", server), ("path", path));
    /// <summary>A whole text file, to change it.</summary>
    public Task<Api.TextFile> ReadText(string server, string path, CancellationToken stop = default) => Get("/api/read", Json.Default.TextFile, stop, ("server", server), ("path", path));
    /// <summary>
    /// Writes it, unless it has changed since it was read (conflict). In place only after a yes:
    /// for a file that the server cannot swap in one go (cannot_replace).
    /// </summary>
    public Task WriteText(string server, string path, string content, string read, bool inPlace = false) =>
        connection.Send(HttpMethod.Post, "/api/write", inPlace ? [("server", server), ("path", path), ("base", read), ("in_place", "1")] : [("server", server), ("path", path), ("base", read)], System.Text.Encoding.UTF8.GetBytes(content), "application/octet-stream");
    /// <summary>Copies between two places, or moves; "" is this computer. Returns the transfer.</summary>
    public async Task<string> Copy(string fromServer, string fromPath, string toServer, string toPath, bool isFolder, bool moves = false)
    {
        (string, string)[] query = [("srcServer", fromServer), ("srcPath", fromPath), ("dstServer", toServer), ("dstPath", toPath)];
        if (isFolder) query = [.. query, ("recursive", "1")];
        return Read(await connection.Send(HttpMethod.Post, moves ? "/api/move" : "/api/copy", query), Json.Default.IdAnswer).Id;
    }

    // Terminals

    public async Task<Api.Terminal> OpenTerminal(string server, int columns, int rows) =>
        Read(await connection.Send(HttpMethod.Post, "/api/term/open", [("server", server), ("cols", $"{columns}"), ("rows", $"{rows}")]), Json.Default.TerminalAnswer).Session;
    public Task Type(string terminal, byte[] bytes) => connection.Send(HttpMethod.Post, "/api/term/input", [("id", terminal)], bytes, "application/octet-stream");
    public Task Resize(string terminal, int columns, int rows) => Post("/api/term/resize", ("id", terminal), ("cols", $"{columns}"), ("rows", $"{rows}"));
    public Task CloseTerminal(string terminal) => Post("/api/term/close", ("id", terminal));

    // Playbooks

    public Task<Ansible.Status> AnsibleStatus(CancellationToken stop = default) => Get("/api/app/ansible/status", Json.Default.Status, stop);
    public Task InstallAnsible() => Post("/api/app/ansible/install");
    // Both kinds of playbooks

    private static string Root(Engine engine) => engine == Engine.Fleet ? "/api/app/playbooks/" : "/api/app/ansible/";
    public static string RunStream(Engine engine) => Root(engine) + "run/stream";

    public Task<Ansible.Library> Library(Engine engine, CancellationToken stop = default) => Get(Root(engine) + "library", Json.Default.Library, stop);
    public Task AddLibrary(Engine engine, string folder) => Post(Root(engine) + "library", new Ansible.PathRequest { Path = folder }, Json.Default.PathRequest);
    public Task RemoveLibrary(Engine engine, string folder) => Post(Root(engine) + "library/remove", new Ansible.PathRequest { Path = folder }, Json.Default.PathRequest);
    public Task<Ansible.Run> PlaybookRun(Engine engine, string id, CancellationToken stop = default) => Get(Root(engine) + "run", Json.Default.PlaybookRun, stop, ("id", id));
    /// <summary>The newest runs, of one playbook or of all.</summary>
    public async Task<List<Ansible.Run>> PlaybookRuns(Engine engine, string? playbook, CancellationToken stop = default) =>
        (await Get(Root(engine) + "runs", Json.Default.RunList, stop, playbook is null ? [("limit", "50")] : [("playbook", playbook), ("limit", "20")])).Runs;
    public Task CancelPlaybook(Engine engine, string id) => Post(Root(engine) + "run/cancel", new Ansible.IdRequest { Id = id }, Json.Default.IdRequest);
    public Task DecidePlaybook(Engine engine, string id, bool approve) => Post(Root(engine) + "run/" + (approve ? "approve" : "reject"), new Ansible.IdRequest { Id = id }, Json.Default.IdRequest);
    public Task<Ansible.Run> Start(Ansible.RunRequest request) => Post(Root(Engine.Ansible) + "runs", request, Json.Default.PlaybookRunRequest, Json.Default.PlaybookRun);

    // Fleet's own

    public Task<StepCatalog> StepCatalog(CancellationToken stop = default) => Get(Root(Engine.Fleet) + "catalog", Json.Default.StepCatalog, stop);
    public async Task<List<Starter>> Starters(CancellationToken stop = default) => (await Get(Root(Engine.Fleet) + "starters", Json.Default.StarterList, stop)).Starters;
    public async Task<List<string>> SecretNames(CancellationToken stop = default) => (await Get(Root(Engine.Fleet) + "secrets", Json.Default.SecretList, stop)).Secrets;
    public Task<Book> Book(string path, CancellationToken stop = default) => Get(Root(Engine.Fleet) + "playbook", Json.Default.Book, stop, ("path", path));
    public Task<Book> Save(BookSave book) => Post(Root(Engine.Fleet) + "playbook", book, Json.Default.BookSave, Json.Default.Book);
    public Task<Book> New(NewBook book) => Post(Root(Engine.Fleet) + "playbook/new", book, Json.Default.NewBook, Json.Default.Book);
    public Task RemoveBook(string path) => Post(Root(Engine.Fleet) + "playbook/remove", new Ansible.PathRequest { Path = path }, Json.Default.PathRequest);
    /// <summary>Copies a file of this computer beside the playbook; answers what the step has to say to find it.</summary>
    public async Task<string> BringFile(string playbook, string source) => (await Post(Root(Engine.Fleet) + "playbook/file", new FileRequest { Path = playbook, Source = source }, Json.Default.FileRequest, Json.Default.FileAnswer)).From;
    public Task<Ansible.Run> Start(BookRunRequest request) => Post(Root(Engine.Fleet) + "runs", request, Json.Default.BookRunRequest, Json.Default.PlaybookRun);
    /// <summary>Answers the question a run waits with.</summary>
    public Task Answer(string run, bool yes) => Post(Root(Engine.Fleet) + "run/answer", new RunAnswer { Id = run, Yes = yes }, Json.Default.PlaybookAnswer);

    // Streams

    public IAsyncEnumerable<ServerEvent> Stream(string path, CancellationToken stop, params (string, string)[] query) => connection.Stream(path, query, stop);

    // Plumbing

    private async Task<T> Get<T>(string path, JsonTypeInfo<T> type, CancellationToken stop, params (string, string)[] query) =>
        Read(await connection.Send(HttpMethod.Get, path, query, stop: stop), type);
    private Task Post(string path, params (string, string)[] query) => connection.Send(HttpMethod.Post, path, query);
    private Task Post<TBody>(string path, TBody body, JsonTypeInfo<TBody> type) =>
        connection.Send(HttpMethod.Post, path, null, JsonSerializer.SerializeToUtf8Bytes(body, type));
    private async Task<T> Post<TBody, T>(string path, TBody body, JsonTypeInfo<TBody> type, JsonTypeInfo<T> answer) =>
        Read(await connection.Send(HttpMethod.Post, path, null, JsonSerializer.SerializeToUtf8Bytes(body, type)), answer);

    private static T Read<T>(byte[] answer, JsonTypeInfo<T> type)
    {
        try { return JsonSerializer.Deserialize(answer, type) ?? throw new JsonException(); }
        catch (JsonException) { throw new FleetError(0, "internal", "The fleet controller gave an answer this app does not understand.", "Update the app and Fleet."); }
    }
}

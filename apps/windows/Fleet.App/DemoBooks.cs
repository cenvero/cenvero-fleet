// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json;
using System.Text.Json.Nodes;
using System.Text.Json.Serialization.Metadata;
using Fleet.Core.Books;

namespace Fleet.App;

/// <summary>Fleet's own playbooks for the demo, from Demo/playbooks.json, which is written as the daemon would answer. Changes last until the app ends.</summary>
internal sealed class DemoBooks
{
    private readonly List<Book> books;
    private readonly List<Ansible.Run> runs;
    private int numbers;

    public DemoBooks()
    {
        using var file = typeof(DemoBooks).Assembly.GetManifestResourceStream("playbooks.json")!;
        var all = JsonNode.Parse(file)!.AsObject();
        static T Read<T>(JsonNode? node, JsonTypeInfo<T> type) => node.Deserialize(type)!;
        Catalog = Read(all["catalog"], Json.Default.StepCatalog);
        Starters = [.. all["starters"]!.AsArray().Select(s => Read(s, Json.Default.Starter))];
        Secrets = all["secrets"].List();
        books = [.. all["books"]!.AsArray().Select(b => Read(b, Json.Default.Book))];
        runs = [.. all["runs"]!.AsArray().Select(r => Read(r, Json.Default.PlaybookRun))];
        foreach (var (run, hours) in runs.Zip([0.2, 26, 50])) run.CreatedAt = Demo.Now.AddHours(-hours);
    }

    public StepCatalog Catalog { get; }
    public IReadOnlyList<Starter> Starters { get; }
    public IReadOnlyList<string> Secrets { get; }
    public Ansible.Run Asking => runs[0];
    /// <summary>The same run after a yes: the second server failed, and Fleet took it back there.</summary>
    public Ansible.Run Answered => runs[1];

    public Ansible.Library Library => new()
    {
        Folders =
        [
            new()
            {
                Path = "/fleet/playbooks", Name = "My playbooks", Own = true,
                Playbooks = [.. books.Select(b => new Ansible.Playbook
                {
                    Path = b.Path, Name = b.Name, Title = b.Title, About = b.About, Hosts = b.Hosts, Steps = b.Steps.Count, Kinds = [.. b.Steps.Select(t => t.Kind).Distinct()],
                    LastRun = Last(b.Path) is { } run ? new() { Id = run.Id, State = run.State, CreatedAt = run.CreatedAt } : null,
                })],
            },
        ],
    };

    public Book Book(string path) => books.Find(b => b.Path == path)!;
    public Ansible.Run? Last(string path) => runs.Find(r => r.Playbook == path);

    public Ansible.Run Start(string path) => Last(path) ?? new Ansible.Run { Id = path, State = "succeeded", Playbook = path, Title = Book(path).Title, CreatedAt = Demo.Now, Servers = ["stage-01"] };

    public Book Save(BookEditor editor, BookContent content)
    {
        var before = Book(editor.Book.Path);
        var book = new Book
        {
            Path = before.Path, Name = before.Name, Digest = $"{++numbers}", Own = true, Servers = before.Servers, Text = before.Text,
            Title = content.Title, About = content.About, Hosts = content.Hosts, OnFail = content.OnFail, Inputs = content.Inputs, Rollout = content.Rollout,
            Steps = [.. content.Steps.Zip(editor.Steps, (step, draft) => new BookStep { Name = step.Name, Kind = step.Kind, Fields = step.Fields, Options = step.Options, Summary = editor.Summary(draft), Undo = editor.Undo(draft) is not null })],
        };
        books[books.IndexOf(before)] = book;
        return book;
    }

    public Book New(string title, string from)
    {
        var like = from switch { "web-server" => books.Find(b => b.Name == "a-web-server.yaml"), "update-all" => books.Find(b => b.Name == "update-everything.yaml"), "new-version" => books.Find(b => b.Name == "release-the-shop.yaml"), _ => null };
        var book = new Book { Path = $"/fleet/playbooks/new-{++numbers}.yaml", Name = $"new-{numbers}.yaml", Digest = "1", Own = true, Title = title, OnFail = "stop" };
        if (like is not null) (book.About, book.Inputs, book.Steps, book.OnFail) = (like.About, [.. like.Inputs.Select(i => i.Copy())], [.. like.Steps.Select(s => { var step = s.Bare(); (step.Summary, step.Undo) = (s.Summary, s.Undo); return step; })], like.OnFail);
        books.Add(book);
        return book;
    }

    public void Remove(string path) => books.RemoveAll(b => b.Path == path);
}

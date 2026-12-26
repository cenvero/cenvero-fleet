// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.Core.Books;

namespace Fleet.App;

/// <summary>
/// Fleet's own playbooks: what is in them, what they ask before a run, and what is
/// being changed. Changes stay here until they are saved or thrown away on purpose,
/// wherever the user goes meanwhile.
/// </summary>
public sealed partial class BookModel : PlaybookModel
{
    private readonly Dictionary<string, BookEditor> editors = [];
    private readonly Dictionary<string, Dictionary<string, string>> typed = [];
    private readonly DemoBooks? demo;

    public BookModel(AppModel app) : base(app, Engine.Fleet)
    {
        if (!app.IsDemo) return;
        demo = new DemoBooks();
        (Catalog, Starters, Secrets, Library) = (demo.Catalog, demo.Starters, demo.Secrets, demo.Library);
        chosen = Library.Playbooks.First().Path;
        Run = demo.Asking;
        Show(demo.Book(chosen));
        Questions = [demo.Asking];
    }

    public StepCatalog? Catalog { get; private set; }
    public IReadOnlyList<Starter> Starters { get; private set; } = [];
    /// <summary>The names of what is in Fleet's secret store.</summary>
    public IReadOnlyList<string> Secrets { get; private set; } = [];
    /// <summary>The chosen playbook with its steps; null while it is read or when it cannot be.</summary>
    public Book? Book { get; private set; }
    /// <summary>What is typed into its form.</summary>
    public Dictionary<string, string> Values { get; private set; } = [];
    /// <summary>The runs that wait for an answer, whichever playbook is chosen.</summary>
    public IReadOnlyList<Ansible.Run> Questions { get; private set; } = [];
    public event Action? QuestionsChanged;

    // Reading

    public override async Task Refresh(IReadOnlyCollection<string> topics, CancellationToken stop = default)
    {
        if (App.Client is not { } client) return;
        Catalog ??= await client.StepCatalog(stop);
        if (Starters.Count == 0) Starters = await client.Starters(stop);
        if (topics.Contains("playbooks.runs"))
        {
            Questions = [.. (await client.PlaybookRuns(Engine, null, stop)).Where(r => r.IsAsking)];
            QuestionsChanged?.Invoke();
        }
        var before = chosen;
        await base.Refresh(topics, stop);
        if (chosen != before || topics.Contains("playbooks.library")) await ReadBook(stop);
    }

    private async Task ReadBook(CancellationToken stop = default)
    {
        if (App.Client is not { } client || chosen is not { } path || Playbook is null) { Show(null); return; }
        try
        {
            var book = await client.Book(path, stop);
            if (chosen == path) Show(book);
        }
        // Why it cannot be read is said in the library.
        catch (FleetError) when (Playbook?.Error is { Length: > 0 }) { if (chosen == path) Show(null); }
    }

    private void Show(Book? book)
    {
        var isOther = book?.Path != Book?.Path;
        Book = book;
        if (book is not null)
        {
            Values = RunForm.Start(book, typed.GetValueOrDefault(book.Path));
            if (isOther) Targets = [.. book.Servers is { Count: > 0 } meant ? meant : Run?.Playbook == book.Path ? Run.Servers : []];
            // An editor without changes has nothing that a newer file would lose.
            if (editors.TryGetValue(book.Path, out var editor) && !editor.IsChanged && editor.Book.Digest != book.Digest) editors[book.Path] = new BookEditor(book, Catalog!);
        }
        Tell("");
    }

    /// <summary>The servers that the playbook itself names come first.</summary>
    protected override void Remember(Ansible.Run last) { if (Targets.Count == 0) base.Remember(last); }

    public override void Choose(string path)
    {
        if (path == chosen) return;
        (Book, Targets) = (null, []);
        if (demo is not null) Run = demo.Last(path);
        base.Choose(path);
        if (demo is not null) Show(demo.Book(path)); else App.Attempt(() => ReadBook());
    }

    public override void Open(string id)
    {
        if (demo is null)
        {
            App.Attempt(async () =>
            {
                var run = await App.Client!.PlaybookRun(Engine, id);
                if (Library.Playbooks.Any(p => p.Path == run.Playbook) && chosen != run.Playbook) (chosen, Book) = (run.Playbook, null);
                Follow(run);
                if (Book is null) await ReadBook();
                Aim(run.Servers);
            });
            return;
        }
        if (Questions.FirstOrDefault(q => q.Id == id) is not { } asked) return;
        Choose(asked.Playbook);
        Run = asked;
        Tell("");
    }

    // Running

    public void Type(string input, string value)
    {
        if (Book is not { } book) return;
        Values[input] = value;
        typed[book.Path] = Values;
        Tell(nameof(Values));
    }

    /// <summary>Whether a run could begin; if not, the first thing that is missing.</summary>
    public string? Missing => Book is not { } book ? "" : Playbook?.Error is { Length: > 0 } error ? error : book.Error.Length > 0 ? book.Error : Targets.Count == 0 ? "Choose the servers first" : RunForm.Missing(book, Values) is { } input ? $"{input.Heading} is missing" : null;

    protected override Task<Ansible.Run> Send(FleetClient client, string playbook, bool trial, bool confirmed) =>
        client.Start(new BookRunRequest { Playbook = playbook, Servers = [.. Targets.Order(StringComparer.Ordinal)], Check = trial, Inputs = RunForm.Answers(Book!, Values), Confirm = confirmed });

    public override void Start(bool trial, Func<string, Task<bool>> confirm)
    {
        if (Missing is not null) return;
        if (demo is null) { base.Start(trial, confirm); return; }
        Run = demo.Start(chosen!);
        Ask();
    }

    public override void Stop()
    {
        if (demo is null) { base.Stop(); return; }
        if (Run is { } now) (now.State, now.Question) = ("canceled", null);
        Ask();
    }

    /// <summary>Answers the question of a run: it goes on, or ends here.</summary>
    public void Answer(Ansible.Run run, bool yes)
    {
        if (demo is not null)
        {
            if (yes) Run = demo.Answered; else (run.State, run.Question) = ("canceled", null);
            Ask();
            return;
        }
        App.Attempt(async () =>
        {
            await App.Client!.Answer(run.Id, yes);
            await Refresh(["playbooks.runs"]);
        }, yes ? "It goes on" : "It ends here");
    }

    private void Ask()
    {
        Questions = Run is { IsAsking: true } ? [Run] : [];
        QuestionsChanged?.Invoke();
        Tell("");
    }

    // Changing

    /// <summary>The chosen playbook while it is changed; null when it is only looked at.</summary>
    public BookEditor? Editor => chosen is null ? null : editors.GetValueOrDefault(chosen);
    public bool IsChanged(string path) => editors.TryGetValue(path, out var editor) && editor.IsChanged;
    public bool HasUnsaved => editors.Values.Any(e => e.IsChanged);

    public void Edit()
    {
        if (Book is not { } book || Catalog is null || Editor is not null) return;
        editors[book.Path] = new BookEditor(book, Catalog);
        Tell("");
        if (App.Client is { } client) App.Attempt(async () => { Secrets = await client.SecretNames(); Tell(nameof(Secrets)); });
    }

    /// <summary>Closes the editor. Whether something is lost has been asked before.</summary>
    public void Discard()
    {
        if (chosen is not null) editors.Remove(chosen);
        Tell("");
    }

    /// <summary>
    /// Saves what is in the editor and closes it. Asks before anything of the file
    /// gets lost; false when it is not saved, and the editor then says why.
    /// </summary>
    public async Task<bool> Save(Func<string, string, string, Task<bool>> confirm)
    {
        if (Editor is not { } editor) return true;
        if (!editor.IsChanged) { Discard(); return true; }
        if (editor.Problems().Count > 0) { Tell(""); return false; }
        if (editor.Book.Comments && !await confirm("Save without the comments?", "Somebody has written notes into this file. Fleet writes the file anew, and they would be gone.", "Save without them")) return false;
        while (true)
        {
            var content = editor.Content();
            try
            {
                var book = demo is not null ? demo.Save(editor, content) : await App.Client!.Save(new BookSave { Path = editor.Book.Path, Digest = editor.Book.Digest, Playbook = content });
                editor.Saved(book, content);
                // Somebody can go on typing while it is saved.
                if (!editor.IsChanged) editors.Remove(book.Path);
                await Show(book, isNew: false);
                return true;
            }
            catch (FleetError error) when (error is { Status: 409, Code: "changed" })
            {
                if (!await confirm("Save over the other changes?", "This playbook was changed somewhere else since you began. If you save yours, those changes are gone.", "Save mine")) return false;
                try { editor.Rebase(await App.Client!.Book(editor.Book.Path)); }
                catch (FleetError problem) { App.Report(problem); return false; }
            }
            catch (FleetError error) when (error.Code == "bad-playbook")
            {
                editor.Refuse(error);
                Tell("");
                return false;
            }
            catch (FleetError error)
            {
                App.Report(error);
                return false;
            }
        }
    }

    /// <summary>Saves the file as text, which is how one is put right that Fleet cannot read. Answers what is wrong, or null.</summary>
    public async Task<string?> Save(Book book, string text)
    {
        try
        {
            await Show(demo is not null ? book : await App.Client!.Save(new BookSave { Path = book.Path, Digest = book.Digest, Text = text }), isNew: false);
            return null;
        }
        catch (FleetError error) { return error is { Status: 409, Code: "changed" } ? "The file was changed somewhere else since you opened it. Close this and look at it again." : error.Message; }
    }

    private async Task Show(Book book, bool isNew)
    {
        if (demo is not null) Library = demo.Library; else await base.Refresh(["playbooks.library"]);
        if (isNew) (chosen, Run) = (book.Path, null);
        if (chosen == book.Path) Show(book); else Tell("");
    }

    /// <summary>Makes a playbook and opens it to be changed.</summary>
    public void Create(string title, string from) => App.Attempt(async () =>
    {
        var book = demo is not null ? demo.New(title, from) : await App.Client!.New(new NewBook { Title = title, From = from });
        await Show(book, isNew: true);
        Edit();
    });

    /// <summary>Deletes the chosen playbook, which has to be one of Fleet's own folder.</summary>
    public void Delete() => App.Attempt(async () =>
    {
        if (Book is not { Own: true } book) return;
        if (demo is not null) demo.Remove(book.Path); else await App.Client!.RemoveBook(book.Path);
        editors.Remove(book.Path);
        (chosen, Book, Run) = (null, null, null);
        if (demo is null) { await Refresh(["playbooks.library"]); return; }
        Library = demo.Library;
        Tell("");
        if (Library.Playbooks.FirstOrDefault() is { } next) Choose(next.Path);
    });

    /// <summary>Copies a file of this computer beside the chosen playbook; answers the name the step uses.</summary>
    public async Task<string?> BringFile(string source)
    {
        if (Editor is not { } editor) return null;
        if (demo is not null) return "files/" + Path.GetFileName(source);
        try { return await App.Client!.BringFile(editor.Book.Path, source); }
        catch (FleetError problem) { App.Report(problem); return null; }
    }
}

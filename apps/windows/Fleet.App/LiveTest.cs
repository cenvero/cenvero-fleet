// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Diagnostics;
using Fleet.App.Views;
using Fleet.Core.Books;
using ActivityKind = Fleet.Core.ActivityKind;

namespace Fleet.App;

/// <summary>
/// Uses the app like a person would, against a real daemon with real agents,
/// on the build machine: scripts/live-test.ps1. Off unless FLEET_LIVE names a folder.
/// </summary>
internal static partial class LiveTest
{
    private static int failures;
    private static string folder = "";

    public static async void Run(MainWindow window, string output)
    {
        folder = output;
        Snapshots.Stand(window, 1440, 940);
        window.Preferences.Theme = "dark";
        window.ApplyTheme();
        window.Model.StayConnected();
        try { await Use(window); }
        catch (Exception problem) { Check("no error", false, problem.ToString()); }
        Console.WriteLine(failures == 0 ? "live test passed" : $"live test: {failures} problems");
        // Like a person: the terminals are gone, and the app has to end by itself.
        Environment.ExitCode = failures == 0 ? 0 : 1;
        window.Quit();
    }

    private static void Check(string what, bool good, string detail = "")
    {
        if (!good) failures++;
        Console.WriteLine(good ? $"ok   {what}" : $"BAD  {what}: {detail}");
    }

    /// <summary>Waits until something is true.</summary>
    private static async Task Until(string what, Func<bool> good, Func<string> detail, double seconds = 30)
    {
        var watch = Stopwatch.StartNew();
        while (!good() && watch.Elapsed.TotalSeconds < seconds) await Task.Delay(100);
        Check(what, good(), detail());
    }

    private static Task Picture(MainWindow window, string name) => Snapshots.Shoot(window.Handle, Path.Combine(folder, $"live-{name}.png"));

    /// <summary>A program that does not know the app and whose update changes nothing.</summary>
    private static async Task FromBeforeTheApp(AppModel model)
    {
        const string variable = "FLEET_PROGRAM";
        var real = Environment.GetEnvironmentVariable(variable) ?? "";
        var old = Path.Combine(Path.GetDirectoryName(real)!, "old.cmd");
        File.WriteAllText(old, "@if \"%1\"==\"update\" exit /b 0\r\n@echo Error: unknown command \"%1\" for \"fleet\" 1>&2\r\n@exit /b 1\r\n");
        Environment.SetEnvironmentVariable(variable, old);
        model.Reconnect();
        await Until("a fleet from before the app is noticed", () => model.Setup is { Kind: SetupKind.TooOld, Command: null, Button: "Update Fleet" }, () => $"{model.Setup}");
        model.Continue();
        await Until("an update that changes nothing is said plainly", () => model.Setup.Kind == SetupKind.Failed && model.Setup.Text.Contains("still a version from before the app", StringComparison.Ordinal), () => $"{model.Setup}");
        Environment.SetEnvironmentVariable(variable, real);
        File.Delete(old);
        model.Continue();
    }

    private static async Task Use(MainWindow window)
    {
        var model = window.Model;
        await FromBeforeTheApp(model);
        await Until("a fresh computer asks to be set up", () => model.Setup.Kind == SetupKind.Fresh, () => $"{model.Setup}");
        await Task.Delay(700);
        await Picture(window, "1-fresh");
        model.Continue();
        await Until("set up and connected", () => model.Setup.Kind == SetupKind.Ready && model.Client is not null, () => $"{model.Setup}");
        Check("no servers yet", model.Servers.Count == 0, string.Join(' ', model.Servers.Select(s => s.Name)));
        await Task.Delay(700);
        await Picture(window, "2-empty");

        // The script stops the daemon, which the app has to start again, and adds these from outside.
        string Names() => $"{string.Join(", ", model.Servers.Select(s => $"{s.Name} {s.Health} {s.Cpu} {s.Memory} {s.Disk}"))}, online {model.Online}, {model.Notice?.Text}";
        await Until("servers added elsewhere appear", () => model.Servers.Count == 3, Names, 90);
        await Until("their readings arrive", () => model.Servers.All(s => s is { Cpu: not null, Memory: not null, Disk: not null }), Names, 60);
        await Until("tags make groups", () => model.Groups.Order().SequenceEqual(["Production", "Staging"]), () => string.Join(' ', model.Groups));
        // The servers come first, and it says so once everything else is read, too.
        await Until("connected again after the restart", () => model.Online && model.Setup.Kind == SetupKind.Ready, () => $"online {model.Online}, {model.Setup}");
        await Task.Delay(700);
        await Picture(window, "3-fleet");
        if (model.Client is not { } client || model.Servers.Count == 0) return;
        var name = model.Servers[0].Name;

        window.Go("run");
        var runner = model.Runner;
        string Answers() => $"{runner.Phase}, {string.Join(" | ", runner.Answers.Select(a => $"{string.Join(',', a.Servers)} {a.Status} {a.Output}"))}, {model.Notice?.Text}";
        runner.Aim(model.Servers.Select(s => s.Name));
        runner.Command = "echo same";
        runner.Run(_ => Task.FromResult(true));
        await Until("a command on all servers ends", () => runner.Phase == Phase.Done, Answers);
        Check("equal answers are one group", runner.Answers is [{ Servers.Count: 3, Output: "same" }], Answers());
        // The script gives each agent another value.
        runner.Command = "echo %FLEET_LIVE_NAME%";
        runner.Run(_ => Task.FromResult(true));
        await Until("a second command starts afresh", () => runner.Ran == runner.Command && runner.Phase == Phase.Done, Answers);
        Check("different answers are kept apart", runner.Answers.Count == 3 && runner.Answers.All(a => a.Servers is [var server] && (a.Output == server || model.Server(server) is { IsWindows: false })), Answers());
        await Task.Delay(500);
        await Picture(window, "4-run");

        // Both halves can run side by side, each with a fleet of its own.
        var half = Environment.GetEnvironmentVariable("FLEET_LIVE_PART") ?? "";
        if (half != "files") await UseServers(window, client, name);
        if (half != "servers") await UseTheRest(window, client, name);
        if (half == "files") return;

        // One agent dies.
        window.Go("home");
        if (Environment.GetEnvironmentVariable("FLEET_LIVE_PIDS") is not { } pids || !int.TryParse(File.ReadLines(pids).LastOrDefault(), out var pid)) { Check("the agents' process ids are known", false); return; }
        Process.GetProcessById(pid).Kill();
        await Until("a dead server is noticed", () => model.Servers.Any(s => s.Health == Health.Offline), Names, 90);
        await Until("and it is what the page is about", () => model.Headline.Title == "Two of your three servers are fine", () => $"{model.Headline}");
        await Task.Delay(700);
        await Picture(window, "8-offline");
    }

    /// <summary>What one does with servers: jobs, playbooks, their pages, terminals, and all that Fleet does for them.</summary>
    private static async Task UseServers(MainWindow window, FleetClient client, string name)
    {
        var model = window.Model;
        await UseJobs(window, client, name);
        await UseBooks(window, client, name);
        await UseReminder(window, client);
        await UseAdding(window, client);

        window.Open(name);
        await Until("the server's page opens", () => window.Page is ServerPage { IsLoaded: true }, () => $"{window.Page}");
        await Task.Delay(1500);
        await Picture(window, "5-server");
        await UsePages(window, name, model.Servers.First(s => s.Name != name).Name);
        await UseServices(window, client, name);
        await UseFiles(model, client, name);
        await UseTerminal(window);
        await UseFeatures(window, client);
    }

    /// <summary>Groups, menus, files, settings, and what the app is in Windows.</summary>
    private static async Task UseTheRest(MainWindow window, FleetClient client, string name)
    {
        var model = window.Model;
        await UseGroups(window);
        await UseEditing(window, client, name);
        await UseMenus(window);
        await UseFileManager(window, client, name);
        await UseManaging(window, client);

        // The app's own update asks the real server.
        window.Go("settings");
        window.Updater.Check();
        await Until("the check for a new app ends", () => !window.Updater.Working, () => window.Updater.Text, 60);
        Console.WriteLine($"note the check says: {window.Updater.Phase}, {window.Updater.Text}");
        await Task.Delay(500);
        await Picture(window, "9-settings");
        using (var tray = new Tray(window.Handle))
        {
            Check("Windows takes the icon for the notification area", tray.IsThere);
            tray.Show("Fleet: One server needs you", true);
        }
        var notifier = new Notifier();
        notifier.Start();
        Console.WriteLine($"note notifications work in this session: {notifier.Works}");
        if (notifier.Works) { notifier.Tell("db-01 needs you", "A <b>test</b> & more", "db-01", "live"); await Task.Delay(1500); }
        notifier.Stop();

        window.Go("activity");
        await Until("what happened is in the history", () => model.Past.Events.Any(e => e.Kind == ActivityKind.Exec), () => string.Join(", ", model.Past.Events.Select(e => e.Title)));
        await Task.Delay(700);
        await Picture(window, "6-activity");
        window.Go("playbooks");
        await Task.Delay(700);
        await Picture(window, "7-playbooks");
    }

    /// <summary>Only a Linux server has a shell; the script starts one where it can.</summary>
    private static async Task UseTerminal(MainWindow window)
    {
        var name = window.Model.Servers.FirstOrDefault(s => !s.IsWindows)?.Name;
        if (Environment.GetEnvironmentVariable("FLEET_LIVE_LINUX") is not { Length: > 0 }) { Console.WriteLine("skip the terminal: there is no Linux server"); return; }
        Check("there is a Linux server", name is not null);
        if (name is null) return;
        window.OpenTerminal(name);
        var terminal = window.Terminals!.Panel(name)!;
        var (columns, rows) = await terminal.Size().WaitAsync(TimeSpan.FromSeconds(30));
        var screen = "";
        async Task Shows(string what, string text)
        {
            var watch = Stopwatch.StartNew();
            while (!(screen = await terminal.Screen()).Contains(text, StringComparison.Ordinal) && watch.Elapsed.TotalSeconds < 30) await Task.Delay(200);
            Check(what, screen.Contains(text, StringComparison.Ordinal), $"{columns}x{rows}, {terminal.EndedBecause}\n{screen.Trim()}");
        }
        await Shows("the terminal shows a prompt", "#");
        terminal.Type("echo \"answer-$((40+2))-$(stty size | tr ' ' x)\"\r");
        await Shows("typing in the terminal works", "answer-42-");
        await Shows("the shell knows the size of the terminal", $"answer-42-{rows}x{columns}");
        await Task.Delay(500);
        await Picture(window, "5b-terminal");
        // A shell goes on while another page is shown.
        window.Go("home");
        await Task.Delay(400);
        terminal.Type("echo still-$((6*7))\r");
        await Task.Delay(400);
        window.Go("terminal");
        await Shows("a shell goes on while another page is shown", "still-42");
        window.OpenTerminal(name);
        Check("a server can have several shells", window.Terminals!.Count == 2);

        // One in a window of its own, which goes on while the main window does something else.
        window.OpenFloating(name);
        window.OpenFloating(name);
        Check("a server has one floating terminal", window.Floats.Count == 1 && window.Floats[0].Words.StartsWith(name, StringComparison.Ordinal), string.Join("; ", window.Floats.Select(f => f.Words)));
        var floating = window.Floats[0].Panel;
        await floating.Size().WaitAsync(TimeSpan.FromSeconds(30));
        async Task Floats(string what, string text)
        {
            var watch = Stopwatch.StartNew();
            var said = "";
            while (!(said = await floating.Screen()).Contains(text, StringComparison.Ordinal) && watch.Elapsed.TotalSeconds < 30) await Task.Delay(200);
            Check(what, said.Contains(text, StringComparison.Ordinal), $"{floating.EndedBecause}\n{said.Trim()}");
        }
        await Floats("a floating terminal shows a prompt", "#");
        window.Go("servers");
        floating.Type("echo floats-$((6*7))\r");
        await Floats("it goes on while another page is shown", "floats-42");
        var (client, first) = (window.Model.Client!, floating.Session);
        // Fleet still knows a shell for a while after its end, but takes nothing for it any more.
        async Task<bool> IsThere(string? session) { try { await client.Type(session ?? "", [13]); return true; } catch (FleetError) { return false; } }
        Check("its shell is there", await IsThere(first), $"{first}");
        window.Floats[0].Close();
        var isGone = false;
        for (var i = 0; i < 25 && !isGone; i++) { await Task.Delay(200); isGone = !await IsThere(first); }
        Check("a closed window has ended its shell", window.Floats.Count == 0 && isGone, $"{first}");
        window.OpenFloating(name);
        await Until("another one opens", () => window.Floats is [{ Panel.Session: not null }], () => $"{window.Floats.Count}", 30);
        var second = window.Floats[0].Panel.Session;
        await window.CloseFloats().WaitAsync(TimeSpan.FromSeconds(10));
        // Fleet has taken the word that it shall end, and ends it then.
        isGone = false;
        var ends = Stopwatch.StartNew();
        while (!isGone && ends.Elapsed.TotalSeconds < 5) { isGone = !await IsThere(second); if (!isGone) await Task.Delay(50); }
        Check("nothing is left when the main window closes", window.Floats.Count == 0 && isGone, $"{second}");
        Console.WriteLine($"note its shell had ended {ends.ElapsedMilliseconds} ms after the window was closed");
        window.Go("terminal");
        window.Terminals.Close(name);
        terminal.Type("exit\r");
        await Until("the end of the shell is noticed", () => terminal.EndedBecause is not null, () => screen);
        window.Terminals.Close(name);
        Check("closed shells are gone", window.Terminals.Count == 0);
    }

    /// <summary>
    /// Straight from one server to another while the first one is still being asked,
    /// as the search does it: nothing of the first may show up on the second.
    /// </summary>
    private static async Task UsePages(MainWindow window, string first, string second)
    {
        var place = Directory.CreateTempSubdirectory("fleet first ").FullName;
        window.Open(first, Part.Files, null);
        await Until("a server's files are listed", () => (window.Page as ServerPage)?.Files is { Folder.Length: > 1 }, () => $"{(window.Page as ServerPage)?.Files?.Folder}");
        var page = (ServerPage)window.Page!;
        page.Files?.Open(place);
        window.Open(second, Part.Files);
        await Until("the next server has a page of its own", () => window.Page is ServerPage { Files: not null } now && now != page && now.Server == second, () => $"{window.Page}");
        await Task.Delay(2500);
        var shown = (window.Page as ServerPage)?.Files?.Folder;
        Check("nothing of the first server is on it", shown != place && (window.Page as ServerPage)?.Server == second, $"{shown}");
        Directory.Delete(place);
    }

    /// <summary>Asks the servers for things as the buttons do. Nothing here changes them.</summary>
    private static async Task UseJobs(MainWindow window, FleetClient client, string name)
    {
        var (model, jobs) = (window.Model, window.Model.Jobs);
        List<string> all = [.. model.Servers.Select(s => s.Name)];
        string Last(string task) => jobs.Last(task) is { } run ? $"{run.State}: {string.Join(" | ", run.Results.Select(r => $"{r.Server} {r.State} {r.Summary} {r.Value?.Text} {r.Details}"))}, {model.Notice?.Text}" : $"none, {model.Notice?.Text}";
        await Until("this fleet can do jobs", () => model.Has("tasks") && jobs.Offers.Count >= 8, () => string.Join(' ', jobs.Offers.Select(o => o.Id)));
        if (jobs.Offers.Count == 0) return;
        var linux = model.Servers.FirstOrDefault(s => !s.IsWindows)?.Name;
        Check("services and ports are offered on Linux only", !jobs.Can("service", name) && !jobs.Can("open-port", name) && jobs.Can("restart", all)
            && (linux is null || (jobs.Can("service", linux) && jobs.Can("open-port", linux) && !jobs.Can("service", all))), string.Join(' ', model.Servers.Select(s => $"{s.Name} {s.Os}")));

        window.Go("compare");
        jobs.Ask("compare", all, ("what", "system"));
        await Until("servers can be compared", () => jobs.Last("compare") is { IsOver: true }, () => Last("compare"), 60);
        var answers = Jobs.Compared(jobs.Last("compare")?.Results ?? []);
        Check("every server has said what it is", answers.Sum(a => a.Servers.Count) == all.Count && answers.All(a => a.Text.Length > 0), Last("compare"));
        if (linux is not null)
            Check("the systems are shown apart", answers is [{ Servers.Count: 2 } windows, { Servers: [var odd] }] && odd == linux && !windows.Servers.Contains(linux) && Jobs.Difference(answers) == $"{linux} is different", Last("compare"));
        await Task.Delay(500);
        await Picture(window, "4d-jobs");
        window.HideJobs();
        await Task.Delay(500);
        await Picture(window, "4b-compare");

        var place = Directory.CreateTempSubdirectory("fleet size ").FullName;
        Directory.CreateDirectory(Path.Combine(place, "big"));
        await File.WriteAllBytesAsync(Path.Combine(place, "big", "file.bin"), new byte[3 << 20]);
        await File.WriteAllBytesAsync(Path.Combine(place, "small.bin"), new byte[1 << 20]);
        jobs.Ask("disk-space", [name], ("path", place));
        await Until("folders are measured", () => jobs.Last("disk-space") is { IsOver: true }, () => Last("disk-space"), 60);
        var items = jobs.Last("disk-space", name)?.Value?.Items ?? [];
        Check("the largest comes first", items.FirstOrDefault() is { Folder: true, Bytes: >= 3 << 20 } first && first.Path.EndsWith("big", StringComparison.Ordinal), Last("disk-space"));
        window.HideJobs();
        window.Open(name);
        await Task.Delay(1500);
        await Picture(window, "4e-storage");
        Directory.Delete(place, recursive: true);

        // What a server cannot do is refused in a sentence, and that is no failure.
        jobs.Ask("service", [name], ("unit", "nginx.service"), ("action", "restart"));
        await Until("a server says what it cannot do", () => jobs.Last("service") is { IsOver: true }, () => Last("service"));
        Check("that is no failure", jobs.Last("service") is { Sign: JobState.Refused, Problems: 0, CanStop: false } && jobs.Last("service", name) is { IsBad: false, Words.Length: > 0 }, Last("service"));
        await Task.Delay(500);
        await Picture(window, "4f-refused");

        window.HideJobs();
        jobs.Ask("restart", [name]);
        await Until("a restart asks first", () => window.open is JobDialog && jobs.Last("restart") is null, () => Last("restart"));
        await Task.Delay(500);
        await Picture(window, "4c-question");
        window.open?.Hide();
        await Task.Delay(300);
        Check("without a yes nothing is restarted", jobs.Last("restart") is null, Last("restart"));

        // The same job, held back until a person has looked at it.
        await client.Start(new JobOrder { Task = "compare", Servers = [name], Params = new Dictionary<string, string> { ["what"] = "kernel" }, RequireApproval = true });
        string Requests() => string.Join(", ", model.Approvals.Select(a => $"{a.Server} {a.Status} {a.Task}"));
        await Until("a request says which job it is", () => model.Approvals.Any(a => a is { Status: "pending", Task: "compare" }), Requests);
        window.Go("approvals");
        await Task.Delay(700);
        await Picture(window, "4g-approval");
        if (model.Approvals.FirstOrDefault(a => a.Status == "pending") is { } request) await client.Decide(request.Id, false);
        await Until("a rejected request is decided", () => model.Approvals.All(a => a.Status != "pending"), Requests);
    }

    /// <summary>
    /// Makes a playbook of Fleet's own in the editor, tries it, runs it on both Windows servers one
    /// after the other, answers its question, takes a run back, puts a broken file right, approves a
    /// request and deletes it again.
    /// </summary>
    private static async Task UseBooks(MainWindow window, FleetClient client, string name)
    {
        var (model, books) = (window.Model, window.Model.Books);
        await Until("Fleet has playbooks of its own", () => books.IsThere && books.Catalog is { Steps.Count: >= 8 } && books.Starters.Count > 0, () => $"{books.IsThere} {books.Catalog?.Steps.Count} {books.Starters.Count} {model.Notice?.Text}");
        if (books.Catalog is not { } catalog) return;
        var place = Directory.CreateTempSubdirectory("fleet books ").FullName;
        List<string> servers = [.. model.Servers.Where(s => s.IsWindows).Select(s => s.Name)];
        string State() => $"{books.Run?.State} {books.Run?.Error} {string.Join(" | ", books.Run?.Tasks.SelectMany(t => t.Results.Select(r => $"{t.Name}/{r.Server}: {r.Status} {r.Message}")) ?? [])}, {books.Missing}, {model.Notice?.Text}";
        string File_(string server) => Path.Combine(place, server + ".txt");

        window.Go("playbooks");
        await Task.Delay(700);
        await Picture(window, "11-books");
        books.Create("A test of the app", "");
        window.ShowBook(books);
        await Until("a new playbook opens in the editor", () => (window.Page as BookPage)?.Editor is not null && books.Editor is { Steps.Count: 0 }, () => $"{window.Page} {model.Notice?.Text}");
        if ((window.Page as BookPage)?.Editor is not { } view || books.Editor is not { } editor) return;
        StepField Field(string kind, string id) => catalog.Kind(kind)!.Fields.Find(f => f.Id == id)!;
        System.Text.Json.Nodes.JsonNode Say(string text) => System.Text.Json.Nodes.JsonValue.Create(text);
        var file = view.Add("file");
        editor.Set(file.Step, Field("file", "to"), Say(Path.Combine(place, "{{server}}.txt")));
        var source = editor.Form(file.Step).Single(p => p.Group is not null);
        editor.Pick(file.Step, source, Field("file", "text"));
        editor.Set(file.Step, Field("file", "text"), Say("hello from {{server}}, {{word}}"));
        editor.Set(file.Step, Field("file", "values"), System.Text.Json.Nodes.JsonValue.Create(true));
        view.Changed(file);
        var ask = view.Add("ask");
        editor.Set(ask.Step, Field("ask", "question"), Say("Shall it go on?"));
        view.Changed(ask);
        editor.Inputs.Add(new BookInput { Name = "word", Label = "A word", Default = "fine" });
        editor.Inputs.Add(new BookInput { Name = "who", Label = "Who", Required = true });
        editor.Rollout.First = 1;
        await Task.Delay(500);
        await Picture(window, "11b-editor");
        Check("it can be saved", editor.Problems().Count == 0 && editor.IsChanged && await books.Save((_, _, _) => Task.FromResult(true)) && books.Editor is null, $"{string.Join(", ", editor.Problems())} {model.Notice?.Text}");
        await Until("its steps are shown", () => books.Book is { Steps.Count: 2, Inputs.Count: 2 } && !books.HasUnsaved, State);

        books.Aim(servers);
        Check("a question without a usual answer has to be answered", books.Book?.Inputs[1].Required == true && books.Missing is { Length: > 0 }, State());
        books.Type("who", "me");
        books.Start(trial: true, _ => Task.FromResult(true));
        await Until("trying it changes nothing", () => books.Run is { IsOver: true, Check: true }, State, 60);
        Check("but says what it would do", !File.Exists(File_(name)) && books.Run?.Tasks.FirstOrDefault()?.Results.Count(r => r.Status == "changed") == servers.Count, State());

        books.Type("word", "well");
        books.Start(trial: false, _ => Task.FromResult(true));
        await Until("after the first server it asks", () => books.Run is { IsAsking: true, Check: false }, State, 60);
        await Until("the overview and the menu say so", () => model.Insights.Any(i => i.Kind == InsightKind.Question) && books.Questions.Count == 1, State);
        Check("only the first server had its turn", books.Run?.Question?.Servers.Count == 1 && servers.Count(s => File.Exists(File_(s))) == 1, State());
        await Task.Delay(500);
        await Picture(window, "11c-asking");
        window.Go("home");
        await Task.Delay(700);
        await Picture(window, "11d-overview");
        window.OpenRun(books.Questions[0].Id);
        // Asked once for each group.
        for (var i = 0; i < 2 && books.Run is { IsOver: false } run; i++)
        {
            var question = run.Question?.Id;
            books.Answer(run, yes: true);
            await Until("a yes lets it go on", () => books.Run is { IsOver: true } || books.Run is { IsAsking: true } now && now.Question!.Id != question, State, 60);
        }
        Check("it worked everywhere", books.Run?.State == "succeeded" && servers.All(s => File.Exists(File_(s)) && File.ReadAllText(File_(s)) == $"hello from {s}, well"), State());
        await Until("nothing is asked any more", () => books.Questions.Count == 0 && !model.Insights.Any(i => i.Kind == InsightKind.Question), State);
        await Task.Delay(500);
        await Picture(window, "11e-done");
        // A no ends it before the next server has its turn.
        books.Type("word", "later");
        books.Start(trial: false, _ => Task.FromResult(true));
        await Until("it asks again", () => books.Run is { IsAsking: true }, State, 60);
        if (books.Run is not { Question.Servers: [var begun, ..] } halted) return;
        books.Answer(halted, yes: false);
        await Until("a no stops it", () => books.Run is { State: "canceled" }, State, 60);
        Check("the other server is left alone", servers.All(s => File.ReadAllText(File_(s)) == $"hello from {s}, {(s == begun ? "later" : "well")}"), State());
        await Until("and nothing is asked any more", () => books.Questions.Count == 0, State);
        await Task.Delay(500);
        await Picture(window, "11i-stopped");
        var before = File.ReadAllText(File_(name));

        var path = books.Book!.Path;
        var good = await File.ReadAllTextAsync(path);

        // The daemon says where a mistake is.
        var wrong = books.Book.Content();
        wrong.Steps.Add(new BookStep { Name = "Wait", Kind = "wait", Fields = new System.Text.Json.Nodes.JsonObject { ["port"] = 70000 } });
        FleetError? refused = null;
        try { await client.Save(new BookSave { Path = path, Digest = books.Book.Digest, Playbook = wrong }); } catch (FleetError error) { refused = error; }
        Check("a mistake is said with its place", refused is { Code: "bad-playbook", Step: 2, Field: "port" }, $"{refused?.Code} {refused?.Step} {refused?.Field} {refused?.Message}");

        // A step that fails takes back what came before it. Meanwhile somebody else writes into the file.
        books.Edit();
        await Until("the playbook opens in the editor again", () => (window.Page as BookPage)?.Editor is not null && books.Editor is not null, State);
        if ((window.Page as BookPage)?.Editor is not { } second || books.Editor is not { } again) return;
        again.Set(again.Steps[0], Field("file", "text"), Say("this must not stay"));
        again.Remove(again.Steps[1]);
        var fails = second.Add("command");
        again.Set(fails.Step, Field("command", "apply"), Say("exit 1"));
        again.OnFail = "rollback";
        await File.AppendAllTextAsync(path, "\n# a note of somebody else\n");
        List<string> asked = [];
        var saved = await books.Save((title, _, _) => { asked.Add(title); return Task.FromResult(true); });
        Check("other changes are not lost without a question", saved && asked.Count > 0, $"{string.Join(", ", asked)} {string.Join(", ", again.Problems())} {model.Notice?.Text}");
        books.Aim([name]);
        books.Start(trial: false, _ => Task.FromResult(true));
        await Until("a failed step ends the run", () => books.Run is { State: "failed" }, State, 60);
        Check("what it did is taken back", File.ReadAllText(File_(name)) == before && books.Run?.Tasks.FirstOrDefault()?.Results.Any(r => r.Undo?.Status == "undone") == true, State());
        await Task.Delay(500);
        await Picture(window, "11f-undone");

        await File.WriteAllTextAsync(path, "fleet: 2\nname: [\n");
        window.Go("playbooks");
        await Until("a broken file says what is wrong with it", () => books.Book is { IsBroken: true }, () => $"{books.Book?.Error} {books.Playbook?.Error}");
        window.ShowBook(books);
        await Task.Delay(700);
        await Picture(window, "11g-broken");
        Check("and can be put right as text", books.Book is { } broken && await books.Save(broken, good) is null && books.Book is { IsBroken: false, Steps.Count: 2 }, $"{books.Book?.Error}");

        string Requests() => string.Join(", ", model.Approvals.Select(a => $"{a.Status} {a.Playbook?.RunId} {a.Playbook?.Title}"));
        var held = await client.Start(new BookRunRequest { Playbook = path, Servers = [name], Inputs = new Dictionary<string, string> { ["word"] = "held", ["who"] = "me" }, Check = true, RequireApproval = true });
        await Until("a held back playbook is a request", () => model.Approvals.Any(a => a is { Status: "pending", Playbook.RunId: var id } && id == held.Id), Requests);
        window.Go("approvals");
        await Task.Delay(700);
        await Picture(window, "11h-approval");
        if (model.Approvals.FirstOrDefault(a => a.Playbook?.RunId == held.Id) is { } request) (window.Page as ApprovalsPage)?.Decide(request, true);
        await Until("it runs after a yes on the page", () => model.Approvals.All(a => a.Status != "pending"), Requests);
        var state = "";
        for (var i = 0; i < 100 && (state = (await client.PlaybookRun(Engine.Fleet, held.Id)).State) != "succeeded"; i++) await Task.Delay(200);
        Check("and it worked", state == "succeeded", state);

        window.ShowBook(books);
        await Task.Delay(500);
        books.Delete();
        await Until("a deleted playbook is gone", () => books.Library.Playbooks.All(p => p.Path != path), State);

        // From a starter, with a file of this computer and in another order. It is only saved, never run.
        window.Go("playbooks");
        await Task.Delay(300);
        var starter = books.Starters[0];
        books.Create("From a starter", starter.Id);
        window.ShowBook(books);
        await Until("a starter opens with its steps", () => (window.Page as BookPage)?.Editor is not null && books.Editor is { Title: "From a starter", Steps.Count: > 0 }, () => $"{starter.Id} {books.Editor?.Title} {books.Editor?.Steps.Count} {model.Notice?.Text}");
        if ((window.Page as BookPage)?.Editor is not { } third || books.Editor is not { } ready) return;
        var (count, home) = (ready.Steps.Count, Path.GetDirectoryName(ready.Book.Path)!);
        var mine = Path.Combine(place, "a file of mine.txt");
        await File.WriteAllTextAsync(mine, "brought along");
        var brought = await books.BringFile(mine) ?? "";
        Check("a file is brought beside the playbook", brought.Length > 0 && File.Exists(Path.Combine(home, brought)) && File.ReadAllText(Path.Combine(home, brought)) == "brought along", $"{brought} {model.Notice?.Text}");
        var copies = third.Add("file");
        ready.Set(copies.Step, Field("file", "to"), Say("/srv/mine.txt"));
        ready.Set(copies.Step, Field("file", "from"), Say(brought));
        third.Changed(copies);
        third.Move(copies, -1);
        List<string> order = [.. ready.Steps.Select(s => s.Name)];
        await Task.Delay(500);
        await Picture(window, "11j-starter");
        Check("it is saved", await books.Save((_, _, _) => Task.FromResult(true)), $"{string.Join(", ", ready.Problems())} {model.Notice?.Text}");
        var kept = await client.Book(ready.Book.Path);
        Check("in the order that was shown", order.Count == count + 1 && order[^2] == copies.Step.Name && kept.Steps.Select(s => s.Name).SequenceEqual(order) && kept.Steps[^2].Fields.Text("from") == brought, $"{string.Join(", ", order)}; {string.Join(", ", kept.Steps.Select(s => s.Name))}");
        Check("and was not run", (await client.PlaybookRuns(Engine.Fleet, ready.Book.Path)).Count == 0);
        books.Delete();
        await Until("it is gone as well", () => books.Library.Playbooks.All(p => p.Path != ready.Book.Path), State);
        Directory.Delete(place, recursive: true);
    }

    /// <summary>
    /// Makes the disk of this computer look full with one large file, which takes no time to
    /// make, and puts the warnings off until tomorrow.
    /// </summary>
    private static async Task UseReminder(MainWindow window, FleetClient client)
    {
        var model = window.Model;
        List<Insight> Full() => [.. model.Insights.Where(i => i.Kind == InsightKind.DiskFull)];
        string Said() => string.Join(", ", model.Insights.Select(i => $"{i.Server} {i.Kind} {i.Title} {string.Join('+', i.Alerts)}"));
        var metrics = (await client.Detail(model.Servers.First(s => s.IsWindows).Name)).Metrics;
        var drive = DriveInfo.GetDrives().FirstOrDefault(d => d is { IsReady: true, DriveType: DriveType.Fixed } && d.TotalSize == metrics?.DiskTotalBytes);
        if (drive is null) { Console.WriteLine($"skip the reminder: no drive has {metrics?.DiskTotalBytes} bytes"); return; }
        var file = Path.Combine(drive.Name == Path.GetPathRoot(Path.GetTempPath()) ? Path.GetTempPath() : drive.Name, $"fleet-live-{Environment.ProcessId}.bin");
        try
        {
            // From 85% on there is a warning, from 95% on it is urgent.
            var more = (long)(drive.TotalSize * 0.88) - (drive.TotalSize - drive.TotalFreeSpace);
            if (more > 0) await using (var large = new FileStream(file, FileMode.CreateNew)) large.SetLength(more);
            window.Go("home");
            await Until("a full disk is a matter for the user", () => Full().Any(i => i.Alerts.Count > 0 && i.Steps.Any(s => s.Id == "later")), Said, 60);
            Check("a terminal is offered on Linux only", Full().All(i => !i.Steps.Any(s => s.Id == "open-terminal") || model.HasTerminal(i.Server)), Said());
            await Task.Delay(700);
            await Picture(window, "3b-disk");
            var alerts = new HashSet<string>();
            // Every server here is on the same disk.
            var watch = Stopwatch.StartNew();
            while (watch.Elapsed.TotalSeconds < 14)
            {
                foreach (var insight in Full())
                {
                    alerts.UnionWith(insight.Alerts);
                    window.Act(insight, insight.Steps.First(s => s.Id == "later"));
                }
                await Task.Delay(500);
            }
            // Fleet itself has to keep quiet, not only this app, also after the next readings.
            var open = (await client.Insights()).Items;
            Check("until tomorrow Fleet does not speak of it", alerts.Count > 0 && !open.Any(i => i.AlertIds.Any(alerts.Contains)) && Full().Count == 0, $"{string.Join(' ', alerts)}; {string.Join(", ", open.Select(i => $"{i.Server} {i.Title}"))}; {model.Notice?.Text}");
        }
        finally { File.Delete(file); }
    }

    /// <summary>
    /// Adding a server as far as it goes without a release: at an address where nothing is, and on
    /// the Linux system of the script, which lets the agent in but has no systemd to run it.
    /// </summary>
    private static async Task UseAdding(MainWindow window, FleetClient client)
    {
        var model = window.Model;
        string Names() => string.Join(' ', model.Servers.Select(s => $"{s.Name} {s.Health}"));
        window.Go("home");
        window.AddServer();
        await Until("the dialog for a new server opens", () => window.open is AddServerDialog { IsLoaded: true }, () => $"{window.open}");
        if (window.open is not AddServerDialog dialog) return;
        var (reached, problem) = await dialog.Try("new-01", "127.0.0.1", 1, "none");
        Check("a wrong address fails at the first step, in plain words", reached == "connect" && problem == "Nothing answers at 127.0.0.1, port 1 Check the address and the port.", $"{reached}: {problem}");
        Check("nothing of it stays in the list", (await client.Overview()).Servers.All(s => s.Name != "new-01"), Names());
        await Task.Delay(500);
        await Picture(window, "10-wrong-address");
        if (int.TryParse(Environment.GetEnvironmentVariable("FLEET_LIVE_SSH"), out var port))
        {
            (reached, problem) = await dialog.Try("new-02", "127.0.0.1", port, Environment.GetEnvironmentVariable("FLEET_LIVE_PASSWORD") ?? "");
            Check("a server lets the agent in and says that it cannot run it", reached == "start" && problem.Contains("systemd", StringComparison.Ordinal), $"{reached}: {problem}: {dialog.Said}");
            await Task.Delay(500);
            await Picture(window, "10b-unsupported");
            Check("it does not stay in the list, as nothing was changed there", (await client.Overview()).Servers.All(s => s.Name != "new-02"), Names());
        }
        else Console.WriteLine("skip signing in: there is no SSH server");
        dialog.Hide();
        await Until("the dialog closes", () => window.open is null, () => "");
        // One that was added without its agent, as the command line can.
        await client.Command(["server", "add"], ["--mode", "direct", "--port", "1", "--no-agent", "--", "new-03", "127.0.0.1"]);
        await Until("it is on the list", () => model.Servers.Any(s => s.Name == "new-03"), Names, 60);
        await Until("a server without an agent does not count as running", () => model.Headline.Title == "Three of your four servers are fine", () => $"{model.Headline} {Names()}");
        await client.Command(["server", "remove"], ["--force", "--", "new-03"]);
        await Until("the list is as before", () => model.Servers.Count == 3, Names, 60);
    }

    /// <summary>These agents run on Windows, which has no services for fleet: the page has to say so.</summary>
    private static async Task UseServices(MainWindow window, FleetClient client, string name)
    {
        window.Open(name, Part.Services);
        await Task.Delay(1500);
        await Picture(window, "5c-services");
        try { Check("services are listed, or it is said why not", await client.Services(name) is { Live: true } or { Error.Length: > 0 }); }
        catch (FleetError problem) { Check("services are listed, or it is said why not", problem.Message.Length > 0); }
    }

    private static async Task UseFiles(AppModel model, FleetClient client, string name)
    {
        var place = Directory.CreateTempSubdirectory("fleet live ü ").FullName;
        var listed = (await client.Places()).Servers.Find(p => p.Name == name);
        Check("the server says how its paths look", listed is { PathStyle: "windows" }, $"{listed?.PathStyle} {listed?.InitialRoot} {listed?.BrowseRoot}");
        var style = new PathStyle(listed?.PathStyle == "windows");
        await client.MakeFolder(name, place, "a & b");
        var folder = style.Child(place, "a & b");
        var bytes = Enumerable.Range(0, 3_000_000).Select(i => (byte)(i * 31)).ToArray();
        var source = Path.Combine(place, "from.bin");
        await File.WriteAllBytesAsync(source, bytes);
        await model.Transfer(await client.Copy("", source, name, style.Child(folder, "copy 1.bin"), isFolder: false));
        Check("a file arrives whole", File.Exists(Path.Combine(folder, "copy 1.bin")) && (await File.ReadAllBytesAsync(Path.Combine(folder, "copy 1.bin"))).AsSpan().SequenceEqual(bytes));
        await client.Rename(name, style.Child(folder, "copy 1.bin"), "copy 2.bin");
        var entries = (await client.Folder(name, folder)).Entries;
        Check("the folder lists it", entries is [{ Name: "copy 2.bin", Size: 3_000_000 }], string.Join(' ', entries.Select(e => e.Name)));
        await client.Delete(name, folder, isFolder: true);
        Check("a deleted folder is gone", !Directory.Exists(folder));
        try { await client.Delete(name, style.Child(place, "nothing"), isFolder: false); Check("a mistake is reported", false); }
        catch (FleetError error) { Check("a mistake is reported", error is { Message.Length: > 0, Code: not "internal" }, $"{error.Code} {error.Message}"); }
        Directory.Delete(place, recursive: true);
    }
}

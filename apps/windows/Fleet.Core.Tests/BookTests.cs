// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text.Json;
using System.Text.Json.Nodes;
using Fleet.Core.Books;

namespace Fleet.Core.Tests;

using Problem = Fleet.Core.Books.Problem;

/// <summary>Fleet's own playbooks: what the app understands of them, and how they are changed.</summary>
public sealed class BookTests
{
    private static readonly JsonObject Demo = Read();
    private static readonly StepCatalog Catalog = Demo["catalog"].Deserialize(Json.Default.StepCatalog)!;

    private static JsonObject Read()
    {
        using var file = typeof(BookTests).Assembly.GetManifestResourceStream("playbooks.json")!;
        return JsonNode.Parse(file)!.AsObject();
    }

    private static Book Shop() => Demo["books"]![0].Deserialize(Json.Default.Book)!;
    private static BookEditor Edit(Book? book = null) => new(book ?? Shop(), Catalog);
    private static BookEditor Empty() => Edit(new Book { Path = "/b/new.yaml", Digest = "1", Title = "New", Own = true });
    private static StepField Field(string kind, string id) => Catalog.Kind(kind)!.Fields.Find(f => f.Id == id)!;
    private static StepField Option(string id) => Catalog.Options.Find(o => o.Id == id)!;
    private static JsonNode Say(string text) => JsonValue.Create(text);

    [Fact]
    public void AQuestionWithoutAUsualAnswerHasToBeAnswered()
    {
        var input = new BookInput { Name = "version", Required = true };
        input.Usually("4.12");
        Assert.False(input.Required);
        input.Usually("");
        Assert.True(input.Required);
        input.From("deploy-token");
        Assert.False(input.Copy().Required);
        input.From("");
        Assert.True(input.Copy().Required);
    }

    [Fact]
    public void TheDemoIsWhatTheDaemonWouldSay()
    {
        Assert.Equal(8, Catalog.Steps.Count);
        Assert.All(Catalog.Steps, s => Assert.True(s.Title.Length > 0 && s.About.Length > 0 && (s.Fields.Count > 0 || s.Kind == "updates")));
        var book = Shop();
        Assert.Equal(("Release the shop", "rollback", 3, 6), (book.Title, book.OnFail, book.Inputs.Count, book.Steps.Count));
        foreach (var run in Demo["runs"]!.AsArray().Select(r => r.Deserialize(Json.Default.PlaybookRun)!)) Assert.All(run.Tasks, t => Assert.True(t.Results.Count > 0 || run.Id == "failed"));
    }

    [Fact]
    public void ReadingAndSavingChangesNothing()
    {
        foreach (var node in Demo["books"]!.AsArray())
        {
            var book = node.Deserialize(Json.Default.Book)!;
            var editor = Edit(book);
            Assert.False(editor.IsChanged);
            Assert.Empty(editor.Problems());
            var saved = JsonSerializer.SerializeToNode(new BookSave { Path = book.Path, Digest = book.Digest, Playbook = editor.Content() }, Json.Default.BookSave)!;
            Assert.Equal(book.Steps.Count, saved["playbook"]!["steps"]!.AsArray().Count);
            Assert.True(JsonNode.DeepEquals(node!["steps"]![0]!["fields"], saved["playbook"]!["steps"]![0]!["fields"]));
            Assert.Null(saved["playbook"]!["steps"]![0]!["summary"]);
        }
    }

    /// <summary>An app must not damage what a newer Fleet has written.</summary>
    [Fact]
    public void WhatTheAppDoesNotKnowStays()
    {
        var book = JsonSerializer.Deserialize("""{"path":"p","digest":"1","title":"T","steps":[{"name":"A","kind":"cloud","fields":{"region":"eu","deep":{"x":[1,2]}},"options":{"new":true}}]}""", Json.Default.Book)!;
        var editor = Edit(book);
        editor.Title = "Other";
        Assert.True(editor.IsChanged);
        Assert.Empty(editor.Problems());
        var step = editor.Content().Steps[0];
        Assert.Equal("""{"region":"eu","deep":{"x":[1,2]}}""", step.Fields.ToJsonString());
        Assert.Equal("""{"new":true}""", step.Options.ToJsonString());
    }

    /// <summary>"Install nginx, put this file there, reload it, check that it answers", without having seen a file like that.</summary>
    [Fact]
    public void AWebServerInAMinute()
    {
        var editor = Empty();
        // An empty one can be saved, only not run.
        Assert.Empty(editor.Problems());
        var install = editor.Add("package");
        Assert.Equal("Install software", install.Name);
        editor.Set(install, Field("package", "name"), new[] { "nginx" }.ToJson());
        Assert.Equal(("Install nginx", "Installs nginx"), (install.Name, editor.Summary(install)));

        var file = editor.Add("file");
        Assert.Equal(["to", "from"], editor.Problems().Where(p => p.Step == 1).Select(p => p.Field));
        editor.Set(file, Field("file", "to"), Say("/etc/nginx/conf.d/shop.conf"));
        editor.Pick(file, editor.Form(file).Single(p => p.Group is not null), Field("file", "text"));
        editor.Set(file, Field("file", "text"), Say("server {}"));
        Assert.Equal("Put shop.conf in place", file.Name);

        var reload = editor.Add("service");
        Assert.Equal("running", reload.Fields.Text("state"));
        editor.Set(reload, Field("service", "name"), Say("nginx"));
        editor.Set(reload, Field("service", "state"), Say("reloaded"));
        editor.Set(reload, Option("if_changed"), new[] { file.Name }.ToJson(), isOption: true);
        var answers = editor.Add("wait");
        editor.Set(answers, Field("wait", "url"), Say("http://{{server_address}}/"));
        Assert.Empty(editor.Problems());
        Assert.Equal("Until the server answers", editor.Summary(answers));
        Assert.Equal("""[{"name":"Install nginx","kind":"package","fields":{"name":["nginx"]},"options":{}},{"name":"Put shop.conf in place","kind":"file","fields":{"to":"/etc/nginx/conf.d/shop.conf","text":"server {}"},"options":{}},{"name":"Reload nginx","kind":"service","fields":{"state":"reloaded","name":"nginx"},"options":{"if_changed":["Put shop.conf in place"]}},{"name":"Wait until it answers","kind":"wait","fields":{"url":"http://{{server_address}}/"},"options":{}}]""",
            JsonSerializer.SerializeToNode(editor.Content(), Json.Default.BookContent)!["steps"]!.ToJsonString(new JsonSerializerOptions { Encoder = System.Text.Encodings.Web.JavaScriptEncoder.UnsafeRelaxedJsonEscaping }));
    }

    [Fact]
    public void AStepThatIsRenamedIsFollowed()
    {
        var editor = Edit();
        var file = editor.Steps[1];
        editor.Rename(file, "The settings of the shop");
        Assert.Equal(["The settings of the shop"], editor.Steps[2].Options.List("if_changed"));
        Assert.Empty(editor.Problems());
        editor.Rename(file, "");
        Assert.Equal("Put shop.conf in place", file.Name);
        Assert.Equal(["Put shop.conf in place"], editor.Steps[2].Options.List("if_changed"));
    }

    [Fact]
    public void AFilledInPlaceIsNoName()
    {
        var editor = Empty();
        var file = editor.Add("file");
        editor.Set(file, Field("file", "to"), Say("/srv/{{server}}.txt"));
        Assert.Equal("Put a file in place", file.Name);
        editor.Set(file, Field("file", "to"), Say("/srv/{{server}}/shop.conf"));
        Assert.Equal("Put shop.conf in place", file.Name);
        var install = editor.Add("package");
        editor.Set(install, Field("package", "name"), new[] { "{{program}}" }.ToJson());
        Assert.Equal("Install software", install.Name);
    }

    /// <summary>What dragging and Alt with an arrow key do, down to what is sent to be saved.</summary>
    [Fact]
    public void TheOrderThatIsShownIsTheOrderThatIsSaved()
    {
        static List<string> Saved(BookEditor of) => [.. JsonSerializer.SerializeToNode(of.Content(), Json.Default.BookContent)!["steps"]!.AsArray().Select(s => (string)s!["name"]!)];
        var editor = Edit();
        var names = Saved(editor);
        Assert.True(names.Count >= 4);
        // Dragged: the last one to the top, and one from the middle to the end.
        List<StepDraft> shown = [.. editor.Steps];
        shown.Insert(0, shown[^1]);
        shown.RemoveAt(shown.Count - 1);
        shown.Add(shown[2]);
        shown.RemoveAt(2);
        editor.Arrange(shown);
        Assert.Equal(shown, editor.Steps);
        List<string> wanted = [.. shown.Select(s => s.Name)];
        Assert.Equal(wanted, Saved(editor));
        Assert.NotEqual(names, wanted);
        Assert.True(editor.IsChanged);
        // Alt+Down and Alt+Up: one place, and not beyond the ends.
        var first = editor.Steps[0];
        Assert.True(editor.Move(first, 1));
        Assert.Equal(first.Name, Saved(editor)[1]);
        Assert.True(editor.Move(first, 0));
        Assert.False(editor.Move(first, -1));
        Assert.Equal(wanted, Saved(editor));
    }

    [Fact]
    public void AStepCannotWaitForWhatComesLaterOrIsGone()
    {
        var editor = Edit();
        var load = editor.Steps[2];
        Assert.True(editor.Move(load, 0));
        Assert.False(editor.Move(load, -3));
        Assert.Contains(editor.Problems(), p => p is { Step: 0, Field: "if_changed" } && p.Text.Contains("later"));
        Assert.True(editor.Move(load, 2));
        Assert.Empty(editor.Problems());
        Assert.False(editor.IsChanged);

        var file = editor.Steps[1];
        editor.Remove(file);
        Assert.Contains(editor.Problems(), p => p is { Step: 1, Field: "if_changed" } && p.Text.Contains("any more"));
        Assert.Same(file, editor.Removed);
        Assert.Same(file, editor.Restore());
        Assert.False(editor.IsChanged);
        Assert.Null(editor.Restore());
    }

    /// <summary>Of a file's content and a file of this computer only one is asked for, and nothing typed is lost by looking at the other.</summary>
    [Fact]
    public void FieldsThatExcludeEachOther()
    {
        var editor = Empty();
        var step = editor.Add("file");
        var source = editor.Form(step).Single(p => p.Group is not null);
        Assert.Equal(["from", "text"], source.Fields.Select(f => f.Id));
        editor.Set(step, Field("file", "text"), Say("hello"));
        editor.Pick(step, source, Field("file", "from"));
        Assert.Equal("from", editor.Picked(step, source).Id);
        Assert.Null(step.Fields["text"]);
        editor.Pick(step, source, Field("file", "text"));
        Assert.Equal("hello", step.Fields.Text("text"));

        // The answer that is expected belongs to a web address.
        var wait = editor.Add("wait");
        Assert.DoesNotContain(editor.Form(wait), p => p.Fields[0].Id == "status");
        editor.Set(wait, Field("wait", "url"), Say("http://a/"));
        editor.Set(wait, Field("wait", "status"), JsonValue.Create(204));
        Assert.Contains(editor.Form(wait), p => p.Fields[0].Id == "status");
        editor.Pick(wait, editor.Form(wait).Single(p => p.Group is not null), Field("wait", "port"));
        Assert.Null(wait.Fields["status"]);
    }

    /// <summary>A daemon that does not say which fields exclude each other has the same rules.</summary>
    [Fact]
    public void AnOlderCatalogWorksToo()
    {
        var old = JsonSerializer.Deserialize("""{"steps":[{"kind":"wait","title":"Wait","fields":[{"id":"port","kind":"number"},{"id":"url","kind":"text"},{"id":"status","kind":"number"},{"id":"command","kind":"command"}]}],"options":[]}""", Json.Default.StepCatalog)!;
        var editor = new BookEditor(new Book { Title = "T" }, old);
        Assert.Equal(["port", "url", "command"], editor.Form(editor.Add("wait")).Single().Fields.Select(f => f.Id));
    }

    [Theory]
    [InlineData("service", "name", "", "This is needed")]
    [InlineData("file", "to", "nginx.conf", "The whole path, such as /etc/nginx/nginx.conf")]
    [InlineData("file", "to", @"C:\inetpub\a.txt", null)]
    [InlineData("file", "to", "/srv/{{version}}/a", "There is no question called “version”")]
    [InlineData("wait", "port", "70000", "A number from 1 to 65535")]
    [InlineData("wait", "for", "soon", "A time such as 5 minutes")]
    [InlineData("wait", "for", "1h30m", null)]
    [InlineData("package", "state", "gone", "Choose one of these")]
    [InlineData("ask", "question", "Is {{server}} fine?", null)]
    public void WhatIsWrongIsSaidAtItsField(string kind, string field, string value, string? words)
    {
        var editor = Empty();
        editor.Set(editor.Add(kind), Field(kind, field), Say(value));
        Assert.Equal(words, editor.Problems().FirstOrDefault(p => p.Step == 0 && p.Field == field)?.Text);
    }

    /// <summary>Commands are left exactly as they are, so braces in them are nobody's business.</summary>
    [Fact]
    public void BracesInCommandsAreLeftAlone()
    {
        var editor = Empty();
        editor.Set(editor.Add("command"), Field("command", "apply"), Say("docker ps --format '{{names}}'"));
        Assert.Empty(editor.Problems());
    }

    [Theory]
    [InlineData("", "Give it a short name, such as version")]
    [InlineData("4th", "Only letters, digits and _, and no digit at the beginning")]
    [InlineData("LD_PRELOAD", "“LD_PRELOAD” has a meaning of its own on every system. Take another name.")]
    [InlineData("channel", "There is another one with this name")]
    [InlineData("branch", null)]
    public void NamesOfQuestions(string name, string? words)
    {
        var editor = Edit();
        editor.Inputs.Add(new BookInput { Name = name });
        Assert.Equal(words, editor.Problems().FirstOrDefault(p => p.Field == "inputs.3.name")?.Text);
    }

    [Fact]
    public void TheDaemonHasTheLastWordUntilThatPlaceIsChanged()
    {
        var editor = Edit();
        editor.Refuse(new FleetError(400, "bad-playbook", "This path is not allowed") { Step = 1, Field = "to" });
        Assert.Equal(new Problem(1, "to", "This path is not allowed"), Assert.Single(editor.Problems()));
        editor.Set(editor.Steps[0], Field("package", "state"), Say("latest"));
        Assert.Single(editor.Problems());
        editor.Set(editor.Steps[1], Field("file", "to"), Say("/etc/other.conf"));
        Assert.Empty(editor.Problems());

        editor.Refuse(new FleetError(400, "bad-playbook", "No") { Field = "rollout.pause" });
        editor.Forgive("title");
        Assert.Single(editor.Problems());
        editor.Forgive("rollout.pause");
        Assert.Empty(editor.Problems());
    }

    /// <summary>Somebody goes on typing while it is saved: that is not saved yet, and has to stay.</summary>
    [Fact]
    public void WhatIsTypedWhileSavingStays()
    {
        var editor = Edit();
        editor.Title = "Release it";
        var sent = editor.Content();
        editor.Title = "Release it now";
        editor.Saved(Shop(), sent);
        Assert.True(editor.IsChanged);
        editor.Title = "Release it";
        Assert.False(editor.IsChanged);
    }

    [Fact]
    public void WhatCanBeUndone()
    {
        var editor = Edit();
        Assert.Equal([true, true, true, true, false, false], editor.Steps.Select(s => editor.Undo(s) is not null));
        editor.Set(editor.Steps[3], Field("command", "rollback"), null);
        Assert.Null(editor.Undo(editor.Steps[3]));
        editor.Set(editor.Steps[0], Field("package", "state"), Say("removed"));
        Assert.Null(editor.Undo(editor.Steps[0]));
    }

    [Theory]
    [InlineData("""{}""", "One server after the other")]
    [InlineData("""{"first":1}""", "One first, then the others one after the other")]
    [InlineData("""{"first":1,"at_once":"25%","stop_after":1,"pause":"30s"}""", "One first, then 25% at once. 30 seconds between groups. Stops when one server fails")]
    [InlineData("""{"at_once":3,"stop_after":2}""", "3 at once. Stops when 2 servers have failed")]
    [InlineData("""{"at_once":"100%"}""", "All at once")]
    [InlineData("""{"first":0,"at_once":"","stop_after":0,"pause":""}""", "One server after the other")]
    public void TheOrderInWords(string json, string words) => Assert.Equal(words, BookWords.Order(JsonSerializer.Deserialize(json, Json.Default.Rollout)));

    [Theory]
    [InlineData("""{}""", RolloutWay.Each)]
    [InlineData("""{"at_once":1}""", RolloutWay.Each)]
    [InlineData("""{"first":1,"at_once":"100%","stop_after":1}""", RolloutWay.FirstThenAll)]
    [InlineData("""{"first":1,"at_once":"25%"}""", RolloutWay.FirstThenQuarter)]
    [InlineData("""{"at_once":"100%"}""", RolloutWay.All)]
    [InlineData("""{"first":1}""", RolloutWay.Own)]
    [InlineData("""{"at_once":"100%","pause":"30s"}""", RolloutWay.Own)]
    [InlineData("""{"at_once":3,"stop_after":2}""", RolloutWay.Own)]
    public void AnOrderIsOneOfTheUsualWaysOrOnesOwn(string json, RolloutWay way)
    {
        var order = JsonSerializer.Deserialize(json, Json.Default.Rollout)!;
        Assert.Equal(way, order.Way());
        order.Go(RolloutWay.Own);
        Assert.Equal(way, order.Way());
        foreach (var other in RolloutWays.Known.Select(k => k.Way).Where(w => w != RolloutWay.Own))
        {
            order.Go(other);
            Assert.Equal(other, order.Way());
        }
    }

    [Theory]
    [InlineData("5m", "5 minutes")]
    [InlineData("1h30m", "90 minutes")]
    [InlineData("120s", "2 minutes")]
    [InlineData("1h", "1 hour")]
    [InlineData("soon", "soon")]
    public void TimesInWords(string text, string words) => Assert.Equal(words, Spans.Words(text));

    [Fact]
    public void WhatIsAskedBeforeARun()
    {
        var book = Shop();
        var values = RunForm.Start(book, new Dictionary<string, string> { ["version"] = "4.13", ["channel"] = "gone" });
        Assert.Equal([("version", "4.13"), ("channel", "stable")], values.Select(v => (v.Key, v.Value)));
        Assert.Null(RunForm.Missing(book, values));
        values["version"] = " ";
        Assert.Equal("Version", RunForm.Missing(book, values)?.Heading);
        // The secret is never sent, and one that was emptied does not come back unseen.
        values["version"] = "";
        Assert.Equal("""{"playbook":"p","servers":["a"],"check":true,"inputs":{"version":"","channel":"stable"},"confirm":false,"require_approval":false}""",
            JsonSerializer.Serialize(new BookRunRequest { Playbook = "p", Servers = ["a"], Check = true, Inputs = RunForm.Answers(book, values) }, Json.Default.BookRunRequest));
    }

    [Fact]
    public void ARunThatAsksIsNotOver()
    {
        var run = Demo["runs"]![0].Deserialize(Json.Default.PlaybookRun)!;
        Assert.True(run is { IsAsking: true, IsOver: false });
        Assert.Equal("Waits for your answer", Wording.Run(run, DateTimeOffset.Now));
        var insight = run.ToInsight();
        Assert.Equal(("“Release the shop” waits for your answer", "Is the shop fine on the first server?", "ask"), (insight.Title, insight.Detail, insight.Steps[0].Run));
        // "running" is replaced by what came of it.
        run = run.Apply(JsonSerializer.Deserialize("""{"seq":21,"result":{"task":7,"server":"web-01","status":"ok","message":"You said yes"}}""", Json.Default.RunEvent)!);
        Assert.Equal("ok", Assert.Single(run.Tasks.Last().Results).Status);
        run = run.Apply(new Ansible.RunEvent { Seq = 22, Run = new Ansible.Run { Id = run.Id, State = "running" } });
        Assert.True(run is { IsAsking: false, IsOver: false } && run.Tasks.Count() == 6);
    }

    [Fact]
    public void WhereADaemonFoundAMistakeIsRead()
    {
        var error = JsonSerializer.Deserialize("""{"error":{"code":"bad-playbook","message":"no","step":2,"field":"to"}}""", Json.Default.ErrorAnswer)!.Error!;
        Assert.Equal((2, "to"), (error.Step!.Value, error.Field));
    }

    /// <summary>Whoever approves a run sees its text as it is, with what would hide something written out.</summary>
    [Fact]
    public void WhatWasRequestedIsShown()
    {
        var run = JsonSerializer.Deserialize("""
            {"id":"r","state":"waiting","requested":{"folder":"/c","playbook":"a:\tb\r\n- c\u202ed\u0007\n","unusual_characters":true,"files":[{"path":"project/l","bytes":0,"link":"roles"}],"more":3,"changed":true}}
            """, Json.Default.PlaybookRun)!;
        Assert.Equal("a:    b\n- c\\u{202E}d\\u{0007}", run.Requested!.Shown);
        Assert.True(run.Requested is { Changed: true, More: 3, Files: [{ Link: "roles" }] });
        Assert.Null(JsonSerializer.Deserialize("""{"id":"r","state":"waiting"}""", Json.Default.PlaybookRun)!.Requested);
    }
}

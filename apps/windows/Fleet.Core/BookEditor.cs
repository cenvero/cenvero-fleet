// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Globalization;
using System.Text.Json;
using System.Text.Json.Nodes;
using System.Text.RegularExpressions;

namespace Fleet.Core.Books;

/// <summary>
/// Something that keeps a playbook from being saved or run. Step is the place of the
/// step from 0, or null; Field is one of its fields or options, or of the playbook
/// itself as the daemon calls them: title, hosts, rollout.first, inputs.0.label.
/// </summary>
public sealed record Problem(int? Step, string Field, string Text);

/// <summary>A step while it is edited. Number stays the same wherever it is moved.</summary>
public sealed class StepDraft
{
    public required int Number { get; init; }
    public required string Kind { get; init; }
    public string Name { get; internal set; } = "";
    /// <summary>Somebody has given it this name, so it no longer follows what the step does.</summary>
    public bool IsNamed { get; internal set; }
    public JsonObject Fields { get; internal init; } = [];
    public JsonObject Options { get; internal init; } = [];
    /// <summary>The daemon's words for it, as long as they are still true.</summary>
    internal string? Told { get; set; }
    /// <summary>Of fields that exclude each other: which one is shown, by their common word.</summary>
    internal Dictionary<string, string> Picked { get; } = [];
    /// <summary>What was in the others, should somebody come back to them.</summary>
    internal JsonObject Aside { get; } = [];
}

/// <summary>A question to the user for one or more fields: Group is not null when one of several has to be picked.</summary>
public sealed record FormPart(IReadOnlyList<StepField> Fields, string? Group);

/// <summary>
/// A playbook while it is changed. It keeps what it does not understand, so that a
/// playbook of a newer Fleet is never damaged by an older app.
/// </summary>
public sealed partial class BookEditor
{
    private readonly StepCatalog catalog;
    private readonly List<StepDraft> steps = [];
    private JsonNode saved;
    private int numbers;
    private (StepDraft Step, int At)? removed;
    private Problem? refused;

    public BookEditor(Book book, StepCatalog catalog)
    {
        (this.catalog, Book) = (catalog, book);
        (Title, About, Hosts, OnFail) = (book.Title, book.About, book.Hosts, book.OnFail.Length > 0 ? book.OnFail : "stop");
        Inputs = [.. book.Inputs.Select(i => i.Copy())];
        Rollout = book.Rollout?.Copy() ?? new();
        foreach (var step in book.Steps)
            steps.Add(new StepDraft { Number = ++numbers, Kind = step.Kind, Name = step.Name, IsNamed = step.Name != Suggested(step.Kind, step.Fields), Fields = (JsonObject)step.Fields.DeepClone(), Options = (JsonObject)step.Options.DeepClone(), Told = step.Summary });
        saved = Snapshot();
    }

    /// <summary>What it was when it was last read or saved.</summary>
    public Book Book { get; private set; }
    public string Title { get; set; }
    public string About { get; set; }
    public string Hosts { get; set; }
    public string OnFail { get; set; }
    public List<BookInput> Inputs { get; }
    public Rollout Rollout { get; }
    public IReadOnlyList<StepDraft> Steps => steps;

    /// <summary>Whether there is something to lose.</summary>
    public bool IsChanged => !JsonNode.DeepEquals(saved, Snapshot());
    private JsonNode Snapshot() => JsonSerializer.SerializeToNode(Content(), Json.Default.BookContent)!;

    /// <summary>What is saved: only what somebody has filled in.</summary>
    public BookContent Content() => new()
    {
        Title = Title.Trim(), About = About.Trim(), Hosts = Hosts.Trim(), OnFail = OnFail,
        Inputs = [.. Inputs.Select(i => i.Copy())], Rollout = Rollout.IsEmpty ? null : Rollout.Copy(),
        Steps = [.. steps.Select(s => new BookStep { Name = s.Name.Trim(), Kind = s.Kind, Fields = Filled(s.Fields), Options = Filled(s.Options) })],
    };

    private static JsonObject Filled(JsonObject values)
    {
        JsonObject filled = [];
        foreach (var (id, value) in values) if (!value.IsEmpty()) filled[id] = value!.DeepClone();
        return filled;
    }

    /// <summary>It was saved, and this is what the file is now. What was typed meanwhile stays.</summary>
    public void Saved(Book book, BookContent sent)
    {
        (Book, saved, refused) = (book, JsonSerializer.SerializeToNode(sent, Json.Default.BookContent)!, null);
        if (IsChanged || book.Steps.Count != steps.Count) return;
        for (var i = 0; i < steps.Count; i++) steps[i].Told = book.Steps[i].Summary;
    }

    /// <summary>Somebody else has changed the file; what is here is to replace that.</summary>
    public void Rebase(Book newer) => (Book, saved) = (newer, JsonSerializer.SerializeToNode(newer.Content(), Json.Default.BookContent)!);

    // Steps

    /// <summary>A new step, at the end or at a place.</summary>
    public StepDraft Add(string kind, int? at = null)
    {
        var step = new StepDraft { Number = ++numbers, Kind = kind };
        steps.Insert(Math.Clamp(at ?? steps.Count, 0, steps.Count), step);
        // Where nothing is usual, the first is what is most often meant: a service that runs.
        if (kind == "service" && catalog.Kind(kind)?.Fields.Find(f => f is { Id: "state", Default: null, Choices.Count: > 0 }) is { } state) step.Fields["state"] = state.Choices[0].Id;
        step.Name = Free(BookWords.Name(catalog.Kind(kind), kind, step.Fields), step);
        return step;
    }

    /// <summary>The same step once more, right below.</summary>
    public StepDraft Repeat(StepDraft step)
    {
        var copy = new StepDraft { Number = ++numbers, Kind = step.Kind, IsNamed = step.IsNamed, Fields = (JsonObject)step.Fields.DeepClone(), Options = (JsonObject)step.Options.DeepClone(), Told = step.Told };
        steps.Insert(steps.IndexOf(step) + 1, copy);
        copy.Name = Free(step.Name, copy);
        return copy;
    }

    public void Remove(StepDraft step)
    {
        var at = steps.IndexOf(step);
        if (at < 0) return;
        steps.RemoveAt(at);
        (removed, refused) = ((step, at), null);
    }

    /// <summary>The step that was removed last, which can come back.</summary>
    public StepDraft? Removed => removed?.Step;

    public StepDraft? Restore()
    {
        if (removed is not var (step, at)) return null;
        steps.Insert(Math.Min(at, steps.Count), step);
        removed = null;
        return step;
    }

    /// <summary>To another place; false when it is there already.</summary>
    public bool Move(StepDraft step, int to)
    {
        var at = steps.IndexOf(step);
        to = Math.Clamp(to, 0, steps.Count - 1);
        if (at < 0 || at == to) return false;
        steps.RemoveAt(at);
        steps.Insert(to, step);
        refused = null;
        return true;
    }

    /// <summary>All steps in another order, as after dragging one.</summary>
    public void Arrange(IReadOnlyList<StepDraft> order)
    {
        for (var i = 0; i < order.Count; i++) Move(order[i], i);
    }

    /// <summary>Gives a step a name of its own, or the usual one again when it is empty. Steps that wait for this one follow.</summary>
    public void Rename(StepDraft step, string name)
    {
        step.IsNamed = name.Trim().Length > 0;
        Call(step, step.IsNamed ? name : Free(Suggested(step.Kind, step.Fields), step));
        Forgive(step, "name");
    }

    private void Call(StepDraft step, string name)
    {
        var before = step.Name;
        if (before == name) return;
        var shared = steps.Exists(s => s != step && s.Name == before);
        step.Name = name;
        if (shared) return; // it cannot be told which of them was meant
        foreach (var other in steps)
            foreach (var option in catalog.Options.Where(o => o.Kind == "steps"))
                if (other.Options.List(option.Id) is var names && names.Contains(before)) other.Options[option.Id] = names.Select(n => n == before ? name : n).ToJson();
    }

    private string Suggested(string kind, JsonObject fields) => BookWords.Name(catalog.Kind(kind), kind, fields);

    private string Free(string name, StepDraft step)
    {
        var free = name;
        for (var i = 2; steps.Exists(s => s != step && s.Name == free); i++) free = $"{name} {i.ToString(CultureInfo.InvariantCulture)}";
        return free;
    }

    // Fields

    /// <summary>What a field has, or what it is without being filled in.</summary>
    public static JsonNode? Value(StepDraft step, StepField field, bool isOption = false) => (isOption ? step.Options : step.Fields)[field.Id] ?? field.Default;

    public void Set(StepDraft step, StepField field, JsonNode? value, bool isOption = false)
    {
        var values = isOption ? step.Options : step.Fields;
        // An untouched field stays out of the file.
        if (value.IsEmpty()) values.Remove(field.Id); else values[field.Id] = value;
        Forgive(step, field.Id);
        if (isOption) return;
        step.Told = null;
        if (!step.IsNamed) Call(step, Free(Suggested(step.Kind, step.Fields), step));
    }

    /// <summary>The questions a step's form asks. Of fields that exclude each other only the picked one is there.</summary>
    public IReadOnlyList<FormPart> Form(StepDraft step)
    {
        List<FormPart> parts = [];
        HashSet<string> groups = [];
        foreach (var field in catalog.Kind(step.Kind)?.Fields ?? [])
        {
            if (Group(step.Kind, field) is { } group) { if (groups.Add(group)) parts.Add(new(In(step.Kind, group), group)); }
            else if (Needs(step.Kind, field) is not { } other || !step.Fields[other].IsEmpty()) parts.Add(new([field], null));
        }
        return parts;
    }

    /// <summary>Which of the fields that exclude each other is used.</summary>
    public StepField Picked(StepDraft step, FormPart part) =>
        part.Fields.FirstOrDefault(f => !step.Fields[f.Id].IsEmpty())
        ?? (part.Group is { } group && step.Picked.TryGetValue(group, out var id) ? part.Fields.FirstOrDefault(f => f.Id == id) : null) ?? part.Fields[0];

    /// <summary>Uses another one of them. What was in the one before comes back with it.</summary>
    public void Pick(StepDraft step, FormPart part, StepField field)
    {
        if (part.Group is not { } group) return;
        foreach (var other in part.Fields.Where(f => f.Id != field.Id && step.Fields[f.Id] is not null))
        {
            step.Aside[other.Id] = step.Fields[other.Id]!.DeepClone();
            step.Fields.Remove(other.Id);
            foreach (var dependent in catalog.Kind(step.Kind)?.Fields.Where(f => Needs(step.Kind, f) == other.Id) ?? []) step.Fields.Remove(dependent.Id);
        }
        step.Picked[group] = field.Id;
        Set(step, field, step.Fields[field.Id]?.DeepClone() ?? step.Aside[field.Id]?.DeepClone());
    }

    private List<StepField> In(string kind, string group) => [.. (catalog.Kind(kind)?.Fields ?? []).Where(f => Group(kind, f) == group)];

    // A daemon from before one_of and needs has the same rules, but does not say so.
    private static string? Group(string kind, StepField field) => field.OneOf ?? (kind, field.Id) switch { ("file", "from" or "text") => "source", ("wait", "port" or "url" or "command") => "target", _ => null };
    private static string? Needs(string kind, StepField field) => field.Needs ?? ((kind, field.Id) == ("wait", "status") ? "url" : null);

    /// <summary>How many of the options are in use.</summary>
    public int OptionsUsed(StepDraft step) => step.Options.Count(o => !o.Value.IsEmpty() && o.Value.Text() != "false");
    /// <summary>The steps this one can wait for.</summary>
    public IReadOnlyList<string> Earlier(StepDraft step) => [.. steps.TakeWhile(s => s != step).Select(s => s.Name)];

    public string Summary(StepDraft step) => step.Told ?? BookWords.Summary(catalog.Kind(step.Kind), step.Kind, step.Fields);
    /// <summary>What Fleet does to undo it; null when it cannot.</summary>
    public string? Undo(StepDraft step) => step.Kind == "command" ? step.Fields.Text("rollback").Trim().Length > 0 ? "Fleet runs the command that you have given for it." : null
        : step.Kind == "package" && step.Fields.Text("state") == "removed" || catalog.Kind(step.Kind)?.Undo is not { Length: > 0 } undo ? null : undo;

    // What is wrong

    /// <summary>The daemon did not take it and says where. It stays until that place is changed.</summary>
    public void Refuse(FleetError error) => refused = new(error.Step is { } step && step >= 0 && step < steps.Count ? step : null, error.Field ?? "", error.Message);

    private void Forgive(StepDraft step, string field)
    {
        if (refused is { Step: { } at } && at < steps.Count && steps[at] == step && (refused.Field == field || refused.Field.Length == 0)) refused = null;
    }

    /// <summary>For the parts that are not steps, such as "title" or "rollout.pause".</summary>
    public void Forgive(string field) { if (refused is { Step: null } && (refused.Field.Length == 0 || refused.Field == field || refused.Field.StartsWith(field + ".", StringComparison.Ordinal))) refused = null; }

    /// <summary>Everything that has to be put right, the first one first.</summary>
    public IReadOnlyList<Problem> Problems()
    {
        List<Problem> found = [];
        if (Title.Trim().Length == 0) found.Add(new(null, "title", "Give it a name"));
        FindInRollout(found);
        FindInInputs(found);
        for (var i = 0; i < steps.Count; i++) FindInStep(found, i);
        if (refused is not null && !found.Exists(p => p.Step == refused.Step && p.Field == refused.Field)) found.Insert(0, refused);
        return found;
    }

    private void FindInRollout(List<Problem> found)
    {
        if (Rollout.First is < 1) found.Add(new(null, "rollout.first", "At least one server"));
        if (Rollout.StopAfter is < 1) found.Add(new(null, "rollout.stop_after", "At least one server"));
        if (Rollout.AtOnce is { } value && (!ShareOrNumber.IsMatch(value.Text().Trim()) || BookWords.AtOnce(value) is (> 100, true))) found.Add(new(null, "rollout.at_once", "A number of servers, or a share from 1% to 100%"));
        if (Rollout.Pause is { Length: > 0 } pause && Spans.Read(pause) is null) found.Add(new(null, "rollout.pause", "A time such as 30 seconds"));
    }

    private void FindInInputs(List<Problem> found)
    {
        for (var i = 0; i < Inputs.Count; i++)
        {
            var input = Inputs[i];
            void Say(string field, string text) => found.Add(new(null, $"inputs.{i}.{field}", text));
            if (input.Name.Length == 0) Say("name", "Give it a short name, such as version");
            else if (!InputName.IsMatch(input.Name)) Say("name", "Only letters, digits and _, and no digit at the beginning");
            else if (IsReserved(input.Name)) Say("name", $"“{input.Name}” has a meaning of its own on every system. Take another name.");
            else if (Inputs.Take(i).Any(other => other.Name == input.Name)) Say("name", "There is another one with this name");
            if (input.Choices.Count > 0 && input.Default.Length > 0 && !input.Choices.Contains(input.Default)) Say("default", "This is not one of the choices");
        }
    }

    private void FindInStep(List<Problem> found, int at)
    {
        var step = steps[at];
        void Say(string field, string text) => found.Add(new(at, field, text));
        if (step.Name.Trim().Length == 0) Say("name", "Give the step a name");
        if (catalog.Kind(step.Kind) is null) return; // of a newer Fleet: it judges it itself
        foreach (var part in Form(step))
        {
            var field = part.Group is null ? part.Fields[0] : Picked(step, part);
            var needed = part.Group is not null || !field.Optional && field.Default.IsEmpty();
            Judge(field, step.Fields[field.Id], needed, Say);
            // Commands are left as they are, and the content of a file is unless it asks for values.
            if (field.Kind != "command" && ((step.Kind, field.Id) != ("file", "text") || step.Fields["values"].Flag())) FindUnknown(field, step.Fields[field.Id], Say);
        }
        foreach (var option in catalog.Options)
        {
            var value = step.Options[option.Id];
            Judge(option, value, needed: false, Say);
            if (option.Kind != "steps") continue;
            foreach (var name in value.List())
                if (!Earlier(step).Contains(name)) Say(option.Id, steps.Exists(s => s.Name == name) ? $"“{name}” comes later. Move it up, or choose another step." : $"There is no step “{name}” any more");
                else if (steps.Take(at).Count(s => s.Name == name) > 1) Say(option.Id, $"Two steps are called “{name}”. Give one another name.");
        }
    }

    private static void Judge(StepField field, JsonNode? value, bool needed, Action<string, string> say)
    {
        if (value.IsEmpty()) { if (needed) say(field.Id, "This is needed"); return; }
        var text = value.Text().Trim();
        if (text.Contains("{{", StringComparison.Ordinal)) return; // known only when it runs
        switch (field.Kind)
        {
            case "duration" when Spans.Read(text) is null: say(field.Id, "A time such as 5 minutes"); break;
            case "number" when !long.TryParse(text, NumberStyles.None, CultureInfo.InvariantCulture, out var number) || (field.Id == "port" && number is < 1 or > 65535):
                say(field.Id, field.Id == "port" ? "A number from 1 to 65535" : "A number"); break;
            case "path" when !FullPath.IsMatch(text): say(field.Id, "The whole path, such as /etc/nginx/nginx.conf"); break;
            case "choice" when field.Choices.Count > 0 && !field.Choices.Exists(c => c.Id == text): say(field.Id, "Choose one of these"); break;
            case "retry" when value is JsonObject retry:
                if (!int.TryParse(retry.Text("times"), NumberStyles.None, CultureInfo.InvariantCulture, out var times) || times < 1) say(field.Id, "How many times?");
                else if (retry.Text("wait") is { Length: > 0 } wait && Spans.Read(wait) is null) say(field.Id, "A time such as 5 seconds");
                break;
        }
    }

    /// <summary>What stands in double braces has to be something that is known.</summary>
    private void FindUnknown(StepField field, JsonNode? value, Action<string, string> say)
    {
        foreach (Match match in Placeholder.Matches(value.Text()))
            if (match.Groups[1].Value is var name && name is not ("server" or "server_address") && !name.StartsWith("tag_", StringComparison.Ordinal) && !Inputs.Exists(i => i.Name == name))
            {
                say(field.Id, $"There is no question called “{name}”");
                return;
            }
    }

    private static bool IsReserved(string name) => name is "PATH" or "IFS" or "HOME" or "ENV" or "BASH_ENV" or "SHELLOPTS" or "BASHOPTS" or "PS4" or "server" or "server_address"
        || name.StartsWith("LD_", StringComparison.Ordinal) || name.StartsWith("DYLD_", StringComparison.Ordinal) || name.StartsWith("tag_", StringComparison.Ordinal);

    [GeneratedRegex(@"^[1-9]\d{0,5}%?$")]
    private static partial Regex ShareOrNumber { get; }
    [GeneratedRegex(@"^[A-Za-z_][A-Za-z0-9_]*$")]
    private static partial Regex InputName { get; }
    [GeneratedRegex(@"^(/|[A-Za-z]:[\\/])")]
    private static partial Regex FullPath { get; }
    [GeneratedRegex(@"\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}")]
    private static partial Regex Placeholder { get; }
}

/// <summary>What a person fills in before a run.</summary>
public static class RunForm
{
    /// <summary>What is asked, with what is in it at first: what was typed before, or the default.</summary>
    public static Dictionary<string, string> Start(Book book, IReadOnlyDictionary<string, string>? before)
    {
        Dictionary<string, string> values = [];
        foreach (var input in Asked(book))
        {
            var last = before?.GetValueOrDefault(input.Name);
            // A choice may have gone since.
            values[input.Name] = last is not null && (input.Choices.Count == 0 || input.Choices.Contains(last)) ? last : input.Default.Length > 0 || input.Choices.Count == 0 ? input.Default : input.Required ? "" : input.Choices[0];
        }
        return values;
    }

    /// <summary>Secrets come from Fleet's store and are not asked for.</summary>
    public static IEnumerable<BookInput> Asked(Book book) => book.Inputs.Where(i => i.Secret.Length == 0);

    /// <summary>The first that is needed and empty.</summary>
    public static BookInput? Missing(Book book, IReadOnlyDictionary<string, string> values) => Asked(book).FirstOrDefault(i => i.Required && string.IsNullOrWhiteSpace(values.GetValueOrDefault(i.Name)));

    /// <summary>What is sent. One that was emptied is sent empty, or its default would come back unseen.</summary>
    public static Dictionary<string, string> Answers(Book book, IReadOnlyDictionary<string, string> values) =>
        Asked(book).Where(i => i.Default.Length > 0 || !string.IsNullOrEmpty(values.GetValueOrDefault(i.Name))).ToDictionary(i => i.Name, i => values.GetValueOrDefault(i.Name) ?? i.Default);
}

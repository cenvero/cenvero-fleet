// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Globalization;
using System.Text.Json.Nodes;
using System.Text.RegularExpressions;

namespace Fleet.Core.Books;

/// <summary>Values as the file has them, read without failing on what a person or a newer Fleet wrote.</summary>
public static class Values
{
    public static string Text(this JsonNode? node) => node switch
    {
        null => "",
        JsonValue value when value.TryGetValue<string>(out var text) => text,
        JsonArray list => string.Join(", ", list.Select(Text)),
        JsonObject => "",
        _ => node.ToJsonString(),
    };

    public static string Text(this JsonObject from, string id) => from[id].Text();
    /// <summary>One text counts as a list of one.</summary>
    public static List<string> List(this JsonNode? node) => node switch
    {
        null => [],
        JsonArray list => [.. list.Select(Text).Where(t => t.Length > 0)],
        _ => node.Text() is { Length: > 0 } text ? [text] : [],
    };
    public static List<string> List(this JsonObject from, string id) => from[id].List();
    public static bool Flag(this JsonNode? node) => node.Text() == "true";
    public static bool IsEmpty(this JsonNode? node) => node switch { null => true, JsonArray list => list.Count == 0, JsonObject some => some.Count == 0, _ => node.Text().Trim().Length == 0 };
    public static JsonArray ToJson(this IEnumerable<string> texts) => [.. texts.Select(t => (JsonNode?)JsonValue.Create(t))];
}

/// <summary>Times such as "5m" and "1h30m".</summary>
public static partial class Spans
{
    [GeneratedRegex(@"^(?:(\d{1,6})d)?(?:(\d{1,6})h)?(?:(\d{1,6})m)?(?:(\d{1,6})s)?$")]
    private static partial Regex Form { get; }

    public static TimeSpan? Read(string text)
    {
        if (Form.Match(text.Trim()) is not { Success: true } match) return null;
        double Part(int i, double seconds) => match.Groups[i].Success ? double.Parse(match.Groups[i].Value, CultureInfo.InvariantCulture) * seconds : 0;
        var all = Part(1, 86400) + Part(2, 3600) + Part(3, 60) + Part(4, 1);
        return all > 0 ? TimeSpan.FromSeconds(all) : null;
    }

    /// <summary>One number and the largest unit that fits: "1h30m" is 90 minutes, "120s" is 2 minutes.</summary>
    public static (int Number, char Unit) Split(TimeSpan span)
    {
        var seconds = (int)Math.Min(int.MaxValue, span.TotalSeconds);
        return seconds % 3600 == 0 ? (seconds / 3600, 'h') : seconds % 60 == 0 ? (seconds / 60, 'm') : (seconds, 's');
    }

    public static string Words(string text)
    {
        if (Read(text) is not { } span) return text;
        var (number, unit) = Split(span);
        var name = unit switch { 'h' => "hour", 'm' => "minute", _ => "second" };
        return number == 1 ? $"1 {name}" : $"{number} {name}s";
    }
}

/// <summary>What the parts of a playbook are, in words for people who have never seen its file.</summary>
public static class BookWords
{
    private static string File(string path) => path.TrimEnd('/', '\\') is { Length: > 0 } whole ? whole[(whole.LastIndexOfAny(['/', '\\']) + 1)..] : path;

    private static string Some(List<string> names) => names.Count switch { 0 => "", 1 => names[0], 2 => $"{names[0]} and {names[1]}", _ => $"{names[0]}, {names[1]} and {names.Count - 2} more" };

    /// <summary>An address in words where it is that of the server itself.</summary>
    private static string Place(string url)
    {
        var at = url.IndexOf("{{server_address}}", StringComparison.Ordinal);
        if (at < 0) return url;
        var rest = url[(at + 18)..];
        return rest is "" or "/" ? "the server" : $"{rest} on the server";
    }

    /// <summary>What a step is called until somebody gives it a name.</summary>
    public static string Name(StepKind? kind, string id, JsonObject fields)
    {
        // Where a value is filled in later there is no name yet to call a step by.
        static string Plain(string name) => name.Contains("{{", StringComparison.Ordinal) ? "" : name;
        string what = Plain(Some(fields.List("name"))), target = Plain(File(fields.Text("to")));
        string With(string verb, string without) => what.Length > 0 ? $"{verb} {what}" : without;
        return id switch
        {
            "package" => fields.Text("state") switch { "removed" => With("Remove", "Remove software"), "latest" => With("Update", "Update software"), _ => With("Install", "Install software") },
            "service" => fields.Text("state") switch { "stopped" => With("Stop", "Stop a service"), "restarted" => With("Restart", "Restart a service"), "reloaded" => With("Reload", "Reload a service"), _ => With("Start", "Start a service") },
            "file" => target.Length > 0 ? $"Put {target} in place" : "Put a file in place",
            "updates" => "Install updates",
            "restart" => "Restart the server",
            "wait" => "Wait until it answers",
            "ask" => "Ask before going on",
            "command" => "Run a command",
            _ => kind?.Title is { Length: > 0 } title ? title : "Step",
        };
    }

    /// <summary>What a step does, in one line. The daemon has better words, but only for what is saved.</summary>
    public static string Summary(StepKind? kind, string id, JsonObject fields)
    {
        string what = Some(fields.List("name")), state = fields.Text("state");
        return id switch
        {
            "package" when what.Length > 0 => state switch { "removed" => $"Removes {what}", "latest" => $"Installs {what} or updates it", _ => $"Installs {what}" },
            "service" when what.Length > 0 => state switch { "stopped" => $"Stops {what}", "restarted" => $"Restarts {what}", "reloaded" => $"Has {what} read its settings again", _ => $"Starts {what} unless it runs" }
                + (fields["at_boot"] is { } boot ? boot.Flag() ? ", also when the server starts" : ", but not when the server starts" : ""),
            "file" when fields.Text("to") is { Length: > 0 } to => fields.Text("from") is { Length: > 0 } from ? $"Copies {File(from)} to {to}" : $"Writes {to}",
            "updates" => "Installs what the system has ready",
            "restart" => "Goes on once the server is back",
            "wait" => (fields.Text("url") is { Length: > 0 } url ? $"Until {Place(url)} answers" : fields.Text("port") is { Length: > 0 } port ? $"Until port {port} answers" : fields.Text("command").Length > 0 ? "Until a command succeeds" : "Until something answers")
                + (fields.Text("for") is { Length: > 0 } most ? $", for {Spans.Words(most)} at most" : ""),
            "ask" => fields.Select(f => f.Value.Text()).FirstOrDefault(t => t.Length > 0) is { } question ? $"“{question}”" : "Stops until somebody says yes",
            "command" => fields.Text("check").Length > 0 ? "Runs a command where it is needed" : "Runs a command",
            _ => kind?.About ?? "",
        };
    }

    /// <summary>In which order the servers take their turn, in words.</summary>
    public static string Order(Rollout? rollout)
    {
        var (at, isShare) = AtOnce(rollout?.AtOnce);
        var each = isShare ? at >= 100 ? "all at once" : $"{at}% at once" : at == 1 ? "one after the other" : $"{at} at once";
        List<string> said = [rollout?.First is > 0 and var first
            ? $"{(first == 1 ? "One" : $"{first}")} first, then {(isShare || at > 1 ? each : "the others " + each)}"
            : Capital(isShare || at > 1 ? each : "one server after the other")];
        if (rollout?.Pause is { Length: > 0 } pause) said.Add($"{Capital(Spans.Words(pause))} between groups");
        if (rollout?.StopAfter is > 0 and var most) said.Add(most == 1 ? "Stops when one server fails" : $"Stops when {most} servers have failed");
        return string.Join(". ", said);
    }

    private static string Capital(string text) => text.Length > 0 ? char.ToUpperInvariant(text[0]) + text[1..] : text;

    /// <summary>How many servers at once, as a number or as a share.</summary>
    public static (int Number, bool IsShare) AtOnce(JsonNode? value)
    {
        var text = value.Text().Trim();
        var isShare = text.EndsWith('%');
        return int.TryParse(text.TrimEnd('%'), NumberStyles.None, CultureInfo.InvariantCulture, out var number) && number > 0 ? (number, isShare) : (1, false);
    }

    /// <summary>What happens on a server on which something failed.</summary>
    public static string OnFail(string onFail) => onFail == "rollback" ? "If a step fails, Fleet takes back what it did there" : "If a step fails, that server stays as it is";

    /// <summary>What taking something back came to.</summary>
    public static string? Undone(Ansible.Undo? undo) => undo is null ? null : !string.IsNullOrEmpty(undo.Message) ? undo.Message : undo.Status switch { "undone" => "Taken back", "failed" => "It could not be taken back", _ => "There was nothing to take back" };
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Text;

namespace Fleet.Core;

/// <summary>One message of an event stream.</summary>
public sealed record ServerEvent(string Event, string? Id, string Data);

/// <summary>Reads text/event-stream from bytes as they arrive.</summary>
public sealed class EventParser
{
    private readonly MemoryStream line = new();
    private readonly List<string> data = [];
    private string? name, id;

    public List<ServerEvent> Feed(ReadOnlySpan<byte> bytes)
    {
        List<ServerEvent> found = [];
        while (bytes.IndexOf((byte)'\n') is var end and >= 0)
        {
            line.Write(bytes[..end]);
            bytes = bytes[(end + 1)..];
            var text = Encoding.UTF8.GetString(line.GetBuffer(), 0, (int)line.Length);
            line.SetLength(0);
            Read(text.EndsWith('\r') ? text[..^1] : text, found);
        }
        line.Write(bytes);
        return found;
    }

    private void Read(string text, List<ServerEvent> found)
    {
        if (text.Length == 0)
        {
            if (data.Count > 0 || name is not null) found.Add(new ServerEvent(name ?? "message", id, string.Join('\n', data)));
            data.Clear();
            (name, id) = (null, null);
            return;
        }
        if (text[0] == ':') return; // a sign of life
        var colon = text.IndexOf(':');
        var field = colon < 0 ? text : text[..colon];
        var value = colon < 0 ? "" : text[(colon + 1)..];
        if (value.StartsWith(' ')) value = value[1..];
        switch (field)
        {
            case "event": name = value; break;
            case "id": id = value; break;
            case "data": data.Add(value); break;
        }
    }
}

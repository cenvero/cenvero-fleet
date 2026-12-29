// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.Core;

/// <summary>What the daemon answered instead of a result. Status is 0 when it did not answer.</summary>
public sealed class FleetError(int status, string code, string message, string? hint = null, string? details = null) : Exception(message)
{
    public int Status { get; } = status;
    public string Code { get; } = code;
    public string? Hint { get; } = string.IsNullOrEmpty(hint) ? null : hint;

    /// <summary>The technical side of it, for those who want to look.</summary>
    public string? Details { get; } = string.IsNullOrEmpty(details) ? null : details;

    public bool IsUnreachable => Status == 0 && Code == "unreachable";

    /// <summary>The step of a playbook it is about, from 0, and the field in it.</summary>
    public int? Step { get; init; }
    public string? Field { get; init; }

    /// <summary>What a yes would agree to, when the daemon asks for one.</summary>
    public IReadOnlyList<Api.Condition> Conditions { get; init; } = [];

    /// <summary>The policy wants a yes first. The two parts of the API spell it differently.</summary>
    public bool WantsConfirmation => Code is "confirm-required" or "confirm_required";

    /// <summary>Another server answers where this one was looked for. No yes can save that.</summary>
    public bool IsAnotherServer => Code == "another-server";

    public static FleetError Unreachable() => new(0, "unreachable", "The fleet controller does not answer.");
}

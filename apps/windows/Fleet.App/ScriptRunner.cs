// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App;

public sealed partial class Runner
{
    /// <summary>Follows a script that was started elsewhere; its answers are those of a command.</summary>
    public void Watch(FleetClient client, string started, string title, IReadOnlyList<string> servers)
    {
        Aim(servers);
        model.Attempt(() => Follow(client, started, title, [.. servers]));
    }
}

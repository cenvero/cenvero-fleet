// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Views;

/// <summary>What the words of the trade mean, in one sentence each, for those who meet them for the first time.</summary>
internal static class Help
{
    public const string
        Cpu = "How busy the processors are",
        Memory = "How much of the working memory is in use",
        Disk = "How full the fullest disk is",
        Updates = "New versions of programs that wait to be installed",
        Uptime = "How long it has been running since it was last started",
        Services = "Programs that run in the background, such as a web server or a database",
        Folders = "What takes the most space on the disk",
        Network = "Ports are the doors through which others reach a server",
        Agent = "The small program of Fleet that watches a server and does what you ask";
}

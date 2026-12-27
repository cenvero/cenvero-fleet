// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Security;
using System.Text.RegularExpressions;
using Microsoft.Win32;

namespace Fleet.Core;

/// <summary>Whether WinGet has put a program where it is. Fleet decides it in the same way.</summary>
public static partial class WinGet
{
    private const string Package = "Cenvero.Fleet";
    private const string Programs = @"Software\Microsoft\Windows\CurrentVersion\Uninstall";
    public const string Upgrade = $"winget upgrade --id {Package} --exact --source winget";

    public static bool Owns(string program)
    {
        // The file itself decides, not the link it is started through.
        var real = program;
        try { real = new FileInfo(program).ResolveLinkTarget(returnFinalTarget: true)?.FullName ?? program; }
        catch (Exception problem) when (problem is IOException or UnauthorizedAccessException) { /* then the path has to do */ }
        if (Places().IsMatch(real.Replace('\\', '/'))) return true;
        foreach (var (hive, view) in new[] { (RegistryHive.CurrentUser, RegistryView.Default), (RegistryHive.LocalMachine, RegistryView.Registry64), (RegistryHive.LocalMachine, RegistryView.Registry32) })
        {
            using var root = RegistryKey.OpenBaseKey(hive, view);
            using var programs = root.OpenSubKey(Programs);
            if (programs is not null && (Registered(programs, program) || Registered(programs, real))) return true;
        }
        return false;
    }

    /// <summary>Its list of installed programs knows those, too, that were put somewhere else.</summary>
    internal static bool Registered(RegistryKey programs, string program)
    {
        foreach (var name in programs.GetSubKeyNames())
        {
            try
            {
                using var key = programs.OpenSubKey(name);
                string Value(string of) => (key?.GetValue(of) as string ?? "").Trim();
                if (!Value("WinGetPackageIdentifier").Equals(Package, StringComparison.OrdinalIgnoreCase) && !name.Equals(Package, StringComparison.OrdinalIgnoreCase) && !name.StartsWith(Package + "_", StringComparison.OrdinalIgnoreCase)) continue;
                var icon = Value("DisplayIcon");
                if (icon.EndsWith(",0", StringComparison.Ordinal)) icon = icon[..^2];
                var full = Path.GetFullPath(program);
                if (Value("InstallLocation").Trim('"') is { Length: > 0 } folder && full.StartsWith(Path.TrimEndingDirectorySeparator(Path.GetFullPath(folder)) + "\\", StringComparison.OrdinalIgnoreCase)) return true;
                if (icon.Trim().Trim('"') is { Length: > 0 } file && full.Equals(Path.GetFullPath(file), StringComparison.OrdinalIgnoreCase)) return true;
            }
            catch (Exception problem) when (problem is SecurityException or UnauthorizedAccessException or IOException or ArgumentException or NotSupportedException) { /* another one may tell */ }
        }
        return false;
    }

    [GeneratedRegex(@"(/AppData/Local/Microsoft|^[a-z]:/Program Files( \(x86\))?)/WinGet/(Packages/[^/]+|Links)/", RegexOptions.IgnoreCase | RegexOptions.CultureInvariant)]
    private static partial Regex Places();
}

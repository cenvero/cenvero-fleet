// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Security;
using System.Security.AccessControl;
using System.Security.Principal;

namespace Fleet.Core;

/// <summary>
/// Whether only the user, the administrators and Windows itself can have
/// written a program: its file, and every folder on the way to it.
/// </summary>
public static class Trust
{
    // Kinds of access as the system defines them; also the generic ones, which some lists hold.
    private const int GenericWrite = 0x40000000, GenericAll = 0x10000000;
    private const FileSystemRights Replace = FileSystemRights.Delete | FileSystemRights.DeleteSubdirectoriesAndFiles | FileSystemRights.ChangePermissions | FileSystemRights.TakeOwnership;
    /// <summary>In a file: change what it holds. In a folder: put a file (such as a library) next to the program.</summary>
    private const FileSystemRights Write = Replace | FileSystemRights.WriteData | FileSystemRights.AppendData;
    private const FileSystemRights Plant = Replace | FileSystemRights.WriteData;

    /// <summary>NT SERVICE\TrustedInstaller, which owns the system's own folders.</summary>
    private static readonly SecurityIdentifier Installer = new("S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464");

    public static bool OnlyOursToChange(string program)
    {
        try
        {
            var file = new FileInfo(program);
            if (!file.Exists) return false;
            // A link counts with the place it is in and with the file it leads to.
            if (file.LinkTarget is not null && (file.ResolveLinkTarget(returnFinalTarget: true) is not FileInfo { Exists: true } real || !OnlyOursToChange(real.FullName))) return false;
            if (file.LinkTarget is null && !Safe(file.GetAccessControl(AccessControlSections.Access | AccessControlSections.Owner), Write)) return false;
            for (var folder = file.Directory; folder is not null; folder = folder.Parent)
            {
                var rights = folder.FullName == file.DirectoryName ? Plant : Replace;
                if (!Safe(folder.GetAccessControl(AccessControlSections.Access | AccessControlSections.Owner), rights)) return false;
            }
            return true;
        }
        catch (Exception problem) when (problem is IOException or UnauthorizedAccessException or SecurityException or SystemException) { return false; }
    }

    private static bool Safe(FileSystemSecurity security, FileSystemRights dangerous)
    {
        if (security.GetOwner(typeof(SecurityIdentifier)) is not SecurityIdentifier owner || !Ours(owner)) return false;
        var raw = new RawSecurityDescriptor(security.GetSecurityDescriptorBinaryForm(), 0);
        if (raw.DiscretionaryAcl is null) return false; // no list at all lets everyone in
        foreach (FileSystemAccessRule rule in security.GetAccessRules(true, true, typeof(SecurityIdentifier)))
        {
            if (rule.AccessControlType != AccessControlType.Allow || rule.PropagationFlags.HasFlag(PropagationFlags.InheritOnly)) continue;
            var rights = (int)rule.FileSystemRights;
            if ((rights & ((int)dangerous | GenericWrite | GenericAll)) != 0 && !Ours((SecurityIdentifier)rule.IdentityReference)) return false;
        }
        return true;
    }

    private static bool Ours(SecurityIdentifier who)
    {
        using var me = WindowsIdentity.GetCurrent();
        return who == me.User || who == Installer
            || who.IsWellKnown(WellKnownSidType.LocalSystemSid) || who.IsWellKnown(WellKnownSidType.BuiltinAdministratorsSid)
            || who.IsWellKnown(WellKnownSidType.CreatorOwnerSid) || who.IsWellKnown(WellKnownSidType.WinCreatorOwnerRightsSid);
    }
}

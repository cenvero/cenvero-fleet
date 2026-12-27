// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Security.AccessControl;
using System.Security.Principal;

namespace Fleet.Core.Tests;

public sealed class ControllerTests : IDisposable
{
    // In the user's own folder: others can write to some disks, and then nothing there is trusted.
    private readonly DirectoryInfo folder = Directory.CreateTempSubdirectory("fleet-app-test");

    public void Dispose() => folder.Delete(recursive: true);

    private string Script(string name, string text)
    {
        var file = Path.Combine(folder.FullName, name);
        File.WriteAllText(file, "@echo off\r\n" + text);
        return file;
    }

    private static void LetEveryone(FileSystemInfo place, FileSystemRights rights)
    {
        var rule = new FileSystemAccessRule(new SecurityIdentifier(WellKnownSidType.WorldSid, null), rights, AccessControlType.Allow);
        if (place is DirectoryInfo directory)
        {
            var list = directory.GetAccessControl();
            list.AddAccessRule(rule);
            directory.SetAccessControl(list);
        }
        else
        {
            var file = (FileInfo)place;
            var list = file.GetAccessControl();
            list.AddAccessRule(rule);
            file.SetAccessControl(list);
        }
    }

    [Fact]
    public void AProgramOthersCanWriteIsNotStarted()
    {
        var program = Path.Combine(folder.FullName, "fleet.exe");
        Assert.Null(Controller.Find([program]));
        File.WriteAllText(program, "");
        Assert.Equal(program, Controller.Find([program])!.Program);
        LetEveryone(new FileInfo(program), FileSystemRights.ReadAndExecute);
        Assert.NotNull(Controller.Find([program]));
        LetEveryone(new FileInfo(program), FileSystemRights.Write);
        var problem = Assert.Throws<ControllerProblem>(() => Controller.Find([program]));
        Assert.Equal((ProblemKind.Untrusted, program), (problem.Kind, problem.Message));
    }

    [Theory]
    [InlineData(FileSystemRights.CreateFiles)]
    [InlineData(FileSystemRights.DeleteSubdirectoriesAndFiles)]
    [InlineData(FileSystemRights.ChangePermissions)]
    public void AFolderOthersCanChangeIsNotTrustedEither(FileSystemRights rights)
    {
        var program = Path.Combine(folder.CreateSubdirectory("bin").FullName, "fleet.exe");
        File.WriteAllText(program, "");
        Assert.True(Trust.OnlyOursToChange(program));
        LetEveryone(new DirectoryInfo(Path.GetDirectoryName(program)!), rights);
        Assert.False(Trust.OnlyOursToChange(program));
    }

    [Fact]
    public async Task AsksTheProgramWhereTheDaemonIs()
    {
        var good = new Controller(Script("good.cmd", """if "%*"=="app connect --json" echo {"status":"ready","socket":"C:\\x.sock","api":1,"restart_pending":true}"""));
        var state = await good.Connect();
        Assert.Equal(("ready", @"C:\x.sock", true), (state.Status, state.Socket, state.RestartPending));

        var old = new Controller(Script("old.cmd", "echo Error: unknown command \"app\" for \"fleet\" 1>&2\r\nexit /b 1"));
        Assert.Equal(ProblemKind.TooOld, (await Assert.ThrowsAsync<ControllerProblem>(() => old.Connect())).Kind);

        var broken = new Controller(Script("broken.cmd", "echo no disk 1>&2\r\nexit /b 3"));
        var problem = await Assert.ThrowsAsync<ControllerProblem>(() => broken.Connect());
        Assert.Equal((ProblemKind.Failed, "no disk"), (problem.Kind, problem.Message));
    }

    [Fact]
    public async Task TheProgramDoesNotGetALimitedToken()
    {
        Environment.SetEnvironmentVariable("FLEET_TOKEN", "x");
        try
        {
            var program = new Controller(Script("token.cmd", "if defined FLEET_TOKEN (echo {\"status\":\"with\"}) else (echo {\"status\":\"without\"})"));
            Assert.Equal("without", (await program.Connect()).Status);
        }
        finally { Environment.SetEnvironmentVariable("FLEET_TOKEN", null); }
    }

    [Fact]
    public async Task FollowsTheInstaller()
    {
        List<string> stages = [];
        var done = await Installer.Follow(new StringReader("""
            {"stage":"download"}
            something else
            {"stage":"verify"}
            {"result":{"version":"v3.0.0","path":"C:\\f\\fleet.exe","in_path":false}}
            """), stages.Add, default);
        Assert.Equal(@"C:\f\fleet.exe", done.Result!.Path);
        Assert.Equal(["download", "verify"], stages);
        var refused = await Assert.ThrowsAsync<ControllerProblem>(() => Installer.Follow(new StringReader("""{"error":"bad signature"}"""), stages.Add, default));
        Assert.Equal("bad signature", refused.Message);
    }

    [Fact]
    public async Task AsksForANewVersionOfTheApp()
    {
        var state = Path.Combine(folder.FullName, "state");
const string yes = """(echo {"app":{"version":"v1.1.0","available":true}})""", no = """(echo {"error":"not asked like that"})""";
        var helper = new Installer(Script("setup.cmd", $"if \"%*\"==\"app-check --current 1.0.0 --state {state}\" {yes} else {no}"));
        var release = await helper.CheckApp("1.0.0", state);
        Assert.Equal(("v1.1.0", true), (release.Version, release.Available));
        Assert.True(Directory.Exists(state));
        await Assert.ThrowsAsync<ControllerProblem>(() => helper.CheckApp("2.0.0", state));
        await Assert.ThrowsAsync<ControllerProblem>(() => new Installer(Script("silent.cmd", "")).Install("1.0.0", _ => { }));
    }

    [Fact]
    public void AFolderTheUserMayNotChangeIsNoticed()
    {
        var app = folder.CreateSubdirectory("Fleet");
        File.WriteAllText(Path.Combine(app.FullName, "version.txt"), "1.2.0-beta.1\n");
        Assert.Equal("1.2.0-beta.1", AppFolder.Version(app.FullName));
        Assert.Null(AppFolder.Version(AppFolder.Next(app.FullName)));
        Assert.True(AppFolder.MayReplace(app.FullName));
        Assert.Empty(folder.GetFileSystemInfos(".fleet-probe-*", SearchOption.AllDirectories));

        using var me = WindowsIdentity.GetCurrent();
        var refusal = new FileSystemAccessRule(me.User!, FileSystemRights.CreateDirectories, AccessControlType.Deny);
        var list = app.GetAccessControl();
        list.AddAccessRule(refusal);
        app.SetAccessControl(list);
        Assert.False(AppFolder.MayReplace(app.FullName));
        list.RemoveAccessRule(refusal);
        app.SetAccessControl(list);
    }
}

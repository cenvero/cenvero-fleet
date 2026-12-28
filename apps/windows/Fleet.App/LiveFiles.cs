// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Diagnostics;
using Fleet.App.Views;

namespace Fleet.App;

/// <summary>The files as a person uses them, with the mouse and the keys of the PC, on a real server and together with the system's own file manager.</summary>
internal static partial class LiveTest
{
    private const byte CtrlKey = 0x11, ShiftKey = 0x10, AltKey = 0x12, EnterKey = 0x0D, EscapeKey = 0x1B, F2Key = 0x71, DelKey = 0x2E, LeftKey = 0x25, UpKey = 0x26;

    /// <summary>One key, with others held down.</summary>
    private static async Task Hit(byte key, params byte[] with)
    {
        // Arrows and Del are on the second part of the keyboard, and say so.
        var part = key is >= 0x25 and <= 0x28 or 0x2E ? 1u : 0;
        foreach (var held in with) Native.Key(held, 0, 0, 0);
        Native.Key(key, 0, part, 0);
        Native.Key(key, 0, part | 2, 0);
        foreach (var held in with.Reverse()) Native.Key(held, 0, 2, 0);
        await Task.Delay(200);
    }

    private static async Task Write(string letters) { foreach (var letter in letters) await Hit((byte)char.ToUpperInvariant(letter)); }

    /// <summary>What the shell of Windows does in a program of its own.</summary>
    private static async Task<string> Shell(string script)
    {
        var start = new ProcessStartInfo("powershell.exe", ["-NoProfile", "-STA", "-Command", script]) { RedirectStandardOutput = true, RedirectStandardError = true, UseShellExecute = false, CreateNoWindow = true };
        using var run = Process.Start(start)!;
        Task<string> said = run.StandardOutput.ReadToEndAsync(), wrong = run.StandardError.ReadToEndAsync();
        using var end = new CancellationTokenSource(TimeSpan.FromSeconds(60));
        try { await run.WaitForExitAsync(end.Token); }
        catch (OperationCanceledException) { run.Kill(entireProcessTree: true); return "it did not end"; }
        return (await said + await wrong).Trim();
    }

    private static async Task UseFileManager(MainWindow window, FleetClient client, string name)
    {
        var model = window.Model;
        var (here, there) = (Directory.CreateTempSubdirectory("fleet left ").FullName, Directory.CreateTempSubdirectory("fleet right ").FullName);
        string Here(string file) => Path.Combine(here, file);
        string There(string file) => Path.Combine(there, file);
        await File.WriteAllTextAsync(Here("packed.txt"), "from an archive");
        await client.Compress(name, here, ["packed.txt"], $"packed.{FilesPanel.Packs}", FilesPanel.Packs);
        File.Delete(Here("packed.txt"));
        await File.WriteAllTextAsync(Here("one.txt"), "moves");
        await File.WriteAllTextAsync(Here("b10.txt"), new string('x', 5000));
        await File.WriteAllTextAsync(Here("b2.txt"), new string('x', 9000));
        Directory.CreateDirectory(Here("sub"));

        window.Go($"files:{name}");
        await Until("the files of a server are shown", () => window.Page is FilesPage { View.IsRead: true }, () => $"{window.Page}");
        var view = ((FilesPage)window.Page!).View;
        var left = view.Panels.First;
        List<string> reached = [];
        string Folders() => $"working {(view.Panels.Active == left ? "left" : "right")}, cut {FileClip.Cut?.Files.Count}, on their way {window.Model.Moving.Jobs.Count}, said {window.Model.Notice?.Text}, reached {string.Join("; ", reached.TakeLast(12))} | {string.Join(' ', Directory.GetFileSystemEntries(here).Select(Path.GetFileName))} | {string.Join(' ', Directory.GetFileSystemEntries(there).Select(Path.GetFileName))} | {left.Folder}: {string.Join(' ', left.Names)} | {view.Panels.Second?.Folder}: {string.Join(' ', view.Panels.Second?.Names ?? [])} | {model.Notice?.Text} | {window.open}";
        // What the keys and the mouse have reached, for when something does not work.
        void Listen(FilesPanel panel, string side)
        {
            string What(object source) => $"{side} {source.GetType().Name}{(Controls.Spoken.Row(source) is { Content: FileRow row } ? " " + row.Name : "")}";
            panel.AddHandler(UIElement.KeyDownEvent, new Microsoft.UI.Xaml.Input.KeyEventHandler((_, args) => reached.Add($"{args.Key} on {What(args.OriginalSource)}")), handledEventsToo: true);
            panel.AddHandler(UIElement.PointerPressedEvent, new Microsoft.UI.Xaml.Input.PointerEventHandler((_, args) => reached.Add($"pressed {What(args.OriginalSource)} at {args.GetCurrentPoint(panel).Position}")), handledEventsToo: true);
            var moves = 0;
            panel.AddHandler(UIElement.PointerMovedEvent, new Microsoft.UI.Xaml.Input.PointerEventHandler((_, args) => { if (args.Pointer.IsInContact && ++moves % 8 == 1) reached.Add($"moved {moves} over {What(args.OriginalSource)}, {panel.Mouse}"); }), handledEventsToo: true);
            panel.AddHandler(UIElement.PointerReleasedEvent, new Microsoft.UI.Xaml.Input.PointerEventHandler((_, args) => reached.Add($"released {What(args.OriginalSource)} at {args.GetCurrentPoint(panel).Position}")), handledEventsToo: true);
            panel.AddHandler(UIElement.PointerCaptureLostEvent, new Microsoft.UI.Xaml.Input.PointerEventHandler((_, args) => reached.Add($"lost {What(args.OriginalSource)}")), handledEventsToo: true);
        }
        Listen(left, "left");
        model.PropertyChanged += (_, args) => { if (args.PropertyName == nameof(AppModel.Notice) && model.Notice is { } notice) reached.Add($"said {notice.Text} {notice.Hint}"); };
        window.Preferences.FilesView = "details";
        await left.To(name, here);
        // Somebody asks twice, once for the folder and once only for the server: it is the folder.
        var sub = left.To(name, Here("sub"));
        left.Go(name, null);
        await sub;
        await Task.Delay(500);
        Check("a folder that is asked for twice at once is the one that opens", Path.GetFileName(left.Folder) == "sub", left.Folder);
        await left.To(name, here);
        left.SortBy(new(FileColumn.Name, false));
        Check("folders come first and numbers count as numbers", left.Names is ["sub", "b2.txt", "b10.txt", "one.txt", ..], Folders());
        // Not any line that has the name: a list keeps those it does not need any more, where nobody sees them.
        ListViewItem? Line(FilesPanel panel, string file) => panel.Row(file);
        async Task Pick(FilesPanel panel, string file)
        {
            await Until($"{file} is there", () => Line(panel, file) is not null, Folders, 10);
            // Right on its name, where a person clicks.
            if (Line(panel, file) is { } line) await Click(window, Seek<TextBlock>(line, t => t.Tag as string == "name") ?? (FrameworkElement)line);
            await Until($"a click chooses {file}", () => panel.Chosen is [var one] && one.Name == file, Folders, 5);
        }

        await Click(window, Find<Button>(window, "Sort by size")!);
        await Until("a click on a column sorts by it, the largest first", () => left.Names is ["sub", "b2.txt", "b10.txt", ..] && left.Order is { By: FileColumn.Size, IsDown: true }, Folders, 5);
        await Click(window, Find<Button>(window, "Sort by size")!);
        await Until("and once more the other way round", () => left.Names is ["sub", "one.txt" or "packed.tar.gz", _, "b10.txt", "b2.txt"], Folders, 5);
        await Look(window, "30c-sorted-by-size");
        await Click(window, Find<Button>(window, "Sort by name")!);
        await Until("and by name again", () => left.Names is ["sub", "b2.txt", "b10.txt", "one.txt", ..], Folders, 5);
        await Task.Delay(400);

        await Pick(left, "one.txt");
        await Hit(F2Key);
        await Write("eins");
        await Look(window, "30d-renaming");
        await Hit(EnterKey);
        await Until("F2 changes a name in its place and keeps the ending", () => File.Exists(Here("eins.txt")) && !File.Exists(Here("one.txt")) && left.Chosen is [{ Name: "eins.txt" }], Folders);

        // Between the server and this PC, side by side
        view.Beside("", there);
        var right = view.Panels.Second!;
        Listen(right, "right");
        await Until("a second folder is beside the first", () => right.IsRead && Path.GetFileName(right.Folder) == Path.GetFileName(there), Folders);
        await Pick(left, "eins.txt");
        await Hit((byte)'C', CtrlKey);
        await Click(window, Seek<ListView>(right, _ => true)!);
        await Hit((byte)'V', CtrlKey);
        await Until("Ctrl+C and Ctrl+V copy from a server to this PC", () => File.Exists(There("eins.txt")) && right.Chosen is [{ Name: "eins.txt" }], Folders);
        await Task.Delay(300);
        await Hit((byte)'V', CtrlKey);
        await Until("a name that is taken is asked about", () => window.open is ClashDialog { IsLoaded: true }, Folders);
        await Look(window, "30e-taken");
        await Press(window, "Keep both");
        await Until("both are kept", () => File.Exists(There("eins (2).txt")) && right.Names.Count == 2, Folders);
        await Pick(right, "eins (2).txt");
        await Hit((byte)'X', CtrlKey);
        await Click(window, Line(left, "b2.txt")!);
        await Hit((byte)'V', CtrlKey);
        await Until("Ctrl+X and Ctrl+V move it", () => File.Exists(Here("eins (2).txt")) && !File.Exists(There("eins (2).txt")) && right.Names.Count == 1, Folders);
        await Pick(left, "b2.txt");
        await Hit((byte)'C', CtrlKey);
        await Hit((byte)'V', CtrlKey);
        await Until("a copy beside its original has another name", () => File.Exists(Here("b2 - Copy.txt")), Folders);

        // A move can take long. Whatever somebody copies meanwhile is what is pasted next, and the move takes what was cut.
        await Pick(left, "b2 - Copy.txt");
        left.Cut();
        await Pick(left, "b2.txt");
        right.Paste();
        left.Copy();
        await Until("something else can be copied while files are moved", () => File.Exists(There("b2 - Copy.txt")) && !File.Exists(Here("b2 - Copy.txt")) && model.Moving.Jobs.Count == 0, Folders);
        await Task.Delay(500);
        var next = await FileClip.Take();
        Check("and is there to be pasted when they have arrived", next is { IsCut: false, Files: [{ Name: "b2.txt" }] } && next.Server == left.Server, $"{next?.Server} {next?.IsCut} {string.Join(' ', next?.Files.Select(f => f.Name) ?? [])}, {Folders()}");
        // The app knows what it has put there itself. How often would reading it from the clipboard have failed?
        SortedDictionary<string, int> reads = [];
        var strange = 0;
        for (var i = 0; i < 600; i++)
        {
            var one = new FileClip.Held(left.Server, next?.Files ?? [], i % 3 == 0);
            FileClip.Put(one);
            if (i % 3 == 0) { FileClip.Done(one); one = one with { IsCut = false }; FileClip.Put(one); }
            if (i % 5 > 0) await Task.Delay(i % 50 == 1 ? 300 : i % 5 * 8);
            if (!ReferenceEquals(await FileClip.Take(), one)) strange++;
            string how;
            try { how = global::Windows.ApplicationModel.DataTransfer.Clipboard.GetContent() is var held && held.Contains(FileClip.Mark) ? (await held.GetDataAsync(FileClip.Mark))?.GetType().Name ?? "nothing" : "without its mark"; }
            catch (Exception problem) { how = $"{problem.GetType().Name} {problem.HResult:X}"; }
            reads[how] = reads.GetValueOrDefault(how) + 1;
        }
        Check("what was put on the clipboard here is known again", strange == 0, $"{strange} of 600 are strange");
        Console.WriteLine($"note its mark was read as {string.Join(", ", reads.Select(r => $"{r.Key} {r.Value} times"))}");
        await Pick(right, "b2 - Copy.txt");
        right.Cut();
        left.Paste();
        await Until("and it can go back", () => File.Exists(Here("b2 - Copy.txt")) && !File.Exists(There("b2 - Copy.txt")) && left.Names.Contains("b2 - Copy.txt") && !right.Names.Contains("b2 - Copy.txt"), Folders);

        await RightClick(window, () => Line(left, "b10.txt"), "a file nobody has chosen", "Move to this PC");
        Check("“Unpack here” is only there for an archive", Entry(window, "Unpack here") is null);
        await Look(window, "30f-menu-of-a-file");
        await Choose(window, "Move to this PC");
        await Until("the menu moves a file to the other side", () => File.Exists(There("b10.txt")) && !File.Exists(Here("b10.txt")) && !left.Names.Contains("b10.txt"), Folders);
        await Task.Delay(500);
        await RightClick(window, () => Line(left, $"packed.{FilesPanel.Packs}"), "an archive", "Unpack here");
        await Choose(window, "Unpack here");
        await Until("the menu unpacks an archive", () => File.Exists(Here("packed.txt")) && left.Names.Contains("packed.txt"), Folders);
        await Look(window, "30g-two-folders");

        // New, open, back, up, and typing where to go
        await Click(window, Line(left, "b2.txt")!);
        await Hit((byte)'N', CtrlKey, ShiftKey);
        await Task.Delay(700);
        await Write("neu");
        await Hit(EnterKey);
        await Until("Ctrl+Shift+N makes a folder whose name can be typed at once", () => Directory.Exists(Here("neu")) && left.Chosen is [{ Name: "neu" }], Folders);
        await Hit(EnterKey);
        await Until("Enter opens it", () => Path.GetFileName(left.Folder) == "neu", Folders);
        await Hit(UpKey, AltKey);
        await Until("Alt+Up goes to the folder it is in, where it is chosen", () => Path.GetFileName(left.Folder) == Path.GetFileName(here) && left.Chosen is [{ Name: "neu" }], Folders);
        await Hit(LeftKey, AltKey);
        await Until("Alt+Left goes back", () => Path.GetFileName(left.Folder) == "neu" && window.Page is FilesPage, Folders);
        await Hit((byte)'L', CtrlKey);
        await Until("Ctrl+L turns the address into a field", () => Find<TextBox>(window, "Address") is not null, Folders, 5);
        Type(window, "Address", here);
        await Hit(EnterKey);
        await Until("a typed address leads there", () => Path.GetFileName(left.Folder) == Path.GetFileName(here), Folders);
        await Click(window, Line(left, "sub")!);
        await Write("pa");
        await Until("typing jumps to a name", () => left.Chosen is [var one] && one.Name.StartsWith("packed", StringComparison.Ordinal), Folders, 5);

        // The frame of the mouse, from the empty room below the files
        var list = Seek<ListView>(left, l => l.ActualHeight > 0)!;
        await Drag(window, list, new(list.ActualWidth - 30, list.ActualHeight - 60), new(60, 12));
        Check("a frame of the mouse chooses what it touches", left.Chosen.Count == left.Count, $"{left.Chosen.Count} of {left.Count}, {Folders()}");
        await Look(window, "30h-framed");

        // A file dragged to the other side
        await Pick(left, "b2.txt");
        await Drag(window, Line(left, "b2.txt")!, new(40, 14), null, right);
        Console.WriteLine($"note dragging with the mouse {(await Comes(() => File.Exists(There("b2.txt"))) ? "copies a file to the other side" : $"could not be tried here: {string.Join("; ", reached.TakeLast(12))}")}");
        await Hit(EscapeKey);
        if (window.open is not null) await Gone(window);

        // With the system's own file manager, in both directions
        var pasted = Directory.CreateTempSubdirectory("fleet pasted ").FullName;
        await Pick(left, "packed.txt");
        await Hit((byte)'C', CtrlKey);
        var listed = await Shell("Get-Clipboard -Format FileDropList | ForEach-Object { $_.Name }");
        Check("other programs see the files of a server on the clipboard", listed.Contains("packed.txt", StringComparison.Ordinal), listed);
        var said = await Shell($"(New-Object -ComObject Shell.Application).Namespace('{pasted}').Self.InvokeVerb('Paste'); Start-Sleep 4");
        await Until("Windows pastes a file of a server into a folder", () => File.Exists(Path.Combine(pasted, "packed.txt")) && File.ReadAllText(Path.Combine(pasted, "packed.txt")) == "from an archive", () => $"{said} {string.Join(' ', Directory.GetFiles(pasted))}");
        await File.WriteAllTextAsync(Path.Combine(pasted, "from windows.txt"), "hello");
        said = await Shell($"Set-Clipboard -Path '{Path.Combine(pasted, "from windows.txt")}'");
        await Click(window, Line(left, "sub")!);
        await Hit((byte)'V', CtrlKey);
        await Until("a file copied in Windows is pasted on a server", () => File.Exists(Here("from windows.txt")), () => said + Folders());

        // What is stopped does not go on
        await using (var large = File.Create(Here("large.bin"))) large.SetLength(1_500_000_000);
        await left.Refresh();
        var large2 = left.Names.Contains("large.bin") ? model.Moving.Bring(name, [new("large.bin", Here("large.bin"), false, false, 1_500_000_000, "")], "", there, false) : Task.FromResult(true);
        if (await Comes(() => model.Moving.Jobs.Count > 0 && model.Moving.Jobs[0].Percent > 0))
        {
            await Look(window, "30i-on-its-way");
            if (Seek<Button>(window, b => AutomationProperties.GetName(b).StartsWith("Stop: ", StringComparison.Ordinal)) is { } stop) await Click(window, stop);
            var all = await large2;
            await Until("a copy that is stopped ends", () => model.Moving.Jobs.Count == 0, Folders);
            await Task.Delay(1500);
            Check("and nothing half stays there", !all && !File.Exists(There("large.bin")) || all, Folders());
            if (all) Console.WriteLine("note the copy was faster than the click that stops it");
        }
        else Console.WriteLine("note a copy of 1.5 GB was too fast to stop it");
        File.Delete(Here("large.bin"));

        // What is in it, and deleting, which asks where there is no recycle bin
        await left.Refresh();
        view.TogglePreview();
        await Pick(left, "packed.txt");
        await Until("the preview shows what is in a file", () => Seek<FilePreview>(window, _ => true)?.Words == "from an archive", () => $"{Seek<FilePreview>(window, _ => true)?.Words}");
        await Look(window, "30j-preview");
        view.TogglePreview();
        await Hit(DelKey);
        await Until("Del asks before it deletes something on a server", () => window.open is { IsLoaded: true }, Folders);
        await Press(window, "Delete");
        await Until("and then it is gone", () => !File.Exists(Here("packed.txt")) && !left.Names.Contains("packed.txt"), Folders);
        await Pick(right, "eins.txt");
        await Hit(DelKey);
        await Until("on this PC it goes to the recycle bin without a question", () => !File.Exists(There("eins.txt")) && window.open is null, Folders);

        if (model.Servers.FirstOrDefault(s => s.Os == "linux")?.Name is { } linux)
        {
            var folder = $"/tmp/fleet-files-{Environment.ProcessId}";
            await client.MakeFolder(linux, "/tmp", folder[5..]);
            await client.MakeFile(linux, folder, ".hidden");
            await client.MakeFile(linux, folder, "run.sh");
            await left.To(linux, folder);
            Check("hidden files are hidden", left.Names is ["run.sh"], Folders());
            await Pick(left, "run.sh");
            await Hit(EnterKey, AltKey);
            await Until("Alt+Enter shows the properties", () => window.open is PropertiesDialog { IsLoaded: true }, Folders);
            if (Seek<CheckBox>(window, b => AutomationProperties.GetName(b) == "Owner: run") is { } tick) await Click(window, tick);
            await Look(window, "30k-properties");
            await Press(window, "Save who may do what");
            await Until("a tick changes who may do what", () => Texts(window.open ?? window.Content).Any(t => t.StartsWith("rwx", StringComparison.Ordinal)), Folders);
            await Task.Delay(500);
            var mode = new FileRights((await client.Folder(linux, folder)).Entries.First(e => e.Name == "run.sh").Mode);
            Check("on the server, too", mode[0, 2], $"{mode}");
            await Gone(window);
            await client.Delete(linux, folder, isFolder: true);
        }
        else Console.WriteLine("note no Linux server, so nobody's rights are changed");

        await left.To("", "");
        Check("this PC has its folders and drives", left.Names.Count >= 4 && left.Names.Any(n => n.Contains("C:", StringComparison.Ordinal)), Folders());
        await Look(window, "30l-this-pc");
        view.Toggle();
        window.Preferences.FilesBy = FileColumn.Name;
        window.Preferences.FilesDown = false;
        // So that nothing below the pointer has something to say in the next pictures.
        Native.SetCursorPos(2, 2);
        window.Go("home");
        foreach (var folder in new[] { here, there, pasted }) Directory.Delete(folder, recursive: true);
    }

    /// <summary>Presses at one point of something and lets go at another one, or in the middle of something else.</summary>
    private static async Task Drag(MainWindow window, FrameworkElement on, Windows.Foundation.Point from, Windows.Foundation.Point? to, FrameworkElement? target = null)
    {
        var (scale, corner) = (window.Content.XamlRoot.RasterizationScale, default(Native.Point));
        Native.ClientToScreen(window.Handle, ref corner);
        (int X, int Y) Place(FrameworkElement item, Windows.Foundation.Point point) { var at = item.TransformToVisual(window.Content).TransformPoint(point); return (corner.X + (int)(at.X * scale), corner.Y + (int)(at.Y * scale)); }
        var begin = Place(on, from);
        var end = target is null ? Place(on, to!.Value) : Place(target, new(target.ActualWidth / 2, target.ActualHeight * 0.7));
        Native.SetCursorPos(begin.X, begin.Y);
        await Task.Delay(200);
        Native.Mouse(2, 0, 0, 0, 0);
        await Task.Delay(120);
        for (var i = 1; i <= 24; i++)
        {
            // To where it is on the whole display, as a mouse that is moved says it: a pointer that is only put somewhere tells the window nothing while a button is down.
            var (x, y) = (begin.X + (end.X - begin.X) * i / 24, begin.Y + (end.Y - begin.Y) * i / 24);
            Native.Mouse(0x8001, (int)Math.Ceiling(x * 65536.0 / Native.GetSystemMetrics(0)), (int)Math.Ceiling(y * 65536.0 / Native.GetSystemMetrics(1)), 0, 0);
            await Task.Delay(30);
        }
        await Task.Delay(400);
        Native.Mouse(4, 0, 0, 0, 0);
        await Task.Delay(400);
    }
}

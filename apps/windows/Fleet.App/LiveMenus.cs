// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Views;
using Microsoft.UI.Xaml.Automation.Peers;
using Microsoft.UI.Xaml.Automation.Provider;

namespace Fleet.App;

/// <summary>The menus as a person uses them: a right-click with the mouse of the PC, and a click on an entry.</summary>
internal static partial class LiveTest
{
    private static async Task UseMenus(MainWindow window, FleetClient client, string name)
    {
        var model = window.Model;
        string All() => $"{string.Join(" | ", model.Servers.Select(s => $"{s.Name} {s.Group}"))}, {window.Page}, {window.open}, {model.Notice?.Text}";

        // One that does not leave its group empty, which would be gone then.
        var from = model.Grouped.FirstOrDefault(g => g.Servers.Count > 1);
        var to = model.Grouped.FirstOrDefault(g => g.Name != from?.Name)?.Name;
        Check("there are two groups", from is not null && to is not null, All());
        if (from is null || to is null) return;
        var was = from.Servers[0];
        ListViewItem? Line() => Seek<ListViewItem>(window, i => i.Content is ServerLine line && line.Name == was.Name);
        window.Go("servers");
        foreach (var group in new[] { to, from.Name })
        {
            await Task.Delay(500);
            await RightClick(window, Line, "a server", "Group");
            await Choose(window, "Group", () => Entry(window, group) is not null);
            if (group == to) await Look(window, "30-menu-group");
            await Choose(window, group);
            await Until($"the menu puts {was.Name} into {group}", () => model.Server(was.Name)?.Group == group, All);
        }
        Check("and its tags are as they were", model.Server(was.Name)?.Tags.Equals(was.Tags) == true, All());
        await Task.Delay(500);
        await RightClick(window, Line, "a server", "Group");
        await Choose(window, "Group", () => Entry(window, "New group…") is not null);
        await Choose(window, "New group…");
        await Until("a new group can be made from there", () => window.open is GroupDialog { IsLoaded: true }, All);
        await Gone(window);

        await RightClick(window, () => Seek<NavigationViewItem>(window, i => i.Tag as string == $"group:{to}"), "a group", "Change the group…");
        await Look(window, "30b-menu-of-a-group");
        await Choose(window, "Change the group…");
        await Until("a group can be changed from there", () => window.open is GroupDialog { IsLoaded: true }, All);
        await Gone(window);

        var (here, there) = (Directory.CreateTempSubdirectory("fleet left ").FullName, Directory.CreateTempSubdirectory("fleet right ").FullName);
        await File.WriteAllTextAsync(Path.Combine(here, "packed.txt"), "from an archive");
        await client.Compress(name, here, ["packed.txt"], $"packed.{FilesPanel.Packs}", FilesPanel.Packs);
        File.Delete(Path.Combine(here, "packed.txt"));
        await File.WriteAllTextAsync(Path.Combine(here, "one.txt"), "moves");
        window.Go($"files:{name}");
        var page = (FilesPage)window.Page!;
        page.Put(name, isLeft: true);
        page.Put("", isLeft: false);
        var (left, right) = (page.Panels.Left!, page.Panels.Right!);
        await Until("two places are side by side", () => left.Folder.Length > 1 && right.Folder.Length > 1, () => $"{left.Folder}, {right.Folder}");
        left.Open(here);
        right.Open(there);
        ListViewItem? FileLine(string file) => Seek<ListViewItem>(left, i => i.Content is FileEntry entry && entry.Name == file);
        string Folders() => $"{string.Join(' ', Directory.GetFiles(here).Select(Path.GetFileName))} | {string.Join(' ', Directory.GetFiles(there).Select(Path.GetFileName))} | {left.Folder} | {right.Folder} | {model.Notice?.Text}";
        await Until("both folders are shown", () => FileLine("one.txt") is not null && Path.GetFileName(right.Folder) == Path.GetFileName(there), Folders);
        await Task.Delay(500);
        await RightClick(window, () => FileLine("one.txt"), "a file nobody has chosen", "Move to this PC");
        Check("“Unpack here” is only there for an archive", Entry(window, "Unpack here") is null);
        await Look(window, "30c-menu-of-a-file");
        await Choose(window, "Move to this PC");
        await Until("the menu moves a file to the other side", () => File.Exists(Path.Combine(there, "one.txt")) && !File.Exists(Path.Combine(here, "one.txt")) && FileLine("one.txt") is null, Folders);
        await Task.Delay(500);
        await RightClick(window, () => FileLine($"packed.{FilesPanel.Packs}"), "an archive", "Unpack here");
        await Look(window, "30d-menu-of-an-archive");
        await Choose(window, "Unpack here");
        await Until("the menu unpacks an archive", () => File.Exists(Path.Combine(here, "packed.txt")) && FileLine("packed.txt") is not null, Folders);
        await Look(window, "30e-moved-and-unpacked");

        // What is opened again takes the first click, too.
        window.Go("home");
        foreach (var (entry, wanted) in new[] { ("Schedule", typeof(SchedulesView)), ("Access…", typeof(AccessView)) })
        {
            await Task.Delay(500);
            if (Find<Button>(window, "Add") is not { } add) { Check("there is a button “Add”", false); break; }
            await Click(window, add);
            await Until($"the button “Add” offers “{entry}”", () => Entry(window, entry) is not null, All, 5);
            await Task.Delay(300);
            await Choose(window, entry);
            await Until($"“{entry}” leads there", () => wanted.IsInstanceOfType(window.Page) && (window.ShowsSide || window.open is { IsLoaded: true }), All, 5);
            if (window.open is not null) await Gone(window);
            (window.Page as IPlace)?.LetGo();
            window.FitDetails();
        }
        window.Go("run");
        await Task.Delay(700);
        for (var i = 0; i < 3 && Seek<ServerPicker>(window, p => p.ActualHeight > 0) is { } picker && Seek<Button>(picker, _ => true) is { } button; i++)
        {
            await Click(window, button);
            CheckBox? Box() => Seek<CheckBox>(window, b => b.Tag as string == was.Name && b.ActualHeight > 0);
            await Until("the servers can be picked", () => Box() is not null, All, 5);
            await Task.Delay(300);
            var before = picker.Now.Contains(was.Name);
            if (Box() is not { } box) break;
            await Click(window, box);
            Check($"the list of servers takes the first click, opened {i + 1} times", await Comes(() => picker.Now.Contains(was.Name) != before));
            button.Flyout.Hide();
            await Task.Delay(500);
        }
        // So that nothing below the pointer has something to say in the next pictures.
        Native.SetCursorPos(2, 2);
        window.Go("home");
        Directory.Delete(here, recursive: true);
        Directory.Delete(there, recursive: true);
    }

    private static async Task Gone(MainWindow window)
    {
        window.open?.Hide();
        await Until("the dialog closes", () => window.open is null, () => $"{window.open}");
        await Task.Delay(300);
    }

    /// <summary>An entry of the menu that is open.</summary>
    private static MenuFlyoutItemBase? Entry(MainWindow window, string text) =>
        Seek<MenuFlyoutItemBase>(window, i => i.ActualHeight > 0 && (i is MenuFlyoutItem item ? item.Text : (i as MenuFlyoutSubItem)?.Text) == text);

    private static async Task<bool> Comes(Func<bool> good)
    {
        for (var i = 0; i < 30 && !good(); i++) await Task.Delay(100);
        return good();
    }

    private static async Task Click(MainWindow window, FrameworkElement item, bool isRight = false)
    {
        global::Windows.Foundation.Point Place() => item.TransformToVisual(window.Content).TransformPoint(new(Math.Min(item.ActualWidth / 2, 90), item.ActualHeight / 2));
        // A menu is on its way for a moment.
        var at = Place();
        for (var (i, before) = (0, default(global::Windows.Foundation.Point)); i < 20 && at != before; i++)
        {
            before = at;
            await Task.Delay(100);
            at = Place();
        }
        var (scale, corner) = (window.Content.XamlRoot.RasterizationScale, default(Native.Point));
        Native.ClientToScreen(window.Handle, ref corner);
        Native.SetCursorPos(corner.X + (int)(at.X * scale), corner.Y + (int)(at.Y * scale));
        await Task.Delay(150);
        Native.Mouse(isRight ? 8u : 2u, 0, 0, 0, 0);
        await Task.Delay(50);
        Native.Mouse(isRight ? 16u : 4u, 0, 0, 0, 0);
    }

    /// <summary>Opens the menu of something. Where the mouse does not reach the window, the way of a screen reader is left, and the log says so.</summary>
    private static async Task RightClick(MainWindow window, Func<FrameworkElement?> on, string what, string entry)
    {
        await Until($"{what} is there", () => on() is { ActualHeight: > 0 }, () => "it is not");
        if (on() is not { } item) return;
        await Click(window, item, isRight: true);
        var isMouse = await Comes(() => Entry(window, entry) is not null);
        if (!isMouse) FrameworkElementAutomationPeer.CreatePeerForElement(item)?.ShowContextMenu();
        await Until($"a right-click on {what} offers “{entry}”", () => Entry(window, entry) is not null, () => string.Join(", ", Texts(window.Content).Take(12)), 5);
        Check($"the mouse opens the menu of {what}", isMouse);
        // It unfolds.
        await Task.Delay(300);
    }

    /// <summary>Clicks an entry until it has done something: its menu is gone, or what it opens is there.</summary>
    private static async Task Choose(MainWindow window, string entry, Func<bool>? done = null)
    {
        done ??= () => Entry(window, entry) is null;
        if (Entry(window, entry) is not { } item) { Check($"the menu has “{entry}”", false, "it is not there"); return; }
        await Click(window, item);
        var isMouse = await Comes(done);
        Check($"“{entry}” takes the first click", isMouse);
        if (!isMouse) await Picture(window, "missed-by-the-mouse");
        if (!isMouse && FrameworkElementAutomationPeer.CreatePeerForElement(item) is { } peer)
        {
            if (peer.GetPattern(PatternInterface.ExpandCollapse) is IExpandCollapseProvider { ExpandCollapseState: not ExpandCollapseState.LeafNode } more) more.Expand();
            else if (peer.GetPattern(PatternInterface.Invoke) is IInvokeProvider one) one.Invoke();
            else (peer.GetPattern(PatternInterface.Toggle) as IToggleProvider)?.Toggle();
        }
        await Until($"“{entry}” can be chosen", done, () => "nothing happens", 5);
        await Task.Delay(300);
    }
}

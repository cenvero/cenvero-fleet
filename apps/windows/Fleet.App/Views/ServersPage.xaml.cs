// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;
using Microsoft.UI.Xaml.Input;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>All servers, or those of a group: how each of them is, in words. What else the list can show is in one menu, and what is picked has its details beside it.</summary>
public sealed partial class ServersPage : UserControl, IPlace
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly ServerDetails picked = new(isBesideMain: true);
    private string? group, wanted;
    private bool changing;
    private readonly Button look;
    /// <summary>All of them, only those with problems, or only those with updates.</summary>
    private int only;
    private string shownGroups = "";

    public ServersPage()
    {
        InitializeComponent();
        Acts.Children.Add(look = Bars.Menu("View", "What the list shows", Choices));
        // What there is no room for goes into the menu, but never the way to a new server.
        SizeChanged += (_, _) =>
        {
            var now = Room;
            if (now == room) return;
            room = now;
            ShowActs();
            ShowGroups();
        };
        Table.Above = null;
        Table.Empty = "No server fits";
        Machines.Called = "Servers as machines";
        Machines.Columns = new(new("name", "Name", 120, 0.6, sorts: false), new("system", "System", 130, 1, sorts: false), new("cpu", "Processors", 76, right: true, leaves: 3, sorts: false), new("memory", "Memory", 76, right: true, leaves: 2, sorts: false),
            new("disk", "Disk", 76, right: true, leaves: 4, sorts: false), new("address", "Address", 130, 0.4, leaves: 1, sorts: false), new("agent", "Agent", 66, right: true, leaves: 5, sorts: false));
        Machines.Picks += () => main.Model.Mark(Machines.Picked is { } name ? [name] : []);
        Machines.Opened += name => main.Open(name);
        Machines.Menu = name => ServerMenu.For(main, [name]);
    }

    /// <summary>What has room above the list: 2 is everything, with 1 the groups are a list that opens, and with 0 the search is short and a new group is in the menu.</summary>
    private int Room => ActualWidth switch { <= 0 or >= 940 => 2, >= 640 => 1, _ => 0 };
    private int room = -1;
    private bool IsNarrow => Room == 0;

    private void ShowActs()
    {
        GroupText.Text = IsMade ? "Change group" : "New group";
        AutomationProperties.SetName(GroupButton, GroupText.Text);
        (Words.Width, Words.PlaceholderText) = ActualWidth is > 0 and < 760 ? (130, "Find") : (220, "Find a server");
        GroupButton.Visibility = CanGroup && !IsNarrow ? Visibility.Visible : Visibility.Collapsed;
        var style = Paint.Style(main.PrimaryStyle);
        if (!ReferenceEquals(ServerButton.Style, style)) ServerButton.Style = style;
    }

    /// <summary>Those without a group are none that could be changed.</summary>
    private bool CanGroup => main.Model.Has("tags") && main.Model.Servers.Count > 0 && group != GroupTag.Without;
    private void ServerClicked(object sender, RoutedEventArgs args) => main.AddServer();

    /// <summary>What the servers are made of, to look up and to take along, instead of how they are.</summary>
    private bool IsMachines => main.Preferences.Machines && main.Model.Has("inventory");

    internal void AsMachines(bool now)
    {
        if (main.Preferences.Machines == now) return;
        main.Preferences.Machines = now;
        if (!Script.Active) main.Preferences.Save();
        Show();
    }

    private void ShowMachines(IReadOnlyList<Server> servers)
    {
        var known = main.Model.Features.Machines.DistinctBy(m => m.Server).ToDictionary(m => m.Server);
        Machines.Empty = Bars.Beginning("No server fits", "No server has this in its name, role or system");
        Machines.Show([.. servers.Select(server =>
        {
            var made = known.GetValueOrDefault(server.Name);
            // Without a version it says less than what the server itself has told.
            var system = made is { OsVersion.Length: > 0, System: var own } ? own : server.Platform;
            string cores = made?.CpuCount is { } count ? $"{count}" : "–", memory = made?.MemoryBytes is { } bytes ? Numbers.Bytes(bytes) : "–", disk = made?.DiskBytes is { } size ? Numbers.Bytes(size) : "–", address = made?.Addresses.FirstOrDefault() ?? "–", agent = made?.AgentVersion ?? "–";
            return new SheetRow(server.Name, $"{server.Health} {system} {cores} {memory} {disk} {address} {agent}", $"{server.Name}, {system}, {cores} processors, memory {memory}, disk {disk}, {address}", () =>
                [Cell.Named(new StatusSign { Health = server.Health }, server.Name), Cell.Text(system), Cell.Text(cores, "InkText", right: true), Cell.Text(memory, "InkText", right: true), Cell.Text(disk, "InkText", right: true), Cell.Text(address, code: true), Cell.Text(agent, "InkText3", right: true, code: true)]);
        })]);
        Machines.Picked = main.Model.Marked.Count == 1 ? main.Model.Marked.First() : null;
    }

    private async void Save(string format)
    {
        if (main.Model.Client is not { } client) return;
        var picker = new Microsoft.Windows.Storage.Pickers.FileSavePicker(main.AppWindow.Id) { SuggestedFileName = "servers", DefaultFileExtension = $".{format}" };
        picker.FileTypeChoices.Add(format == "csv" ? "Table" : "JSON", [$".{format}"]);
        if (await picker.PickSaveFileAsync() is not { Path: var file }) return;
        main.Model.Attempt(async () => await File.WriteAllBytesAsync(file, await client.MachinesFile(format)), $"Saved as {Path.GetFileName(file)}");
    }

    /// <summary>What the page is asked for to show only those that need somebody.</summary>
    public const string Problems = ":problems";
    public FrameworkElement Details => picked;
    public bool HasDetails => main.Model.Marked.Count > 0;
    public void LetGo() => main.Model.Mark([]);
    public bool Land() => IsMachines ? Machines.Enter() : Table.Land();
    /// <summary>For the pictures.</summary>
    internal ServerTable Servers => Table;
    internal void Filter(string words, int which = 0) => (only, Words.Text) = (which, words);
    /// <summary>For the pictures: the menu of what the list shows.</summary>
    internal IEnumerable<string> Looks => Choices().Items.OfType<MenuFlyoutItem>().Select(i => i.Text);
    internal void OpenLook() => Choices().ShowAt(look);

    /// <summary>The name of a group, "problems" for all that need somebody, or nothing for all.</summary>
    public void Come(object? what, bool isNew)
    {
        var wanted = what as string;
        Table.Rests = false;
        main.Model.PropertyChanged += Changed;
        main.Model.Jobs.PropertyChanged += JobsChanged;
        main.Model.Features.PropertyChanged += FeaturesChanged;
        if (isNew || wanted != this.wanted)
        {
            changing = true;
            this.wanted = wanted;
            group = wanted is null or Problems ? null : wanted;
            Words.Text = "";
            only = wanted == Problems ? 1 : 0;
            changing = false;
        }
        Show();
        picked.Show();
    }

    public void Leave()
    {
        Table.Rests = true;
        main.Model.PropertyChanged -= Changed;
        main.Model.Jobs.PropertyChanged -= JobsChanged;
        main.Model.Features.PropertyChanged -= FeaturesChanged;
    }

    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        if (args.PropertyName is nameof(AppModel.Servers) or nameof(AppModel.Insights) or nameof(AppModel.Hello)) Show();
        if (args.PropertyName is nameof(AppModel.Marked) && IsMachines) Machines.Picked = main.Model.Marked.Count == 1 ? main.Model.Marked.First() : null;
        if (args.PropertyName is nameof(AppModel.Marked) or nameof(AppModel.Servers) or nameof(AppModel.Insights) or nameof(AppModel.Past)) { picked.Show(); main.FitDetails(); }
    }

    private void FeaturesChanged(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName == "guards") ShowActs(); if (args.PropertyName == "inventory" && IsMachines) Show(); }
    private void JobsChanged(object? sender, PropertyChangedEventArgs args) => Show();

    private void Show()
    {
        var model = main.Model;
        var all = model.In(group);
        IReadOnlyList<Server> shown = only switch
        {
            1 => [.. all.Where(s => s.Health is Health.Offline or Health.Attention || model.Insight(s.Name) is not null)],
            2 => [.. all.Where(s => UpdateRow.Of(s, model.Jobs.Runs).Count > 0)],
            _ => all,
        };
        var words = Words.Text.Split(' ', StringSplitOptions.RemoveEmptyEntries);
        if (words.Length > 0) shown = [.. shown.Where(s => Array.TrueForAll(words, w => $"{s.Name} {s.Doing} {s.Platform} {s.Group}".Contains(w, StringComparison.CurrentCultureIgnoreCase)))];
        static Visibility See(bool yes) => yes ? Visibility.Visible : Visibility.Collapsed;
        (Machines.Visibility, Table.Visibility, Chip.Visibility) = (See(IsMachines), See(!IsMachines), See(only > 0));
        ShowActs();
        ChipText.Text = only == 1 ? "With problems" : "With updates";
        ShowGroups();
        Table.IsWhole = main.Preferences.WholeServers;
        // Groups come first with many columns; the few are one list, in which each server says its own.
        var hasGroups = group is null && model.Grouped.Count > 0;
        Table.NamesGroups = hasGroups;
        if (IsMachines) ShowMachines(shown); else Table.Show(shown, inGroups: hasGroups && Table.IsWhole);
    }

    /// <summary>The groups as buttons, or as a list when there are many.</summary>
    private void ShowGroups()
    {
        var choices = GroupChoice.Of(main.Model.Servers);
        var titles = string.Join('|', choices.Select(c => c.Title));
        var now = $"{group}|{titles}|{Room == 2}";
        if (now == shownGroups) return;
        shownGroups = now;
        // Without a group all of them are all there is.
        if (choices.Count < 2) { Groups.Content = null; return; }
        void Choose(string id)
        {
            // The buttons know already which one it is, and what was typed goes on.
            shownGroups = $"{(id.Length > 0 ? id : null)}|{titles}|{Room == 2}";
            var (words, was) = (Words.Text, only);
            main.Go(id.Length > 0 ? "group:" + id : "servers");
            Filter(words, was);
            Show();
        }
        List<OfferChoice> all = [.. choices.Select(c => new OfferChoice { Id = c.Id, Title = c.Title })];
        Groups.Content = all.Count > 5 || titles.Length > 48 || Room < 2 ? Fields.List(all, group ?? "", Choose, "Group") : Fields.Switch(all, group ?? "", Choose, "Group");
    }

    private void ShowAll(object sender, RoutedEventArgs args) => Only(0);
    private void Only(int now) { only = now; Show(); }

    /// <summary>A group that has a tag behind it can be changed; everywhere else a new one can be made.</summary>
    private bool IsMade => group is not null && main.Model.Grouped.Any(g => g.Name == group);
    private void GroupClicked(object sender, RoutedEventArgs args) => MakeGroup();
    private void MakeGroup() { if (IsMade) main.EditGroup(group!); else main.NewGroup(main.Model.Marked); }

    /// <summary>All that the list can show besides. It is seldom changed, so it is one button.</summary>
    private MenuFlyout Choices()
    {
        var menu = new MenuFlyout { Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.BottomEdgeAlignedRight };
        void Line() => menu.Items.Add(new MenuFlyoutSeparator());
        void Pick(string of, string words, bool isNow, Action choose)
        {
            var item = new RadioMenuFlyoutItem { Text = words, GroupName = of, IsChecked = isNow };
            item.Click += (_, _) => choose();
            menu.Items.Add(item);
        }
        void Do(string words, Action act)
        {
            var item = new MenuFlyoutItem { Text = words };
            item.Click += (_, _) => act();
            menu.Items.Add(item);
        }
        if (IsNarrow && CanGroup) { Do(IsMade ? "Change group…" : "New group…", MakeGroup); Line(); }
        foreach (var (at, words) in new[] { "All servers", "Only with problems", "Only with updates" }.Index()) Pick("only", words, only == at, () => Only(at));
        if (main.Model.Has("inventory"))
        {
            Line();
            Pick("as", "How busy they are", !IsMachines, () => AsMachines(false));
            Pick("as", "What machines they are", IsMachines, () => AsMachines(true));
        }
        Line();
        if (IsMachines) { Do("Save as a table (CSV)…", () => Save("csv")); Do("Save as JSON…", () => Save("json")); return menu; }
        var whole = new ToggleMenuFlyoutItem { Text = "More columns", IsChecked = main.Preferences.WholeServers };
        whole.Click += (_, _) => AsWhole(whole.IsChecked);
        menu.Items.Add(whole);
        if (!main.Preferences.WholeServers) return menu;
        var which = new MenuFlyoutSubItem { Text = "Which columns" };
        foreach (var column in Table.Columns.All.Where(c => c.Id != "name"))
        {
            var item = new ToggleMenuFlyoutItem { Text = column.Title, IsChecked = column.IsWanted };
            item.Click += (_, _) => Table.Want(column.Id, item.IsChecked);
            which.Items.Add(item);
        }
        menu.Items.Add(which);
        return menu;
    }

    /// <summary>Shows bars, the last day and the updates too, or only three figures.</summary>
    internal void AsWhole(bool now)
    {
        main.Preferences.WholeServers = now;
        if (!Script.Active) main.Preferences.Save();
        Show();
    }

    /// <summary>Puts the cursor into the filter.</summary>
    public void Find() => Words.Focus(FocusState.Programmatic);

    private void Typed(AutoSuggestBox sender, AutoSuggestBoxTextChangedEventArgs args) { if (!changing) Show(); }

    /// <summary>Down goes on into the list, Escape clears the filter.</summary>
    private void WordsKey(object sender, KeyRoutedEventArgs args)
    {
        if (args.Key == VirtualKey.Escape && Words.Text.Length > 0) Words.Text = "";
        else if (args.Key is VirtualKey.Down or VirtualKey.Enter) { if (IsMachines) Machines.Enter(); else Table.Enter(); }
        else return;
        args.Handled = true;
    }
}

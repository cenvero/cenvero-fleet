// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;
using Microsoft.UI.Xaml.Input;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>All servers, or those of a group, to look through: with a filter, in the order of any column, and with the details of what is picked beside them.</summary>
public sealed partial class ServersPage : UserControl, IPlace
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly ServerDetails picked = new();
    private string? group, wanted;
    private bool changing;

    public ServersPage()
    {
        InitializeComponent();
        Table.Above = null;
        Table.Empty = "No server fits";
        Which.SelectedItem = Which.Items[0];
        Motion.Follow(Which);
        ShowAs();
        Machines.Called = "Servers as machines";
        Machines.Columns = new(new("name", "Name", 120, 0.6, sorts: false), new("system", "System", 130, 1, sorts: false), new("cpu", "Processors", 76, right: true, leaves: 3, sorts: false), new("memory", "Memory", 76, right: true, leaves: 2, sorts: false),
            new("disk", "Disk", 76, right: true, leaves: 4, sorts: false), new("address", "Address", 130, 0.4, leaves: 1, sorts: false), new("agent", "Agent", 66, right: true, leaves: 5, sorts: false));
        Machines.Picks += () => main.Model.Mark(Machines.Picked is { } name ? [name] : []);
        Machines.Opened += name => main.Open(name);
        Machines.Menu = name => ServerMenu.For(main, [name]);
    }

    private void ShowAs() => As.Content = Fields.Switch([new() { Id = "load", Title = "Load" }, new() { Id = "machines", Title = "Machines" }], main.Preferences.Machines ? "machines" : "load", id => AsMachines(id == "machines"), "What is shown of each server");

    /// <summary>What the servers are made of, to look up and to take along, instead of how they are.</summary>
    private bool IsMachines => main.Preferences.Machines && main.Model.Has("inventory");

    internal void AsMachines(bool now)
    {
        if (main.Preferences.Machines == now) return;
        main.Preferences.Machines = now;
        if (!Script.Active) main.Preferences.Save(); else ShowAs();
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

    private async void SaveTable(object sender, RoutedEventArgs args)
    {
        if (sender is not MenuFlyoutItem { Tag: string format } || main.Model.Client is not { } client) return;
        var picker = new Microsoft.Windows.Storage.Pickers.FileSavePicker(main.AppWindow.Id) { SuggestedFileName = "servers", DefaultFileExtension = $".{format}" };
        picker.FileTypeChoices.Add(format == "csv" ? "Table" : "JSON", [$".{format}"]);
        if (await picker.PickSaveFileAsync() is not { Path: var file }) return;
        main.Model.Attempt(async () => await File.WriteAllBytesAsync(file, await client.MachinesFile(format)), $"Saved as {Path.GetFileName(file)}");
    }

    /// <summary>What the page is asked for to show only those that need somebody.</summary>
    public const string Problems = ":problems";
    public FrameworkElement Details => picked;
    public bool Land() => IsMachines ? Machines.Enter() : Table.Land();
    /// <summary>For the pictures.</summary>
    internal ServerTable Servers => Table;
    internal void Filter(string words, int which = 0) => (Words.Text, Which.SelectedItem) = (words, Which.Items[which]);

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
            Which.SelectedItem = Which.Items[wanted == Problems ? 1 : 0];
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
        if (args.PropertyName is nameof(AppModel.Marked) or nameof(AppModel.Servers) or nameof(AppModel.Insights) or nameof(AppModel.Past)) picked.Show();
    }

    private void FeaturesChanged(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName == "inventory" && IsMachines) Show(); }
    private void JobsChanged(object? sender, PropertyChangedEventArgs args) => Show();

    private void Show()
    {
        var model = main.Model;
        var all = model.In(group);
        List<Server> problems = [.. all.Where(s => s.Health is Health.Offline or Health.Attention || model.Insight(s.Name) is not null)], behind = [.. all.Where(s => UpdateRow.Of(s, model.Jobs.Runs).Count > 0)];
        foreach (var (i, (name, count)) in new[] { ("All", all.Count), ("Problems", problems.Count), ("Updates", behind.Count) }.Index()) Which.Items[i].Text = $"{name} {count}";
        IReadOnlyList<Server> shown = Which.Items.IndexOf(Which.SelectedItem) switch { 1 => problems, 2 => behind, _ => all };
        var words = Words.Text.Split(' ', StringSplitOptions.RemoveEmptyEntries);
        if (words.Length > 0) shown = [.. shown.Where(s => Array.TrueForAll(words, w => $"{s.Name} {s.Doing} {s.Platform} {s.Group}".Contains(w, StringComparison.CurrentCultureIgnoreCase)))];
        static Visibility See(bool yes) => yes ? Visibility.Visible : Visibility.Collapsed;
        (Machines.Visibility, SaveButton.Visibility, Table.Visibility, ColumnsButton.Visibility, As.Visibility) = (See(IsMachines), See(IsMachines), See(!IsMachines), See(!IsMachines), See(model.Has("inventory")));
        if (IsMachines) ShowMachines(shown); else Table.Show(shown, inGroups: group is null);
    }

    /// <summary>Puts the cursor into the filter.</summary>
    public void Find() { Words.Focus(FocusState.Programmatic); Words.SelectAll(); }

    private void Typed(object sender, TextChangedEventArgs args) { if (!changing) Show(); }
    private void Chosen(SelectorBar sender, SelectorBarSelectionChangedEventArgs args) { if (!changing && IsLoaded) Show(); }

    /// <summary>Down goes on into the list, Escape clears the filter.</summary>
    private void WordsKey(object sender, KeyRoutedEventArgs args)
    {
        if (args.Key == VirtualKey.Escape && Words.Text.Length > 0) Words.Text = "";
        else if (args.Key is VirtualKey.Down or VirtualKey.Enter) { if (IsMachines) Machines.Enter(); else Table.Enter(); }
        else return;
        args.Handled = true;
    }

    private void ChooseColumns(object sender, RoutedEventArgs args)
    {
        var menu = new MenuFlyout();
        foreach (var column in Table.Columns.All.Where(c => c.Id != "name"))
        {
            var item = new ToggleMenuFlyoutItem { Text = column.Title, IsChecked = column.IsWanted };
            item.Click += (_, _) => Table.Want(column.Id, item.IsChecked);
            menu.Items.Add(item);
        }
        menu.ShowAt(ColumnsButton);
    }
}

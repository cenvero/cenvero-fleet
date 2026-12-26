// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Navigation;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>All servers, or those of a group, to look through: with a filter, in the order of any column, and with the details of what is picked beside them.</summary>
public sealed partial class ServersPage : Page, IPlace
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly ServerDetails picked = new();
    private string? group, wanted;
    private bool changing;

    public ServersPage()
    {
        InitializeComponent();
        NavigationCacheMode = NavigationCacheMode.Enabled;
        Table.Above = null;
        Table.Empty = "No server fits";
        Which.SelectedItem = Which.Items[0];
        Motion.Follow(Which);
    }

    /// <summary>What the page is asked for to show only those that need somebody.</summary>
    public const string Problems = ":problems";
    public FrameworkElement Details => picked;
    public UIElement? Tools => null;
    public bool Land() => Table.Land();
    /// <summary>For the pictures.</summary>
    internal ServerTable Servers => Table;
    internal void Filter(string words, int which = 0) => (Words.Text, Which.SelectedItem) = (words, Which.Items[which]);

    /// <summary>The name of a group, "problems" for all that need somebody, or nothing for all.</summary>
    protected override void OnNavigatedTo(NavigationEventArgs args)
    {
        var wanted = args.Parameter as string;
        main.Model.PropertyChanged += Changed;
        main.Model.Jobs.PropertyChanged += JobsChanged;
        if (args.NavigationMode == NavigationMode.New || wanted != this.wanted)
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

    protected override void OnNavigatedFrom(NavigationEventArgs args)
    {
        main.Model.PropertyChanged -= Changed;
        main.Model.Jobs.PropertyChanged -= JobsChanged;
    }

    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        if (args.PropertyName is nameof(AppModel.Servers) or nameof(AppModel.Insights)) Show();
        if (args.PropertyName is nameof(AppModel.Marked) or nameof(AppModel.Servers) or nameof(AppModel.Insights) or nameof(AppModel.Past)) picked.Show();
    }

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
        Table.Show(shown, inGroups: group is null);
    }

    /// <summary>Puts the cursor into the filter.</summary>
    public void Find() { Words.Focus(FocusState.Programmatic); Words.SelectAll(); }

    private void Typed(object sender, TextChangedEventArgs args) { if (!changing) Show(); }
    private void Chosen(SelectorBar sender, SelectorBarSelectionChangedEventArgs args) { if (!changing && IsLoaded) Show(); }

    /// <summary>Down goes on into the list, Escape clears the filter.</summary>
    private void WordsKey(object sender, KeyRoutedEventArgs args)
    {
        if (args.Key == VirtualKey.Escape && Words.Text.Length > 0) Words.Text = "";
        else if (args.Key is VirtualKey.Down or VirtualKey.Enter) Table.Enter();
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

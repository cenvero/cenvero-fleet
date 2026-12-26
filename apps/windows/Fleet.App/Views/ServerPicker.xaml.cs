// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Views;

/// <summary>A button that opens a list of all servers to choose some of.</summary>
public sealed partial class ServerPicker : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private bool filling;

    public ServerPicker()
    {
        InitializeComponent();
        Controls.Spoken.Follow(List);
    }

    public event Action<IReadOnlyList<string>>? Chosen;
    /// <summary>What is chosen when the list opens.</summary>
    public IReadOnlyCollection<string> Now { get; set { field = value; Show(); } } = [];
    /// <summary>A quieter second line, such as in which order.</summary>
    public string More { get; set { field = value; Show(); } } = "";

    private void Show()
    {
        AutomationProperties.SetName(Button, Now.Count == 0 ? Words : $"On {Words}");
        if (More.Length == 0) { Button.Content = Words; return; }
        Button.Content = new StackPanel { Spacing = 2, Children = { new TextBlock { Text = Words, Style = Controls.Paint.Style("RowName") }, new TextBlock { Text = More, Style = Controls.Paint.Style("Reading") } } };
    }

    /// <summary>All, a whole group, or how many.</summary>
    private string Words
    {
        get
        {
            var servers = main.Model.Servers;
            if (Now.Count == 0) return "Choose servers";
            if (Now.Count == 1) return Now.First();
            if (Now.Count == servers.Count) return "All servers";
            return main.Model.Groups.FirstOrDefault(g => main.Model.In(g) is var group && group.Count == Now.Count && group.All(s => Now.Contains(s.Name))) ?? $"{Now.Count} servers";
        }
    }

    private void Open(object? sender, object args)
    {
        filling = true;
        List.ItemsSource = main.Model.Servers;
        var before = Now;
        foreach (var server in main.Model.Servers) if (before.Contains(server.Name)) List.SelectedItems.Add(server);
        filling = false;
        Groups.Children.Clear();
        foreach (var group in main.Model.Groups)
        {
            var chip = new Button { Content = group, Style = Controls.Paint.Style("ChipButton") };
            chip.Click += (_, _) => { List.SelectedItems.Clear(); foreach (var server in main.Model.In(group)) List.SelectedItems.Add(server); };
            Groups.Children.Add(chip);
        }
    }

    private void Choose(object sender, SelectionChangedEventArgs args)
    {
        if (filling) return;
        Now = [.. List.SelectedItems.OfType<Server>().Select(s => s.Name)];
        Chosen?.Invoke([.. Now]);
    }

    private void All(object sender, RoutedEventArgs args) => List.SelectAll();
    private void None(object sender, RoutedEventArgs args) => List.SelectedItems.Clear();
}

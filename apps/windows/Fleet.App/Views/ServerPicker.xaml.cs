// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Views;

/// <summary>A button that opens a list of all servers to choose some of.</summary>
public sealed partial class ServerPicker : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private bool filling;

    public ServerPicker() => InitializeComponent();

    public event Action<IReadOnlyList<string>>? Chosen;
    /// <summary>What is chosen when the list opens.</summary>
    public IReadOnlyCollection<string> Now { get; set; } = [];
    public string Text { set => Button.Content = value; }

    private void Open(object? sender, object args)
    {
        filling = true;
        List.ItemsSource = main.Model.Servers;
        foreach (var server in main.Model.Servers) if (Now.Contains(server.Name)) List.SelectedItems.Add(server);
        filling = false;
    }

    private void Choose(object sender, SelectionChangedEventArgs args)
    {
        if (!filling) Chosen?.Invoke([.. List.SelectedItems.OfType<Server>().Select(s => s.Name)]);
    }

    private void All(object sender, RoutedEventArgs args) => List.SelectAll();
    private void None(object sender, RoutedEventArgs args) => List.SelectedItems.Clear();
}

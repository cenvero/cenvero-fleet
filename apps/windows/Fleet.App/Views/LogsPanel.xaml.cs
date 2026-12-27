// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Collections.ObjectModel;
using Microsoft.UI.Input;
using Microsoft.UI.Xaml.Input;
using Windows.ApplicationModel.DataTransfer;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>The log of a service, as it is written.</summary>
public sealed partial class LogsPanel : UserControl
{
    private const int Most = 5000;
    private readonly MainWindow main = MainWindow.Current;
    private readonly ObservableCollection<string> lines = [];
    private readonly string server;
    private readonly CancellationToken left;
    private CancellationTokenSource following = new();

    /// <summary>Which log to begin with, when something else has led here.</summary>
    private string? wanted;

    public LogsPanel(string server, CancellationToken left, string? unit)
    {
        (this.server, this.left, wanted) = (server, left, unit);
        InitializeComponent();
        Controls.Spoken.Follow(Lines);
        Lines.ItemsSource = lines;
        Start();
    }

    private async void Start()
    {
        IEnumerable<Api.Service> services = Demo.Services(server);
        if (main.Model.Client is { } client)
        {
            try { services = (await client.Services(server, left)).Items; }
            catch (OperationCanceledException) { return; }
            catch (FleetError problem) { Fail(problem.Message); return; }
        }
        foreach (var service in services.OrderBy(s => !Known.Matters(s)).ThenBy(s => !s.IsRunning && !s.Failed).ThenBy(s => s.Title, StringComparer.CurrentCultureIgnoreCase)) Units.Items.Add(new ComboBoxItem { Content = service.Title, Tag = service.Name });
        if (Units.Items.Count > 0) Units.SelectedItem = Units.Items.FirstOrDefault(i => wanted is not null && ((ComboBoxItem)i).Tag as string == wanted) ?? Units.Items.FirstOrDefault(i => main.Model.IsDemo && i is ComboBoxItem { Content: "postgresql" }) ?? Units.Items[0]; else Fail($"{server} did not name any services.");
    }

    /// <summary>Shows the log of a service, now or as soon as the services are known.</summary>
    public void Choose(string unit)
    {
        wanted = unit;
        if (Units.Items.FirstOrDefault(i => (i as ComboBoxItem)?.Tag as string == unit) is { } item) Units.SelectedItem = item;
    }

    private void Fail(string why)
    {
        (Why.Text, Nothing.Visibility, Live.Visibility) = (why, Visibility.Visible, Visibility.Collapsed);
    }

    private async void Choose(object sender, SelectionChangedEventArgs args)
    {
        if (Units.SelectedItem is not ComboBoxItem { Tag: string unit }) return;
        await following.CancelAsync();
        following = CancellationTokenSource.CreateLinkedTokenSource(left);
        var stop = following.Token;
        lines.Clear();
        (Nothing.Visibility, Live.Visibility) = (Visibility.Collapsed, Visibility.Visible);
        if (main.Model.Client is not { } client)
        {
            foreach (var line in Demo.LastLines.Split('\n')) lines.Add(line);
            return;
        }
        try
        {
            await foreach (var item in client.Stream("/api/app/logs/stream", stop, ("server", server), ("unit", unit), ("lines", "300")))
            {
                if (stop.IsCancellationRequested) return; // another service was chosen
                if (item.Event == "lines" && Json.Try(item.Data, Json.Default.LogLines) is { } part)
                {
                    if (part.Dropped > 0) lines.Add($"({part.Dropped} lines were left out: they came too fast)");
                    foreach (var line in part.Lines) lines.Add(line);
                    while (lines.Count > Most) lines.RemoveAt(0);
                }
                else if (item.Event == "end" && Json.Try(item.Data, Json.Default.LogEnd)?.Error is { } error)
                {
                    if (lines.Count == 0) Fail(error.Message); else lines.Add(error.Message);
                }
            }
            Live.Visibility = Visibility.Collapsed;
        }
        catch (OperationCanceledException) { /* another service, or the page was left */ }
        catch (FleetError) when (stop.IsCancellationRequested) { /* the same */ }
        catch (FleetError problem) when (!stop.IsCancellationRequested) { if (lines.Count == 0) Fail(problem.Message); else { lines.Add(problem.Message); Live.Visibility = Visibility.Collapsed; } }
    }

    private void Key(object sender, KeyRoutedEventArgs args)
    {
        if (args.Key != VirtualKey.C || !InputKeyboardSource.GetKeyStateForCurrentThread(VirtualKey.Control).HasFlag(global::Windows.UI.Core.CoreVirtualKeyStates.Down)) return;
        Copy(sender, args);
        args.Handled = true;
    }

    /// <summary>The menu is about the line the pointer is on, unless it is one of those that are chosen.</summary>
    private void ShowMenu(UIElement sender, ContextRequestedEventArgs args)
    {
        if (Controls.Spoken.Row(args.OriginalSource) is { IsSelected: false } line) Lines.SelectedIndex = Lines.IndexFromContainer(line);
        if (Lines.SelectedItems.Count == 0) return;
        var copy = new MenuFlyoutItem { Text = "Copy", Icon = new FontIcon { Glyph = "\uE8C8" }, KeyboardAcceleratorTextOverride = "Ctrl+C" };
        copy.Click += Copy;
        Controls.Bars.Open(new MenuFlyout { Items = { copy } }, Lines, args);
    }

    private void Copy(object sender, RoutedEventArgs args)
    {
        // In the order of the log, not of the clicks.
        List<int> chosen = [.. Lines.SelectedRanges.SelectMany(r => Enumerable.Range(r.FirstIndex, (int)r.Length)).Order()];
        if (chosen.Count == 0) return;
        var text = new DataPackage();
        text.SetText(string.Join(Environment.NewLine, chosen.Select(i => lines[i])));
        Clipboard.SetContent(text);
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Microsoft.UI.Xaml.Controls.Primitives;
using Microsoft.UI.Xaml.Media.Animation;
using Microsoft.UI.Xaml.Navigation;
using Windows.System.Power;

namespace Fleet.App.Views;

/// <summary>All servers, or those of one group.</summary>
public sealed partial class FleetPage : Page, Controls.IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private string? group;

    public FleetPage()
    {
        InitializeComponent();
        NavigationCacheMode = NavigationCacheMode.Enabled;
        Units.Act = main.Act;
        Units.Marked += main.Model.Mark;
        Units.MenuWanted += (server, unit, at) =>
        {
            var menu = ServerMenu.For(main, main.Model.With(server));
            if (at is { } point) menu.ShowAt(unit, new FlyoutShowOptions { Position = point }); else menu.ShowAt((FrameworkElement)unit);
        };
        Units.AllWanted += Show;
        Units.LinesWanted += lines => { main.Preferences.Lines = lines; main.Preferences.Save(); Show(); };
        Units.Opened += (server, unit) =>
        {
            // The tile grows into the top of the next page.
            if (unit is not null && Controls.Paint.Moves) ConnectedAnimationService.GetForCurrentView().PrepareToAnimate("unit", unit).Configuration = new DirectConnectedAnimationConfiguration();
            main.Open(server);
        };
    }

    public void Redraw() { if (IsLoaded) Show(); }

    protected override void OnNavigatedTo(NavigationEventArgs args)
    {
        group = args.Parameter as string;
        main.Model.PropertyChanged += Changed;
        main.ActiveChanged += Pause;
        PowerManager.EnergySaverStatusChanged += PowerChanged;
        Pause(main.IsActive);
        Show();
    }

    protected override void OnNavigatedFrom(NavigationEventArgs args)
    {
        main.Model.PropertyChanged -= Changed;
        main.ActiveChanged -= Pause;
        PowerManager.EnergySaverStatusChanged -= PowerChanged;
    }

    /// <summary>No moving lights while nobody looks or the computer saves energy.</summary>
    private void Pause(bool active) => Units.Running = active && PowerManager.EnergySaverStatus != EnergySaverStatus.On;
    private void PowerChanged(object? sender, object args) => DispatcherQueue.TryEnqueue(() => Pause(main.IsActive));
    private void AddServer(object sender, RoutedEventArgs args) => main.AddServer();

    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        if (args.PropertyName is nameof(AppModel.Servers) or nameof(AppModel.Insights)) Show();
        if (args.PropertyName is nameof(AppModel.Marked)) ShowMarked();
    }

    private void Show()
    {
        var model = main.Model;
        var servers = model.In(group);
        Units.Say(model.Headline(group));
        ShowGeneral([.. model.Insights.Where(i => i.Server.Length == 0)]);
        Units.Show(servers, model.About(servers), main.Preferences.Lines ?? servers.Count > Controls.Gallery.ManyServers);
        Empty.Visibility = servers.Count > 0 ? Visibility.Collapsed : Visibility.Visible;
        ShowMarked();
    }

    /// <summary>What can be done with the marked servers.</summary>
    private void ShowMarked()
    {
        var marked = main.Model.Marked;
        Units.Mark(marked);
        MarkedBar.Visibility = marked.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        MarkedText.Text = marked.Count == 1 ? marked.First() : $"{marked.Count} servers";
        foreach (var (button, job) in new[] { (InstallButton, "install-updates"), (ServiceButton, "service"), (RestartButton, "restart") })
            button.Visibility = main.Model.Jobs.Can(job, marked) ? Visibility.Visible : Visibility.Collapsed;
        // The last units must not be hidden below the bar.
        Under.Height = marked.Count > 0 ? 64 : 0;
    }

    private List<string> MarkedServers => [.. main.Model.Marked];
    private void InstallMarked(object sender, RoutedEventArgs args) => main.Model.Jobs.Ask("install-updates", MarkedServers);
    private void RestartServices(object sender, RoutedEventArgs args) => main.Model.Jobs.Ask("service", MarkedServers, ("action", "restart"));
    private void RestartMarked(object sender, RoutedEventArgs args) => main.Model.Jobs.Ask("restart", MarkedServers);
    private void MoreForMarked(object sender, RoutedEventArgs args) => ServerMenu.For(main, MarkedServers).ShowAt(MoreMarked);
    private void MarkNone(object sender, RoutedEventArgs args) => main.Model.Mark([]);

    /// <summary>Something about the fleet itself, such as an update or a request.</summary>
    private void ShowGeneral(List<Insight> insights)
    {
        Units.General.Visibility = insights.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        if (Units.General.Tag is List<Insight> before && before.Select(i => (i.Id, i.Title, i.Detail)).SequenceEqual(insights.Select(i => (i.Id, i.Title, i.Detail)))) return;
        Units.General.Tag = insights;
        Units.General.Children.Clear();
        foreach (var insight in insights) Units.General.Children.Add(new NoteBar(insight, main.Act, insight.Steps));
    }
}

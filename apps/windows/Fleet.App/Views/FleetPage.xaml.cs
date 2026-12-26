// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Microsoft.UI.Xaml.Media.Animation;
using Microsoft.UI.Xaml.Navigation;
using Windows.System.Power;

namespace Fleet.App.Views;

/// <summary>All servers, or those of one group.</summary>
public sealed partial class FleetPage : Page
{
    private readonly MainWindow main = MainWindow.Current;
    private string? group;

    public FleetPage()
    {
        InitializeComponent();
        NavigationCacheMode = NavigationCacheMode.Enabled;
        Units.Act = main.Act;
        Units.Opened += (server, unit) =>
        {
            // The unit grows into the top of the next page.
            if (unit is not null && Controls.Paint.Moves) ConnectedAnimationService.GetForCurrentView().PrepareToAnimate("unit", unit).Configuration = new DirectConnectedAnimationConfiguration();
            main.Open(server);
        };
    }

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
    }

    private void Show()
    {
        var model = main.Model;
        var servers = model.In(group);
        Header.Say(model.Headline(group));
        Units.Show(servers, model.About(servers));
        (Units.Visibility, Empty.Visibility) = servers.Count > 0 ? (Visibility.Visible, Visibility.Collapsed) : (Visibility.Collapsed, Visibility.Visible);
        ShowGeneral([.. model.Insights.Where(i => i.Server.Length == 0)]);
    }

    /// <summary>Something about the fleet itself, such as an update or a request.</summary>
    private void ShowGeneral(List<Insight> insights)
    {
        General.Visibility = insights.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        if (General.Tag is List<Insight> before && before.Select(i => (i.Id, i.Title, i.Detail)).SequenceEqual(insights.Select(i => (i.Id, i.Title, i.Detail)))) return;
        General.Tag = insights;
        General.Children.Clear();
        foreach (var insight in insights) General.Children.Add(new NoteBar(insight, main.Act, insight.Steps));
    }
}

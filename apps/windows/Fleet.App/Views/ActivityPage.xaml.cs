// SPDX-License-Identifier: AGPL-3.0-or-later

using System.ComponentModel;
using Microsoft.UI.Xaml.Navigation;

namespace Fleet.App.Views;

public sealed partial class EventRow(Activity activity, string at, bool showServer, Action<string> open)
{
    public string At => at;
    public string Title => activity.Title;
    public string Detail => activity.Detail;
    public string Server => activity.Server ?? "";
    public bool HasServer => showServer && activity.Server is { } server && !activity.Title.Contains(server, StringComparison.Ordinal);
    public Style TitleLook => Controls.Paint.Style(activity.IsTrouble ? "ReadingAlarm" : "ReadingStrong");
    public void Open() => open(Server);
}

/// <summary>The last hours of every server on one time line.</summary>
public sealed partial class ActivityPage : Page
{
    private const double Reach = 0.03;
    private readonly MainWindow main = MainWindow.Current;
    private double? focus;
    private string? quiet;

    public ActivityPage()
    {
        InitializeComponent();
        NavigationCacheMode = NavigationCacheMode.Enabled;
        Line.FocusMoved += to => { focus = to; Tell(to); };
        for (var i = 0; i < 5; i++) Shades.Children.Add(new Border { Width = 14, Height = 14, CornerRadius = new CornerRadius(3), Background = new Microsoft.UI.Xaml.Media.SolidColorBrush(Controls.Timeline.Heat(i / 5.0 + 0.1)) });
        Spans.SelectedItem = Spans.Items.First(i => (string)i.Tag == $"{main.Model.Hours}");
    }

    protected override void OnNavigatedTo(NavigationEventArgs args)
    {
        main.Model.PropertyChanged += Changed;
        Show();
    }

    protected override void OnNavigatedFrom(NavigationEventArgs args) => main.Model.PropertyChanged -= Changed;

    private void Changed(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName == nameof(AppModel.Past)) Show(); }

    private void ChooseSpan(SelectorBar sender, SelectorBarSelectionChangedEventArgs args)
    {
        var hours = int.Parse((string)sender.SelectedItem.Tag, null);
        if (hours == main.Model.Hours) return;
        focus = null;
        main.Model.ShowHours(hours);
    }

    private void Show()
    {
        var past = main.Model.Past;
        Header.Say(Wording.Story(past));
        var at = focus ?? past.Start;
        Line.Show(past, main.Model.Hours, at);
        Tell(at);
    }

    /// <summary>What happened inside the frame.</summary>
    private void Tell(double at)
    {
        var past = main.Model.Past;
        string Time(DateTimeOffset moment) => main.Model.Hours > 24 ? $"{Wording.Day(moment)}, {Wording.Clock(moment)}" : Wording.Clock(moment);
        var events = past.Near(at, Reach);
        Between.Text = $"Between {Time(past.At(at - Reach))} and {Time(past.At(at + Reach))}";
        Events.ItemsSource = events.TakeLast(40).Select(e => new EventRow(e, Time(e.At), !main.Model.IsDemo, main.Open)).ToList();
        Nothing.Visibility = events.Count == 0 ? Visibility.Visible : Visibility.Collapsed;
        quiet = events.LastOrDefault(e => e.Kind == ActivityKind.Offline)?.Server;
        Help.Visibility = quiet is null ? Visibility.Collapsed : Visibility.Visible;
        OpenButton.Content = $"Open {quiet}";
        LastLines.Visibility = main.Model.IsDemo && quiet is not null ? Visibility.Visible : Visibility.Collapsed;
        LinesText.Text = Demo.LastLines;
    }

    private void Reconnect(object sender, RoutedEventArgs args) { if (quiet is { } server) main.Model.Reconnect(server); }
    private void Open(object sender, RoutedEventArgs args) { if (quiet is { } server) main.Open(server); }
}

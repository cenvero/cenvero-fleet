// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Xaml.Navigation;

namespace Fleet.App.Views;

/// <summary>One server and its updates.</summary>
public sealed partial class UpdateLine(UpdateRow row, bool isFirst, Action<string, string> ask)
{
    public string Name => row.Server.Name;
    public string Platform => row.Server.Platform;
    /// <summary>What is most important about them, in a sentence.</summary>
    public string Words => NeedsRestart && row.Count > 0 ? $"{(row.Security > 0 ? $"{row.Security} for security. " : "")}It needs a restart to finish the last ones." : row.Words;
    public Style WordsLook => Controls.Paint.Style(row.Newest?.IsBad == true ? "ReadingAlarm" : "Reading");
    public Thickness Edge => new(0, isFirst ? 0 : 1, 0, 0);
    public string Number => row.Count switch { 0 => "–", > 999 => "999+", var n => $"{n}" };
    public Microsoft.UI.Xaml.Media.Brush Ink => Controls.Paint.Brush(row.Security > 0 || row.Newest?.IsBad == true ? "InkRed" : row.Count > 0 ? "InkSign" : "InkText3");
    public bool NeedsRestart => row.NeedsRestart;
    public bool CanInstall => row.Count > 0 && !row.IsInstalling;
    public bool IsBusy => row.Newest?.State == JobState.Running;
    public double Share => Wording.Share(row.Newest?.Summary) ?? 0;
    public bool IsVague => IsBusy && Wording.Share(row.Newest?.Summary) is null;
    public string InstallName => $"Install the updates of {Name}";
    public string RestartName => $"Restart {Name} to finish its updates";
    public void Install() => ask("install-updates", Name);
    public void Restart() => ask("restart", Name);
}

/// <summary>Which servers have updates, and the button that installs them.</summary>
public sealed partial class UpdatesPage : Page
{
    private readonly MainWindow main = MainWindow.Current;
    private List<string> behind = [];

    public UpdatesPage() => InitializeComponent();

    protected override void OnNavigatedTo(NavigationEventArgs args)
    {
        main.Model.PropertyChanged += Changed;
        main.Model.Jobs.PropertyChanged += Changed;
        Show();
    }

    protected override void OnNavigatedFrom(NavigationEventArgs args)
    {
        main.Model.PropertyChanged -= Changed;
        main.Model.Jobs.PropertyChanged -= Changed;
    }

    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args) { if (sender is JobCenter || args.PropertyName == nameof(AppModel.Servers)) Show(); }

    private void Show()
    {
        var (model, jobs) = (main.Model, main.Model.Jobs);
        var last = jobs.Last("check-updates");
        var known = jobs.Offer("check-updates") is not null;
        Rows.Visibility = Buttons.Visibility = last is null || !known ? Visibility.Collapsed : Visibility.Visible;
        FirstButton.Visibility = known && last is null ? Visibility.Visible : Visibility.Collapsed;
        FirstButton.IsEnabled = model.Servers.Count > 0;
        if (!known) { Header.Say(("Updates need a newer Fleet", "Update the Fleet controller in Settings, and they show up here.")); return; }
        if (last is null) { Header.Say(("Which servers have updates?", "Fleet asks each of them. Nothing is installed until you say so.")); return; }

        List<UpdateRow> rows = [.. model.Servers.Select(s => UpdateRow.Of(s, jobs.Runs)).OrderByDescending(r => r.Security).ThenByDescending(r => r.Count).ThenBy(r => r.Server.Name, StringComparer.OrdinalIgnoreCase)];
        behind = [.. rows.Where(r => r.Count > 0).Select(r => r.Server.Name)];
        var title = behind.Count switch
        {
            0 => last.IsOver ? "Everything is up to date" : "Looking for updates",
            1 => "One server has updates",
            var n => $"{Wording.Spelled(n)} servers have updates",
        };
        Header.Say((title, last.IsOver ? $"Looked {Wording.Ago(last.StartedAt, model.Now)}" : $"Asking {(last.Total == 1 ? "one server" : $"{last.Total} servers")}"));
        AgainButton.IsEnabled = last.IsOver;
        AllButton.Visibility = behind.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        // What is fine is one line; what is not has a row.
        var fine = rows.Where(r => r.Count == 0 && !r.NeedsRestart && r.Newest is { State: JobState.Done }).ToList();
        List.ItemsSource = rows.Except(fine).Select((r, i) => new UpdateLine(r, i == 0, (job, server) => jobs.Ask(job, [server]))).ToList();
        RestButton.Visibility = fine.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        RestText.Text = fine.Count == 1 ? "One server is up to date" : $"{Wording.Spelled(fine.Count)} servers are up to date";
        AutomationProperties.SetName(RestButton, RestText.Text);
        Rest.Children.Clear();
        foreach (var row in fine) Rest.Children.Add(new TextBlock { Text = $"{row.Server.Name}, {row.Server.Platform}", Style = Controls.Paint.Style("Reading"), Margin = new Thickness(0, 7, 0, 7) });
        if (fine.Count == 0) Rest.Visibility = Visibility.Collapsed;
    }

    private void ShowRest(object sender, RoutedEventArgs args) => Rest.Visibility = Rest.Visibility == Visibility.Visible ? Visibility.Collapsed : Visibility.Visible;
    private void Look(object sender, RoutedEventArgs args) => main.LookForUpdates();
    private void InstallAll(object sender, RoutedEventArgs args) => main.Model.Jobs.Ask("install-updates", behind);
}

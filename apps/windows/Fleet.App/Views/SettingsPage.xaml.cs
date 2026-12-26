// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Views;

/// <summary>Fleet's own update, apart from what concerns this app.</summary>
public sealed partial class SettingsPage : Page
{
    private readonly MainWindow main = MainWindow.Current;
    private bool ready, updating;

    public SettingsPage()
    {
        InitializeComponent();
        var preferences = main.Preferences;
        Theme.SelectedItem = Theme.Items.OfType<ComboBoxItem>().FirstOrDefault(i => (string)i.Tag == preferences.Theme) ?? Theme.Items[0];
        (Notify.IsOn, Tray.IsOn) = (preferences.Notify, preferences.StayInTray);
        AppTitle.Text = $"Version {Updater.Current}";
        main.Updater.PropertyChanged += AppChanged;
        main.Model.PropertyChanged += ModelChanged;
        Unloaded += (_, _) =>
        {
            main.Updater.PropertyChanged -= AppChanged;
            main.Model.PropertyChanged -= ModelChanged;
        };
        ShowSteps();
        ShowApp();
        ready = true;
        ShowToggles();
        FleetTitle.Text = main.Model.IsDemo ? "Version 3.0.0" : main.Model.Hello is { } hello ? $"Version {hello.Version.TrimStart('v')}" : "Not connected";
        if (main.Model.IsDemo) FleetText.Text = "Fleet is up to date";
        else Loaded += async (_, _) => await Read(false);
    }

    private void AppChanged(object? sender, System.ComponentModel.PropertyChangedEventArgs args) => ShowApp();

    private void ShowApp()
    {
        var updater = main.Updater;
        AppDetails.Children.Clear();
        if (updater.Details.Length > 0) AppDetails.Children.Add(ServerMenu.Details(updater.Details));
        AppDetails.Visibility = updater.Details.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        AppText.Text = main.Model.IsDemo ? "The app is up to date" : updater.Text;
        AppText.Style = Controls.Paint.Style(updater.Phase == UpdatePhase.Failed ? "QuietAlarm" : "Quiet");
        AppText.Visibility = AppText.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        AppBusy.IsActive = updater.Working;
        AppCheckButton.IsEnabled = !updater.Working;
        AppCheckButton.Visibility = updater.HasNews ? Visibility.Collapsed : Visibility.Visible;
        AppUpdateButton.Visibility = updater.Phase == UpdatePhase.Available ? Visibility.Visible : Visibility.Collapsed;
        AppRestartButton.Visibility = updater.Phase == UpdatePhase.Installed ? Visibility.Visible : Visibility.Collapsed;
    }

    private void CheckApp(object sender, RoutedEventArgs args) => main.Updater.Check();
    private void UpdateApp(object sender, RoutedEventArgs args) => main.Updater.Update();
    private void RestartApp(object sender, RoutedEventArgs args) => main.Restart();

    private async void Check(object sender, RoutedEventArgs args) => await Read(true);

    private async Task Read(bool ask)
    {
        if (main.Model.Client is not { } client || updating) return;
        (Busy.IsActive, CheckButton.IsEnabled) = (true, false);
        try { Show(await client.Updates(ask)); }
        catch (FleetError problem) { FleetText.Text = problem.Message; }
        finally { (Busy.IsActive, CheckButton.IsEnabled) = (false, true); }
    }

    private void Show(Api.Updates updates)
    {
        FleetTitle.Text = $"Version {updates.Current.TrimStart('v')}";
        var checkedAt = updates.CheckedAt is { } at ? $". Checked {Wording.Ago(at, DateTimeOffset.Now)}" : "";
        FleetText.Text = !string.IsNullOrEmpty(updates.Error) ? $"The last check did not work. {Wording.UpdateProblem(updates.Error)}"
            : updates.Available ? $"Version {updates.Latest?.TrimStart('v')} is there{checkedAt}" : $"Fleet is up to date{checkedAt}";
        UpdateButton.Visibility = updates is { Available: true, CanApply: true } ? Visibility.Visible : Visibility.Collapsed;
        // Whoever installed it has to update it, too.
        var managed = updates.Available && !updates.CanApply && !string.IsNullOrEmpty(updates.Command);
        CommandRow.Visibility = managed ? Visibility.Visible : Visibility.Collapsed;
        if (!managed) return;
        CommandText.Text = updates.Command;
        if (!string.IsNullOrEmpty(updates.ManagedBy)) FleetText.Text += $". {updates.ManagedBy} installed it, so update it with this command:";
    }

    private static readonly (string, string)[] Stages = [("download", "Downloading"), ("verify", "Checking both signatures"), ("install", "Installing on this PC"), ("agents", "Updating the agents")];

    private void Update(object sender, RoutedEventArgs args) => main.Model.UpdateFleet();

    /// <summary>The steps of an update of Fleet, also of one that was started elsewhere in the app.</summary>
    private async void ModelChanged(object? sender, System.ComponentModel.PropertyChangedEventArgs args)
    {
        if (args.PropertyName != nameof(AppModel.Updating)) return;
        ShowSteps();
        if (main.Model.Updating is null) await Read(false);
    }

    private void ShowSteps()
    {
        var step = main.Model.Updating;
        if (step is not null && !updating) FleetSteps.Plan(Stages);
        updating = step is not null;
        FleetSteps.Visibility = updating ? Visibility.Visible : Visibility.Collapsed;
        CheckButton.IsEnabled = UpdateButton.IsEnabled = !updating;
        if (step is null) return;
        FleetText.Text = "Updating Fleet and the agents";
        FleetSteps.Show(step.Stage, step.State, step is { Done: int done, Total: int total } ? $"{done} of {total}" : step.Summary);
    }

    private async void ShowNotices(object sender, RoutedEventArgs args) => await main.Read("Licences", Path.Combine(AppContext.BaseDirectory, "ThirdPartyNotices.txt"));

    private void ChooseTheme(object sender, SelectionChangedEventArgs args)
    {
        if (!ready) return;
        main.Preferences.Theme = (string)((ComboBoxItem)Theme.SelectedItem).Tag;
        main.Preferences.Save();
        main.ApplyTheme();
    }

    private void Toggle(object sender, RoutedEventArgs args)
    {
        if (!ready) return;
        (main.Preferences.Notify, main.Preferences.StayInTray) = (Notify.IsOn, Tray.IsOn);
        main.Preferences.Save();
        ShowToggles();
    }

    private void ShowToggles() => (NotifyText.Text, TrayText.Text) = (Notify.IsOn ? "On" : "Off", Tray.IsOn ? "On" : "Off");
}

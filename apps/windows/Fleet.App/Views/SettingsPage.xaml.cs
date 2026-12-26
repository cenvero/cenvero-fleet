// SPDX-License-Identifier: AGPL-3.0-or-later

using System.Reflection;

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
        AppTitle.Text = $"Version {Assembly.GetExecutingAssembly().GetName().Version?.ToString(3)}";
        ready = true;
        ShowToggles();
        FleetTitle.Text = main.Model.IsDemo ? "Version 3.0.0" : main.Model.Hello is { } hello ? $"Version {hello.Version.TrimStart('v')}" : "Not connected";
        if (main.Model.IsDemo) FleetText.Text = "Fleet is up to date";
        else Loaded += async (_, _) => await Read(false);
    }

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
        FleetText.Text = !string.IsNullOrEmpty(updates.Error) ? $"The last check did not work: {updates.Error}"
            : updates.Available ? $"Version {updates.Latest?.TrimStart('v')} is there{checkedAt}" : $"Fleet is up to date{checkedAt}";
        UpdateButton.Visibility = updates is { Available: true, CanApply: true } ? Visibility.Visible : Visibility.Collapsed;
        // Whoever installed it has to update it, too.
        var managed = updates.Available && !updates.CanApply && !string.IsNullOrEmpty(updates.Command);
        CommandRow.Visibility = managed ? Visibility.Visible : Visibility.Collapsed;
        if (!managed) return;
        CommandText.Text = updates.Command;
        if (!string.IsNullOrEmpty(updates.ManagedBy)) FleetText.Text += $". {updates.ManagedBy} installed it, so update it with this command:";
    }

    private async void Update(object sender, RoutedEventArgs args)
    {
        if (main.Model.Client is not { } client) return;
        (updating, Busy.IsActive, CheckButton.IsEnabled, UpdateButton.IsEnabled) = (true, true, false, false);
        FleetText.Text = "Updating Fleet and the agents";
        string? problem = null;
        try
        {
            await main.Model.Finish(await client.ApplyUpdate(), text => { if (text.Split('\n', StringSplitOptions.TrimEntries | StringSplitOptions.RemoveEmptyEntries).LastOrDefault() is { } line) FleetText.Text = line; });
            // The daemon still runs the old release; connecting again restarts it.
            main.Model.Reconnect();
        }
        catch (FleetError failed) { problem = failed.Message; }
        (updating, Busy.IsActive, CheckButton.IsEnabled, UpdateButton.IsEnabled) = (false, false, true, true);
        if (problem is null) await Read(false); else FleetText.Text = problem;
    }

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

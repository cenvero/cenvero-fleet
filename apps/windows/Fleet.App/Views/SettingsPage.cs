// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>Two parts of the settings: how the app looks and what it tells, or the programs with their own updates.</summary>
public sealed partial class SettingsPage : UserControl, IPlace
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly SettingRows all = new();
    private readonly TextBlock fleetText = new() { Style = Paint.Style("Reading"), IsTextSelectionEnabled = true }, fleetVersion = new() { Style = Paint.Style("Reading"), VerticalAlignment = VerticalAlignment.Center }, appText = new() { Style = Paint.Style("Reading"), IsTextSelectionEnabled = true }, size = new() { Style = Paint.Style("Plain"), VerticalAlignment = VerticalAlignment.Center, MinWidth = 44, HorizontalTextAlignment = TextAlignment.Center };
    private readonly ProgressRing busy = new() { Width = 14, Height = 14, MinWidth = 14, MinHeight = 14, IsActive = false }, appBusy = new() { Width = 14, Height = 14, MinWidth = 14, MinHeight = 14, IsActive = false };
    private readonly Button check, update, appCheck, appUpdate, appRestart;
    private readonly StepList steps = new() { Margin = new Thickness(0, 4, 0, 14), Visibility = Visibility.Collapsed };
    private readonly TextBox command = new() { IsReadOnly = true, Margin = new Thickness(0, 0, 0, 12), Visibility = Visibility.Collapsed, FontFamily = (Microsoft.UI.Xaml.Media.FontFamily)Application.Current.Resources["Mono"], FontSize = 12.5 };
    private readonly StackPanel appDetails = new() { Margin = new Thickness(0, 0, 0, 12), Visibility = Visibility.Collapsed };
    private readonly bool isUpdates;
    private bool updating;

    public SettingsPage(bool isUpdates)
    {
        this.isUpdates = isUpdates;
        var preferences = main.Preferences;
        check = Pane.Act("Check now", null, () => _ = Read(true));
        update = Pane.Act("Update Fleet", null, main.Model.UpdateFleet, "AccentButton");
        appCheck = Pane.Act("Check now", null, main.Updater.Check);
        appUpdate = Pane.Act("Update the app", null, main.Updater.Update, "AccentButton");
        appRestart = Pane.Act("Restart now", null, main.Restart, "AccentButton");
        update.Visibility = Visibility.Collapsed;
        AutomationProperties.SetName(command, "Command that updates Fleet");
        AutomationProperties.SetLiveSetting(appText, Microsoft.UI.Xaml.Automation.Peers.AutomationLiveSetting.Polite);

        if (isUpdates) ShowPrograms(); else ShowHabits(preferences);
        Content = all.Page();
        if (!isUpdates) return;
        main.Updater.PropertyChanged += (_, _) => ShowApp();
        main.Model.PropertyChanged += ModelChanged;
        ShowApp();
    }

    private void ShowHabits(Preferences preferences)
    {
        Section("Appearance");
        Row("Colors", "Light, dark, or as Windows has them", Fields.List([new() { Id = "system", Title = "As Windows" }, new() { Id = "light", Title = "Light" }, new() { Id = "dark", Title = "Dark" }], preferences.Theme, theme => { preferences.Theme = theme; Keep(); main.ApplyTheme(); }, "Colors"));
        Row("Text size", "Everything in the window grows with it. Ctrl and + or − do the same", new StackPanel { Orientation = Orientation.Horizontal, Spacing = 6, Children = { Pane.Act("Smaller", null, () => Zoom(-1)), size, Pane.Act("Larger", null, () => Zoom(1)), Pane.Act("Actual size", null, () => Zoom(0), "BareButton") } });
        Row("Details beside lists", "What is picked in a list is explained beside it", Toggle("Details beside lists", preferences.Details, on => { if (on != preferences.Details) main.ShowDetails(on); }));

        Section("While you do something else");
        Row("Tell me when a server needs me", "With a notification, while this window is not in front", Toggle("Tell me when a server needs me", preferences.Notify, on => { preferences.Notify = on; Keep(); }));
        Row("Stay in the notification area", "When the window is closed, the app keeps watching from there", Toggle("Stay in the notification area", preferences.StayInTray, on => { preferences.StayInTray = on; Keep(); }));
    }

    private void ShowPrograms()
    {
        Section("Fleet");
        Row("Fleet controller", null, new StackPanel { Orientation = Orientation.Horizontal, Spacing = 10, Children = { busy, fleetVersion, check, update } }, fleetText);
        all.Children.Add(steps);
        all.Children.Add(command);
        Note("Does the work on this PC and connects to your servers. It updates itself and the agents on them, separately from this app");

        Section("This app");
        Row("Fleet for Windows", null, new StackPanel { Orientation = Orientation.Horizontal, Spacing = 10, Children = { appBusy, new TextBlock { Text = $"Version {Updater.Current}", Style = Paint.Style("Reading"), VerticalAlignment = VerticalAlignment.Center }, appCheck, appUpdate, appRestart } }, appText);
        all.Children.Add(appDetails);
        Row("Licences of the parts it is made with", "The app itself is free software under the GNU AGPL 3.0 or later", Pane.Act("Show", null, async () => await main.Read("Licences", System.IO.Path.Combine(AppContext.BaseDirectory, "ThirdPartyNotices.txt"))));
        all.Children.Add(new RoundRows());
    }

    public void Come(object? what, bool isNew)
    {
        size.Text = main.Preferences.Zoom.Percent();
        if (!isUpdates) return;
        if (main.Model.IsDemo) (fleetVersion.Text, fleetText.Text) = ("Version 3.0.0", "Up to date");
        else
        {
            fleetVersion.Text = main.Model.Hello is { } hello ? $"Version {hello.Version.TrimStart('v')}" : "Not connected";
            _ = Read(false);
        }
        ShowSteps();
        ShowApp();
    }

    public void Leave() { }

    // The rows

    private void Section(string title) => all.Section(title);
    private void Note(string text) => all.Remark(text);
    private void Row(string title, string? about, FrameworkElement control, TextBlock? living = null) => all.Row(title, about, control, living);
    private static ToggleSwitch Toggle(string name, bool now, Action<bool> set) => SettingRows.Toggle(name, now, set);

    private void Keep() { if (!Script.Active) main.Preferences.Save(); }
    private void Zoom(int by) { main.Zoom(by); size.Text = main.Preferences.Zoom.Percent(); }

    // Fleet

    private async Task Read(bool ask)
    {
        if (main.Model.Client is not { } client || updating) return;
        (busy.IsActive, check.IsEnabled) = (true, false);
        try { Show(await client.Updates(ask)); }
        catch (FleetError problem) { fleetText.Text = problem.Message; }
        finally { (busy.IsActive, check.IsEnabled) = (false, true); }
    }

    private void Show(Api.Updates updates)
    {
        fleetVersion.Text = $"Version {updates.Current.TrimStart('v')}";
        var checkedAt = updates.CheckedAt is { } at ? $", checked {Wording.Ago(at, DateTimeOffset.Now)}" : "";
        fleetText.Text = !string.IsNullOrEmpty(updates.Error) ? $"The last check did not work. {Wording.UpdateProblem(updates.Error)}"
            : updates.Available ? $"Version {updates.Latest?.TrimStart('v')} is there{checkedAt}" : $"Up to date{checkedAt}";
        update.Visibility = updates is { Available: true, CanApply: true } ? Visibility.Visible : Visibility.Collapsed;
        // Whoever installed it has to update it, too.
        var managed = updates.Available && !updates.CanApply && !string.IsNullOrEmpty(updates.Command);
        command.Visibility = managed ? Visibility.Visible : Visibility.Collapsed;
        if (!managed) return;
        command.Text = updates.Command;
        if (!string.IsNullOrEmpty(updates.ManagedBy)) fleetText.Text += $". {updates.ManagedBy} installed it, so update it with this command:";
    }

    private static readonly (string, string)[] Stages = [("download", "Downloading"), ("verify", "Checking both signatures"), ("install", "Installing on this PC"), ("agents", "Updating the agents")];

    /// <summary>The steps of an update of Fleet, also of one that was started elsewhere in the app.</summary>
    private async void ModelChanged(object? sender, PropertyChangedEventArgs args)
    {
        if (args.PropertyName != nameof(AppModel.Updating)) return;
        ShowSteps();
        if (main.Model.Updating is null) await Read(false);
    }

    private void ShowSteps()
    {
        var step = main.Model.Updating;
        if (step is not null && !updating) steps.Plan(Stages);
        updating = step is not null;
        steps.Visibility = updating ? Visibility.Visible : Visibility.Collapsed;
        check.IsEnabled = update.IsEnabled = !updating;
        if (step is null) return;
        fleetText.Text = "Updating Fleet and the agents";
        steps.Show(step.Stage, step.State, step is { Done: int done, Total: int total } ? $"{done} of {total}" : null);
    }

    // This app

    private void ShowApp()
    {
        var updater = main.Updater;
        appDetails.Children.Clear();
        if (updater.Details.Length > 0) appDetails.Children.Add(ServerMenu.Details(updater.Details));
        appDetails.Visibility = updater.Details.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        appText.Text = main.Model.IsDemo ? "Up to date" : updater.Text;
        appText.Style = Paint.Style(updater.Phase == UpdatePhase.Failed ? "ReadingAlarm" : "Reading");
        appText.Visibility = appText.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        appBusy.IsActive = updater.Working;
        appCheck.IsEnabled = !updater.Working;
        appCheck.Visibility = updater.HasNews ? Visibility.Collapsed : Visibility.Visible;
        appUpdate.Visibility = updater.Phase == UpdatePhase.Available ? Visibility.Visible : Visibility.Collapsed;
        appRestart.Visibility = updater.Phase == UpdatePhase.Installed ? Visibility.Visible : Visibility.Collapsed;
    }
}

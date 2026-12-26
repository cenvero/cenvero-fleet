// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.Windows.Storage.Pickers;
using Drawn = Fleet.App.Controls.Paint;

namespace Fleet.App.Views;

/// <summary>Takes a new server into the fleet, and shows how that goes.</summary>
public sealed partial class AddServerDialog : ContentDialog
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly CancellationTokenSource closed = new();
    private string suggested = "";
    private bool working;

    public AddServerDialog()
    {
        InitializeComponent();
        var ssh = Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.UserProfile), ".ssh");
        KeyFile.Text = new[] { "id_ed25519", "id_ecdsa", "id_rsa" }.Select(n => Path.Combine(ssh, n)).FirstOrDefault(File.Exists) ?? Path.Combine(ssh, "id_ed25519");
        if (main.Model.IsDemo) KeyFile.Text = @"C:\Users\ada\.ssh\id_ed25519";
        Closed += (_, _) => { closed.Cancel(); Password.Password = ""; };
        Check();
    }

    /// <summary>The server that was added.</summary>
    public string? Added { get; private set; }

    private bool UsesKey => Way.SelectedIndex <= 0;

    private void AddressChanged(object sender, TextChangedEventArgs args)
    {
        // The first part of a host name; an address of numbers suggests nothing.
        var first = Address.Text.Trim().Split('.')[0];
        var now = first.Any(char.IsLetter) && !Address.Text.Contains(':') ? first : "";
        if (ServerName.Text == suggested) ServerName.Text = now;
        suggested = now;
        Check();
    }

    private void Changed(object sender, TextChangedEventArgs args) => Check();
    private void PortChanged(NumberBox sender, NumberBoxValueChangedEventArgs args) => Check();
    private void PasswordChanged(object sender, RoutedEventArgs args) => Check();

    private void WayChanged(object sender, SelectionChangedEventArgs args)
    {
        if (KeyRow is null || Password is null) return;
        (KeyRow.Visibility, Password.Visibility) = UsesKey ? (Visibility.Visible, Visibility.Collapsed) : (Visibility.Collapsed, Visibility.Visible);
        Check();
    }

    private void Check()
    {
        if (Sudo is null) return; // still being built
        string name = ServerName.Text.Trim(), address = Address.Text.Trim(), user = User.Text.Trim();
        UnitName.Text = name.Length > 0 ? name : "new server";
        UnitName.Foreground = Drawn.Brush(name.Length > 0 ? "InkText" : "InkText3");
        Sudo.Visibility = user is "root" or "" ? Visibility.Collapsed : Visibility.Visible;
        IsPrimaryButtonEnabled = !working && name.Length > 0 && !name.StartsWith('-') && address.Length > 0 && !address.StartsWith('-') && user.Length > 0 && Port.Value is >= 1 and <= 65535
            && (UsesKey ? KeyFile.Text.Trim().Length > 0 : Password.Password.Length > 0);
    }

    private async void PickKey(object sender, RoutedEventArgs args)
    {
        var picker = new FileOpenPicker(main.AppWindow.Id) { CommitButtonText = "Choose" };
        picker.FileTypeFilter.Add("*");
        if (await picker.PickSingleFileAsync() is { } file) KeyFile.Text = file.Path;
    }

    private static readonly (string, string)[] Stages = [("connect", "Signing in"), ("install", "Copying the agent"), ("start", "Starting the agent"), ("answer", "Waiting for its first answer")];

    private async void Add(ContentDialog sender, ContentDialogButtonClickEventArgs args)
    {
        args.Cancel = true; // it closes when the server is there
        await Add();
    }

    private async Task Add()
    {
        if (main.Model.Client is not { } client) return;
        var user = User.Text.Trim();
        // The password travels in the body of the request and nowhere else.
        var server = new NewServer
        {
            Name = ServerName.Text.Trim(), Address = Address.Text.Trim(), Port = (int)Port.Value, User = user, Sudo = user != "root" && Sudo.IsChecked == true,
            Key = UsesKey ? KeyFile.Text.Trim() : null, Password = UsesKey ? null : Password.Password,
        };
        Work(true);
        Steps.Show("connect", JobState.Running);
        try
        {
            await client.Steps("/api/app/servers/add/stream", await client.Add(server), step => { Steps.Show(step.Stage, step.State); reached = step.Stage; }, closed.Token);
            Added = server.Name;
            Hide();
        }
        catch (OperationCanceledException) { /* closed; the daemon goes on */ }
        catch (Exception problem)
        {
            Work(false);
            Steps.Fail();
            var hint = (problem as FleetError)?.Hint;
            Said = (problem as FleetError)?.Details ?? "";
            (Problem.Title, Problem.Message, Problem.Visibility) = (hint is null ? "" : problem.Message, hint ?? problem.Message, Visibility.Visible);
            if (problem is FleetError { Details: { } details }) Progress.Children.Add(ServerMenu.Details(details));
            SecondaryButtonText = "Change the details";
            State.Health = Health.Offline;
            Unit.Background = Drawn.Find("NeedFill", ActualTheme);
            IsPrimaryButtonEnabled = false;
        }
    }

    private void Work(bool now)
    {
        working = now;
        if (now)
        {
            Steps.Plan(Stages);
            while (Progress.Children.Count > 1) Progress.Children.RemoveAt(1);
        }
        (Form.Visibility, Progress.Visibility, Problem.Visibility) = (Visibility.Collapsed, Visibility.Visible, Visibility.Collapsed);
        Cable.Fill = Drawn.Brush(now ? "InkAccent" : "Cable");
        PrimaryButtonText = now ? "Adding" : "Add server";
        Check();
    }

    private string reached = "";
    /// <summary>The technical side of the last failure.</summary>
    internal string Said { get; private set; } = "";

    /// <summary>For the test: fills in the form like a person and presses the button. Returns how far it came and what it says then.</summary>
    internal async Task<(string Reached, string Problem)> Try(string name, string address, int port, string password)
    {
        if (Form.Visibility == Visibility.Collapsed) (Form.Visibility, Progress.Visibility) = (Visibility.Visible, Visibility.Collapsed);
        (Address.Text, ServerName.Text, Port.Value, User.Text, reached) = (address, name, port, "root", "");
        Way.SelectedIndex = 1;
        Password.Password = password;
        await Task.Delay(200);
        if (!IsPrimaryButtonEnabled) return ("", "the button cannot be pressed");
        await Add();
        return (reached, Problem.Visibility == Visibility.Visible ? $"{Problem.Title} {Problem.Message}".Trim() : "");
    }

    /// <summary>For the pictures: how it looks half way.</summary>
    internal void Pretend()
    {
        (Address.Text, ServerName.Text) = ("203.0.113.20", "web-04");
        Work(true);
        Steps.Show("install", JobState.Running);
    }

    private void GoBack(ContentDialog sender, ContentDialogButtonClickEventArgs args)
    {
        args.Cancel = true;
        (Form.Visibility, Progress.Visibility, Problem.Visibility, SecondaryButtonText) = (Visibility.Visible, Visibility.Collapsed, Visibility.Collapsed, "");
        State.Health = Health.Pending;
        Unit.Background = Drawn.Find("Field", ActualTheme);
        Check();
    }
}

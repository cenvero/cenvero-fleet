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
        UnitName.Foreground = Drawn.Brush(name.Length > 0 ? "GlowText" : "GlowText3");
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

    private async void Add(ContentDialog sender, ContentDialogButtonClickEventArgs args)
    {
        args.Cancel = true; // it closes when the server is there
        if (main.Model.Client is not { } client) return;
        string name = ServerName.Text.Trim(), user = User.Text.Trim();
        List<string> arguments = [name, Address.Text.Trim(), "--mode=direct", "--login-user=" + user];
        if ((int)Port.Value != 22) arguments.Add($"--login-port={(int)Port.Value}");
        arguments.Add(UsesKey ? "--login-key=" + KeyFile.Text.Trim() : "--login-password-stdin");
        arguments.Add("--yes");
        if (user != "root" && Sudo.IsChecked == true) arguments.Add("--sudo");
        Work(true);
        Output.Text = $"Connecting to {Address.Text.Trim()}\n";
        try
        {
            // The password goes in through the input, never into the command line.
            var run = await client.Command(["server", "add"], arguments, UsesKey ? "" : Password.Password + "\n");
            await main.Model.Finish(run, text =>
            {
                Output.Text += text;
                Scroller.UpdateLayout();
                Scroller.ChangeView(null, Scroller.ScrollableHeight, null);
            }, closed.Token);
            Added = name;
            Hide();
        }
        catch (OperationCanceledException) { /* closed; the daemon goes on */ }
        catch (Exception problem)
        {
            Work(false);
            (Problem.Message, Problem.Visibility) = (problem.Message, Visibility.Visible);
            SecondaryButtonText = "Change the details";
            State.Health = Health.Offline;
            Unit.Style = Drawn.Style("AlarmPlate");
            IsPrimaryButtonEnabled = false;
        }
    }

    private void Work(bool now)
    {
        working = now;
        (Form.Visibility, Progress.Visibility, Problem.Visibility) = (Visibility.Collapsed, Visibility.Visible, Visibility.Collapsed);
        Cable.Fill = Drawn.Brush(now ? "GlowAccent" : "GlowCable");
        PrimaryButtonText = now ? "Connecting" : "Add server";
        Check();
    }

    private void GoBack(ContentDialog sender, ContentDialogButtonClickEventArgs args)
    {
        args.Cancel = true;
        (Form.Visibility, Progress.Visibility, Problem.Visibility, SecondaryButtonText) = (Visibility.Visible, Visibility.Collapsed, Visibility.Collapsed, "");
        State.Health = Health.Pending;
        Unit.Style = Drawn.Style("Plate");
        Check();
    }
}

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>Everything about one server that can be set: where it is, its group, how Fleet signs in to set it up, and how files are copied.</summary>
internal sealed partial class ConfigurationDialog : FormDialog
{
    internal const string OwnKey = "Fleet’s own key", OwnChoice = "Fleet’s own choice";
    private readonly string name;
    private readonly GroupField group;
    private readonly Note problem = new(ink: "InkAmber", above: 12), again = new(isQuiet: true);
    private Button? renew;
    private TextBox? place;
    private NumberBox? listens;
    private Feature.ServerConnection? was;
    private Feature.ServerConnection now;
    /// <summary>Another server answers there, which stays so until something else is typed.</summary>
    private bool isRefused;

    public ConfigurationDialog(string server) : base($"Configuration of {server}", "Changes here are for this server only", "Save", 480)
    {
        name = server;
        now = new(server, "direct");
        group = new(Main.Model.Server(server)?.Group);
        group.Changed += Changed;
        Foot.Children.Insert(0, problem);
        IsPrimaryButtonEnabled = false;
        Load();
    }

    /// <summary>What is known of it, once somebody wants to set the agent up again.</summary>
    public Feature.ServerConnection? SetsUp { get; private set; }
    /// <summary>For the test and the pictures.</summary>
    internal GroupField Group => group;
    internal string Said => Status.Children.OfType<Note>().FirstOrDefault()?.Text ?? "";

    private async void Load()
    {
        try
        {
            if (Main.Model.Registry is not { } registry) throw new FleetError(0, "offline", "Connect to Fleet to do this");
            Status.Say("Waiting for Fleet", "InkText2");
            now = was = await registry.ConnectionOf(name);
            Status.Say("");
            Build(was);
            Changed();
        }
        catch (Exception wrong)
        {
            if (wrong is not FleetError) Log.Write("configuration", wrong);
            Status.Say(wrong.Message);
        }
    }

    // What there is to fill in

    private static Grid Row(FrameworkElement wide, FrameworkElement narrow, double width)
    {
        Grid.SetColumn(narrow, 1);
        return new Grid { ColumnSpacing = 12, ColumnDefinitions = { new(), new() { Width = new GridLength(width) } }, Children = { wide, narrow } };
    }

    private void Part(string title, string about, params IReadOnlyList<FrameworkElement> fields)
    {
        var part = new StackPanel { Margin = new Thickness(0, 24, 0, 0), Spacing = 12, Children = { new TextBlock { Text = title, Style = Paint.Style("CardTitle") } } };
        if (about.Length > 0) part.Children.Add(new TextBlock { Text = about, Style = Paint.Style("Reading"), Margin = new Thickness(0, -8, 0, 0) });
        foreach (var field in fields) part.Children.Add(field);
        Form.Children.Add(part);
    }

    private void Build(Feature.ServerConnection it)
    {
        TextBox Text(string title, string text, string hint, Action<string> set, bool isCode = false) => Fields.Text(text, value => { set(value); Changed(); }, title, hint, isCode);
        NumberBox Number(string title, int? value, string hint, int least, int most, Action<int?> set)
        {
            var box = Fields.Number(value, count => { set(count); Changed(); }, title, least, most);
            (box.SpinButtonPlacementMode, box.PlaceholderText, box.HorizontalAlignment, box.MinWidth) = (NumberBoxSpinButtonPlacementMode.Hidden, hint, HorizontalAlignment.Stretch, 0);
            return box;
        }
        FrameworkElement Key(string title, string file, Action<string> set)
        {
            KeyField field = null!;
            field = new(file, title, OwnKey, () => { set(field.Text); Changed(); });
            return Pane.Field(title, field);
        }

        if (it.CallsHome) Part("Where Fleet finds it", "It connects to Fleet by itself, so there is no address to set here");
        else
        {
            place = Text("Address", it.Address, "Host name or IP address", value => now = now with { Address = value });
            listens = Number("Port of the agent", it.Port, $"{it.DefaultPort}", 1, 65535, value => now = now with { Port = value ?? 0 });
            Part("Where Fleet finds it", "Before it saves this, Fleet connects there and makes sure that it is the same server",
                Row(Pane.Field("Address", place), Pane.Field("Port of the agent", listens), 130), Key("Key for the agent", it.Key, value => now = now with { Key = value }));
        }
        if (Main.Model.Has("tags")) Part("Group", "Servers that belong together", group);
        if (!it.CallsHome)
        {
            renew = Pane.Act("Set it up again…", null, Renew);
            renew.VerticalAlignment = VerticalAlignment.Center;
            (again.VerticalAlignment, again.Margin) = (VerticalAlignment.Center, default);
            Grid.SetColumn(again, 1);
            Part("Signing in over SSH", "Fleet needs this only to install its agent or to set it up again. It never keeps a password",
                Row(Pane.Field("User", Text("User", it.Login.User ?? "", "root", value => now = now with { Login = now.Login with { User = value } })), Pane.Field("SSH port", Number("SSH port", it.Login.Port, "22", 1, 65535, value => now = now with { Login = now.Login with { Port = value ?? 0 } })), 130),
                Key("SSH key file", it.Login.Key ?? "", value => now = now with { Login = now.Login with { Key = value } }),
                Inputs.Tick("Use sudo", it.Login.Sudo == true, on => { now = now with { Login = now.Login with { Sudo = on } }; Changed(); }),
                new Grid { ColumnSpacing = 12, ColumnDefinitions = { new() { Width = GridLength.Auto }, new() }, Children = { renew, again } });
        }
        var folder = Pane.Field("Folder", Text("Folder", it.Transfer.Folder ?? "", OwnChoice, value => now = now with { Transfer = now.Transfer with { Folder = value } }, isCode: true));
        Part("Copying files", "Where a file goes when no folder is named",
            it.CallsHome ? folder : Row(folder, Pane.Field("Connections for one file", Number("Connections for one file", it.Transfer.Streams is > 0 and var some ? some : null, OwnChoice, 0, 32, value => now = now with { Transfer = now.Transfer with { Streams = value ?? 0 } })), 170));
        if (it.Identity.Length > 0)
        {
            var copy = Inputs.Copy(it.Identity, "Copy");
            AutomationProperties.SetName(copy, "Copy the identity");
            Grid.SetColumn(copy, 1);
            var print = new TextBlock { Text = it.Identity, Style = Paint.Style("Reading"), FontFamily = (Microsoft.UI.Xaml.Media.FontFamily)Application.Current.Resources["Mono"], FontSize = 12.5, IsTextSelectionEnabled = true, VerticalAlignment = VerticalAlignment.Center };
            Part("Identity", "", new Grid { ColumnSpacing = 12, ColumnDefinitions = { new(), new() { Width = GridLength.Auto } }, Children = { print, copy } });
        }
    }

    // Saving

    private bool IsOther => was?.To(now) is not null;
    private string? Wrong => now.Problem;

    private void Changed()
    {
        isRefused = false;
        if (was is null) return;
        problem.Text = Wrong ?? "";
        var hasChanges = IsOther || group.HasChanged;
        if (renew is not null) (renew.IsEnabled, again.Text) = (!hasChanges, hasChanges ? "Save the changes first" : "Installs the agent anew, also on another port");
        Check();
    }

    protected override bool WorksAlone => true;
    protected override bool Ready => was is not null && !isRefused && Wrong is null && group.Fits && (IsOther || group.HasChanged);

    protected override async Task Do(FleetClient client, bool yes)
    {
        try
        {
            if (was!.To(now, yes) is { } order) was = await Main.Model.Registry!.Save(order);
        }
        catch (FleetError refused) when (refused.IsAnotherServer)
        {
            // No yes can save that, so there is nothing to press until something else is typed.
            isRefused = true;
            throw;
        }
        if (group.HasChanged && Main.Model.Server(name) is { } server && server.Into(group.Group, Main.Model.Servers) is { Count: > 0 } tags) await Main.Model.Retag(new Dictionary<string, TagSet> { [name] = tags });
        Main.Model.Notice = new("Saved");
    }

    internal void Renew() { SetsUp = was; Hide(); }

    /// <summary>For the test and the pictures: another place is typed.</summary>
    internal async Task Pretend(string? address = null, int? port = null)
    {
        if (address is not null) place!.Text = address;
        if (port is { } number) listens!.Value = number;
        // A field tells a little later what is in it.
        await Task.Delay(200);
    }
}

/// <summary>Installs the agent anew, if one likes on another port.</summary>
internal sealed partial class SetupDialog : ContentDialog
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly CancellationTokenSource closed = new();
    private readonly Feature.ServerConnection place;
    private readonly NumberBox port;
    private readonly SignInWith with;
    private readonly SetupSteps progress = new() { Margin = new Thickness(0, 16, 0, 0), Visibility = Visibility.Collapsed };
    private readonly TextBlock intro = new() { Style = Paint.Style("Reading") };
    private readonly StackPanel form;
    private readonly Note problem = new(ink: "InkAmber", above: 14);

    public SetupDialog(Feature.ServerConnection place)
    {
        this.place = place;
        Style = Paint.Style("DefaultContentDialogStyle");
        (Title, CloseButtonText, DefaultButton) = ($"Set up the agent on {place.Server} again", "Cancel", ContentDialogButton.Primary);
        port = Fields.Number(place.Port, _ => Check(), "Port of the agent", 1, 65535);
        (port.SpinButtonPlacementMode, port.HorizontalAlignment, port.MinWidth) = (NumberBoxSpinButtonPlacementMode.Hidden, HorizontalAlignment.Stretch, 0);
        var login = place.Login;
        with = new(login.Key ?? "", ConfigurationDialog.OwnKey);
        with.Changed += Check;
        var about = new Note("With another port the agent moves there. The firewall of the server has to allow it", isQuiet: true) { VerticalAlignment = VerticalAlignment.Center };
        Grid.SetColumn(about, 1);
        form = new StackPanel
        {
            Children =
            {
                Pane.Field("Port of the agent", new Grid { ColumnSpacing = 14, ColumnDefinitions = { new() { Width = new GridLength(110) }, new() }, Children = { port, about } }, above: 16),
                Pane.Field("With", with, above: 16), problem,
            },
        };
        Content = new ScrollViewer { Style = Paint.Style("PageScroller"), Content = new StackPanel { Width = 480, Children = { intro, form, progress } } };
        Closed += (_, _) => { closed.Cancel(); with.Forget(); };
        PrimaryButtonClick += async (_, args) =>
        {
            args.Cancel = true; // it closes when it was done
            await Press();
        };
        SecondaryButtonClick += (_, args) =>
        {
            // Back to what was typed when it failed, and else to the configuration.
            if (progress.Problem.Length == 0) { GoesBack = true; return; }
            args.Cancel = true;
            progress.Forget();
            Show();
        };
        Show();
    }

    /// <summary>Somebody wants to see the configuration again.</summary>
    public bool GoesBack { get; private set; }

    private void Show()
    {
        var (isBusy, hasFailed) = (progress.IsBusy, progress.Problem.Length > 0);
        intro.Text = isBusy || hasFailed ? "This takes about a minute" : $"Fleet signs in as {place.Login.User} and installs its agent anew. The server itself, its group and its history stay as they are";
        (form.Visibility, progress.Visibility) = isBusy || hasFailed ? (Visibility.Collapsed, Visibility.Visible) : (Visibility.Visible, Visibility.Collapsed);
        (PrimaryButtonText, SecondaryButtonText) = (isBusy ? "Setting up" : "Set up again", hasFailed ? "Change the details" : isBusy ? "" : "Back");
        Check();
    }

    private void Check()
    {
        var wrong = double.IsNaN(port.Value) ? "The port of the agent is a number from 1 to 65535" : (int)port.Value == place.Login.Port ? "The agent and SSH cannot use the same port" : "";
        problem.Text = wrong;
        IsPrimaryButtonEnabled = !progress.IsBusy && progress.Problem.Length == 0 && wrong.Length == 0 && with.Fits;
    }

    internal async Task Press()
    {
        if (!IsPrimaryButtonEnabled || main.Model.Registry is not { } registry) return;
        // Everything else is as it was the last time, and the password only travels in the body of the request.
        var order = new ServerSetup { Name = place.Server, AgentPort = (int)port.Value == place.Port ? null : (int)port.Value, Key = with.File == (place.Login.Key ?? "") ? null : with.File, Password = with.Password };
        var work = progress.Follow(async (each, stop) => await registry.Stages(await registry.SetUp(order), each, stop), closed.Token);
        Show();
        if (await work) { main.Model.Notice = new($"The agent on {place.Server} is set up"); Hide(); }
        else if (!closed.IsCancellationRequested) Show();
    }

    /// <summary>For the test and the pictures.</summary>
    internal void Pretend(int another) => port.Value = another;
}

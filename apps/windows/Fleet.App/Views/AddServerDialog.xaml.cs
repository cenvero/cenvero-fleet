// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Views;

/// <summary>Takes a new server into the fleet, and shows how that goes.</summary>
public sealed partial class AddServerDialog : ContentDialog
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly CancellationTokenSource closed = new();
    private const string First = "Fleet signs in and puts a small agent on the server. After that they talk to each other directly";
    private string suggested = "";
    private readonly SignInWith with;
    private readonly GroupField group;
    private readonly SetupSteps progress = new();
    private readonly Note words = new(isQuiet: true);

    /// <summary>Into is the group it goes into when nobody chooses another one.</summary>
    public AddServerDialog(string? into = null)
    {
        InitializeComponent();
        var ssh = Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.UserProfile), ".ssh");
        var file = new[] { "id_ed25519", "id_ecdsa", "id_rsa" }.Select(n => Path.Combine(ssh, n)).FirstOrDefault(File.Exists) ?? "";
        WithPlace.Content = with = new(main.Model.IsDemo ? @"C:\Users\ada\.ssh\id_ed25519" : file, "Fleet’s own key");
        GroupPlace.Content = group = new(into);
        Progress.Content = progress;
        AgentWords.Content = words;
        with.Changed += Check;
        group.Changed += Check;
        AgentPort.PlaceholderText = $"{main.Model.AgentPort}";
        Closed += (_, _) => { closed.Cancel(); with.Forget(); };
        Opened += (_, _) => Address.Focus(FocusState.Programmatic);
        if (main.Model.Has("enroll"))
        {
            Reach.Content = Fields.Switch([new() { Id = "near", Title = "Fleet can reach it" }, new() { Id = "far", Title = "It is behind a firewall" }], "near", way => Turn(way == "far"), "How Fleet and the server find each other");
            Reach.Visibility = Visibility.Visible;
        }
        ShowForm();
        Check();
    }

    /// <summary>The server that was added.</summary>
    public string? Added { get; private set; }
    /// <summary>What is to be said when it is on the list but not in its group.</summary>
    public string? Apart { get; private set; }

    private TagSet Tags(string name) => Tagging.Blank(name).Into(group.Group, main.Model.Servers);
    private void Unplaced(FleetError problem)
    {
        Log.Write("group", problem);
        Apart = $"{(enroll is null ? ServerName.Text.Trim() : enroll.Server)} could not be put into {group.Group}";
    }

    /// <summary>What belongs to the way that is chosen, unless it is under way.</summary>
    private void ShowForm()
    {
        static Visibility See(bool yes) => yes ? Visibility.Visible : Visibility.Collapsed;
        var (isFar, isAsked) = (enroll is not null, !working && progress.Problem.Length == 0 && enroll is not { HasCode: true });
        (Form.Visibility, Options.Visibility, Far.Visibility) = (See(isAsked && !isFar), See(isAsked && !isFar), See(isFar));
        (GroupPart.Visibility, Progress.Visibility) = (See(isAsked && main.Model.Has("tags")), See(!isFar && !isAsked));
        Reach.Visibility = See(isAsked && Reach.Content is not null);
        AgentPart.Visibility = See(main.Model.Has("connection"));
    }

    private bool working;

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

    private int? AgentAt => double.IsNaN(AgentPort.Value) || !main.Model.Has("connection") ? null : (int)AgentPort.Value;

    private void Check()
    {
        if (group is null) return; // still being built
        if (enroll is not null) { ShowEnroll(); return; }
        string name = ServerName.Text.Trim(), address = Address.Text.Trim(), user = User.Text.Trim();
        // An earlier Fleet says so itself.
        var isSame = main.Model.Has("connection") && (AgentAt ?? main.Model.AgentPort) == Port.Value;
        if (isSame) Options.IsExpanded = true;
        Sudo.IsEnabled = user is not ("root" or "");
        (words.Text, words.Ink) = isSame ? ("The agent and SSH cannot use the same port", "InkAmber") : ("Where Fleet reaches it from then on. Its firewall has to allow it", "InkText2");
        IsPrimaryButtonEnabled = !working && progress.Problem.Length == 0 && name.Length > 0 && !name.StartsWith('-') && address.Length > 0 && !address.StartsWith('-') && user.Length > 0 && Port.Value is >= 1 and <= 65535
            && !isSame && with.Fits && group.Fits;
    }

    private async void Add(ContentDialog sender, ContentDialogButtonClickEventArgs args)
    {
        args.Cancel = true; // it closes when the server is there
        if (enroll is { HasArrived: true }) { Added = enroll.Server; Hide(); }
        else if (enroll is not null) await enroll.Begin();
        else await Add();
    }

    /// <summary>The way in for a server that connects by itself; null while Fleet is to sign in there.</summary>
    private EnrollForm? enroll;

    private Button? mainButton;

    protected override void OnApplyTemplate()
    {
        base.OnApplyTemplate();
        mainButton = GetTemplateChild("PrimaryButton") as Button;
    }

    private void Turn(bool isFar)
    {
        if (isFar == enroll is not null) return;
        enroll = isFar ? new EnrollForm(ShowEnroll, Tags, Unplaced) : null;
        Far.Content = enroll;
        Intro.Text = isFar ? EnrollForm.Intro : First;
        ShowForm();
        (Title, PrimaryButtonText, CloseButtonText, DefaultButton) = ("New server", "Add server", "Cancel", ContentDialogButton.Primary);
        Check();
    }

    /// <summary>The buttons belong to what can be done next: make the code, wait, or open the server.</summary>
    private void ShowEnroll()
    {
        if (enroll is not { } form) return;
        IsPrimaryButtonEnabled = form.CanGoOn && (form.HasCode || group.Fits);
        PrimaryButtonText = form.Next;
        group.IsEnabled = !form.IsBusy;
        if (!form.HasCode) return;
        ShowForm();
        (Title, Intro.Text, CloseButtonText) = (form.Server, form.HasArrived ? "" : form.About, "Close");
        Intro.Visibility = form.HasArrived ? Visibility.Collapsed : Visibility.Visible;
        // The button has come back, and only looks like the main one when it is told again.
        // Now there is something to go on with.
        if (form.HasArrived) DispatcherQueue.TryEnqueue(() => mainButton?.Focus(FocusState.Programmatic));
    }

    /// <summary>For the test and the pictures: a server behind a firewall.</summary>
    internal EnrollForm Pretend(bool withCode)
    {
        Turn(true);
        if (Reach.Content is SelectorBar both) both.SelectedItem = both.Items[1];
        if (withCode) enroll!.Present(DemoFeatures.Enrollment);
        return enroll!;
    }

    private async Task Add()
    {
        if (main.Model.Registry is not { } registry) return;
        var user = User.Text.Trim();
        // The password travels in the body of the request and nowhere else.
        var server = new NewServer
        {
            Name = ServerName.Text.Trim(), Address = Address.Text.Trim(), Port = (int)Port.Value, User = user, Sudo = user != "root" && Sudo.IsChecked == true,
            Key = with.Key, Password = with.Password, AgentPort = AgentAt,
        };
        Apart = null;
        Work(true);
        var isDone = await progress.Follow((each, stop) => registry.AddInto(server, Tags(server.Name), each, Unplaced, stop), closed.Token);
        if (isDone) { Added = server.Name; Hide(); return; }
        if (progress.Problem.Length == 0) return; // closed
        Work(false);
        SecondaryButtonText = "Change the details";
        // Without a word about sudo nobody would find it there.
        if (progress.Code == "not-allowed") Options.IsExpanded = true;
    }

    private void Work(bool now)
    {
        working = now;
        ShowForm();
        PrimaryButtonText = now ? "Adding" : "Add server";
        (Title, Intro.Text) = (ServerName.Text.Trim(), "This takes about a minute");
        Scroller.ChangeView(null, 0, null, true);
        Check();
    }

    /// <summary>For the test and the pictures.</summary>
    internal GroupField Group => group;
    internal void Unfold() { Options.IsExpanded = true; DispatcherQueue.TryEnqueue(() => Scroller.ChangeView(null, 10_000, null, true)); }
    internal bool AsksForPort => AgentPart.Visibility == Visibility.Visible;
    /// <summary>The technical side of the last failure.</summary>
    internal string Said => progress.Said;

    /// <summary>For the test: fills in the form like a person and presses the button. Returns how far it came and what it says then.</summary>
    internal async Task<(string Reached, string Problem)> Try(string name, string address, int port, string password)
    {
        if (Form.Visibility == Visibility.Collapsed) Return();
        (Address.Text, ServerName.Text, Port.Value, User.Text) = (address, name, port, "root");
        with.Pretend(password);
        await Task.Delay(200);
        if (!IsPrimaryButtonEnabled) return ("", "the button cannot be pressed");
        await Add();
        return (progress.Reached, progress.Problem);
    }

    /// <summary>For the pictures: something is filled in.</summary>
    internal void Fill(string name, string address) => (Address.Text, ServerName.Text) = (address, name);

    /// <summary>For the pictures: how it looks half way.</summary>
    internal void Pretend()
    {
        Fill("web-04", "203.0.113.20");
        Work(true);
        progress.Pretend();
    }

    private void GoBack(ContentDialog sender, ContentDialogButtonClickEventArgs args)
    {
        args.Cancel = true;
        Return();
    }

    /// <summary>Back to the form, to change something.</summary>
    private void Return()
    {
        progress.Forget();
        SecondaryButtonText = "";
        (Title, Intro.Text) = ("New server", First);
        ShowForm();
        Check();
    }
}

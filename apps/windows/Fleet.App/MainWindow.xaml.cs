// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Views;
using Microsoft.UI;
using Microsoft.UI.Dispatching;
using Microsoft.UI.Windowing;
using Microsoft.UI.Xaml.Controls.Primitives;
using Microsoft.UI.Xaml.Input;
using Windows.Graphics;
using VirtualKey = Windows.System.VirtualKey;
using VirtualKeyModifiers = Windows.System.VirtualKeyModifiers;

namespace Fleet.App;

public enum FindingKind { Head, Server, OnServer, Else }

/// <summary>Something the search can find, or the name of a section among them.</summary>
public sealed partial class Finding(FindingKind kind, string glyph, string title, string about, Action action, string keys = "", string server = "", Health? health = null)
{
    public Finding(string head) : this(FindingKind.Head, "", head, "", () => { }) { }

    public FindingKind Kind { get; } = kind;
    public string Glyph { get; } = glyph;
    public string Title { get; } = title;
    public string Beside { get; } = about.Length > 0 ? "   " + about : "";
    public string Keys { get; } = keys;
    public string Server { get; } = server;
    public Health Health { get; } = health ?? Health.Pending;
    /// <summary>All words by which it is found.</summary>
    public string Known => $"{Title} {Beside} {Server} {Also}";
    /// <summary>Other words that people look for it with.</summary>
    public string Also { get; init; } = "";
    public string Spoken => $"{Title}{(Beside.Length > 0 ? ", " + Beside.Trim() : "")}";
    public Visibility IsHead => Kind == FindingKind.Head ? Visibility.Visible : Visibility.Collapsed;
    public Visibility IsThing => Kind == FindingKind.Head ? Visibility.Collapsed : Visibility.Visible;
    public Visibility HasSign => health is null ? Visibility.Collapsed : Visibility.Visible;
    public Visibility HasGlyph => health is null ? Visibility.Visible : Visibility.Collapsed;
    public void Do() => action();
}

public sealed partial class MainWindow : Window
{
    private readonly Notifier notifier = new();
    private readonly DispatcherQueueTimer hush;
    private Tray? tray;
    private TrayWindow? overview;
    private bool quitting, restarting, yielding, busyDialog;

    public MainWindow()
    {
        Current = this;
        Preferences = Script.Active ? new Preferences() : Preferences.Load();
        Model = new AppModel(Script.Demo, Preferences);
        Model.Jobs.Asked = AskJob;
        Model.Jobs.Started += ShowJobs;
        Model.Jobs.PropertyChanged += (_, _) => ShowProgress();
        Model.Features.PropertyChanged += FeatureChanged;
        Updater = new Updater(Preferences);
        Updater.PropertyChanged += (_, _) => ShowUpdate();
        InitializeComponent();
        ExtendsContentIntoTitleBar = true;
        SetTitleBar(Bar);
        foreach (var (key, by) in new[] { (VirtualKey.Add, 1), ((VirtualKey)187, 1), (VirtualKey.Subtract, -1), ((VirtualKey)189, -1), (VirtualKey.Number0, 0), (VirtualKey.NumberPad0, 0) })
        {
            var zoom = new KeyboardAccelerator { Key = key, Modifiers = VirtualKeyModifiers.Control };
            zoom.Invoked += (_, args) => { args.Handled = true; Zoom(by); };
            Root.KeyboardAccelerators.Add(zoom);
        }
        ShowProgress();
        AppWindow.SetIcon(Path.Combine(AppContext.BaseDirectory, "Assets", "Fleet.ico"));
        AppWindow.TitleBar.PreferredHeightOption = TitleBarHeightOption.Tall;
        if (AppWindow.Presenter is OverlappedPresenter presenter) (presenter.PreferredMinimumWidth, presenter.PreferredMinimumHeight) = ((int)(820 * Scale), (int)(560 * Scale));
        Place();

        hush = DispatcherQueue.CreateTimer();
        hush.IsRepeating = false;
        hush.Tick += (_, _) => { if (Model.Notice is { IsProgress: false }) Model.Notice = null; };
        Activated += (_, args) =>
        {
            var now = args.WindowActivationState != WindowActivationState.Deactivated;
            if (now != IsActive) Look(now);
            IsActive = now;
            ActiveChanged?.Invoke(IsActive);
            if (IsActive && IsAdrift) { wasInside = true; Land(); }
            if (IsActive && Page is (Views.AutomationPage or Views.BookPage)) { Model.Books.LookAgain(); Model.Playbooks.LookAgain(); }
        };
        AppWindow.Closing += Close;
        // The buttons of a mouse for back and forward.
        Root.AddHandler(UIElement.PointerPressedEvent, new PointerEventHandler((_, args) =>
        {
            var buttons = args.GetCurrentPoint(Root).Properties;
            if (buttons.IsXButton1Pressed) { Back(); args.Handled = true; }
            if (buttons.IsXButton2Pressed) { Forward(); args.Handled = true; }
        }), handledEventsToo: true);
        Welcome.Continued += Model.Continue;
        Root.GotFocus += Focused;
        Model.PropertyChanged += Changed;
        Search.Asked = Findings;
        Root.ActualThemeChanged += (_, _) => Redraw();
        contrast = Microsoft.UI.System.ThemeSettings.CreateForWindowId(AppWindow.Id);
        contrast.Changed += (_, _) => Redraw();
        if (Preferences.Looked is { } looked && !Model.IsDemo) Model.Looked = looked;
        ApplyTheme();
        ShowSetup();
        ShowServers();
        ShowState();
        Go("home");
    }

    public static new MainWindow Current { get; private set; } = null!;
    public AppModel Model { get; }
    public Preferences Preferences { get; }
    /// <summary>The updates of this app; fleet has its own.</summary>
    public Updater Updater { get; }
    public bool IsActive { get; private set; } = true;
    public event Action<bool>? ActiveChanged;
    /// <summary>For the pictures and the test.</summary>
    internal UserControl? Page { get; private set; }

    internal nint Handle => WinRT.Interop.WindowNative.GetWindowHandle(this);
    private double Scale => Native.GetDpiForWindow(Handle) / 96.0;

    /// <summary>What only the real app does, not a script: connect, notify, and live in the notification area.</summary>
    public void Start()
    {
        notifier.Opened += target => DispatcherQueue.TryEnqueue(() => { Reveal(); if (target.StartsWith("run:", StringComparison.Ordinal)) OpenRun(target[4..]); else if (target.Length > 0) Open(target); });
        notifier.Start();
        Model.InsightsRead += insights => notifier.Look(insights, IsActive, Preferences.Notify);
        tray = new Tray(Handle);
        tray.Clicked += () => (overview ??= new TrayWindow(this)).Toggle();
        tray.Open += Reveal;
        tray.Quit += () => Leave(Quit);
        ShowTray();
        Activate();
        Model.StayConnected();
        Updater.Watch();
    }

    public void Reveal()
    {
        AppWindow.Show();
        if (AppWindow.Presenter is OverlappedPresenter { State: OverlappedPresenterState.Minimized } presenter) presenter.Restore();
        Activate();
        Native.SetForegroundWindow(Handle);
    }

    /// <summary>Ends this version and starts the new one.</summary>
    public void Restart() => Leave(() => { restarting = true; Quit(); });

    /// <summary>Ends the app for the installer, which brings a version of its own.</summary>
    public void MakeRoom() => Leave(() => { yielding = true; Quit(); });

    /// <summary>Ends the app, but not with changes that nobody has saved, unless that is wanted.</summary>
    private async void Leave(Action end)
    {
        if (Model.Books.HasUnsaved)
        {
            Reveal();
            if (!await Confirm("Quit without saving?", "You have changed a playbook. The changes are not saved yet.", "Quit without saving")) return;
        }
        end();
    }

    public void Quit()
    {
        quitting = true;
        Model.Disconnect();
        Remember();
        (kept.GetValueOrDefault(typeof(TerminalPage)) as TerminalPage)?.Shut();
        tray?.Dispose();
        notifier.Stop();
        if (!yielding) Updater.Finish(restart: restarting);
        // An update waits for the end of the app, so nothing may hold it up for long.
        new Thread(() =>
        {
            Thread.Sleep(5000);
            Log.Write("quit", new TimeoutException("BAD  the app did not end by itself"));
            Native.End(Script.Active ? 1 : 0);
        }) { IsBackground = true }.Start();
        Application.Current.Exit();
    }

    private void Close(AppWindow sender, AppWindowClosingEventArgs args)
    {
        if (quitting || tray is null) return;
        args.Cancel = true;
        // Without a fleet to watch there is no reason to stay.
        if (!Preferences.StayInTray || Model.Setup.Kind != SetupKind.Ready) { Leave(Quit); return; }
        Remember();
        AppWindow.Hide();
        if (Preferences.ToldAboutTray) return;
        notifier.Tell("Fleet keeps watching", "You find it in the notification area. In Settings you can have it quit instead.");
        Preferences.ToldAboutTray = true;
        Preferences.Save();
    }

    // The window

    private void Place()
    {
        if (Preferences.Window is [var x, var y, var width, var height] && DisplayArea.GetFromRect(new RectInt32(x, y, width, height), DisplayAreaFallback.None) is not null)
            AppWindow.MoveAndResize(new RectInt32(x, y, width, height));
        else
        {
            var area = DisplayArea.GetFromWindowId(AppWindow.Id, DisplayAreaFallback.Primary).WorkArea;
            int w = Math.Min((int)(1400 * Scale), area.Width * 94 / 100), h = Math.Min((int)(920 * Scale), area.Height * 94 / 100);
            AppWindow.MoveAndResize(new RectInt32(area.X + (area.Width - w) / 2, area.Y + (area.Height - h) / 2, w, h));
        }
        if (Preferences.Maximized) (AppWindow.Presenter as OverlappedPresenter)?.Maximize();
    }

    private void Remember()
    {
        if (AppWindow.Presenter is not OverlappedPresenter presenter) return;
        Preferences.Maximized = presenter.State == OverlappedPresenterState.Maximized;
        if (presenter.State == OverlappedPresenterState.Restored) Preferences.Window = [AppWindow.Position.X, AppWindow.Position.Y, AppWindow.Size.Width, AppWindow.Size.Height];
        Preferences.Save();
    }

    // Has to live as long as the window, or it tells nothing.
    private readonly Microsoft.UI.System.ThemeSettings contrast;

    /// <summary>How often the colors have changed, and with which of them each page was drawn last.</summary>
    private int drawing;
    private readonly Dictionary<UserControl, int> drawn = [];
    private bool redraws;

    /// <summary>The details of a page are not in the window while another one is shown, so they get their colors when they are.</summary>
    private void Freshen()
    {
        if (Page is not { } page || drawn.GetValueOrDefault(page) == drawing) return;
        drawn[page] = drawing;
        if (page is IPlace { Details: { } details }) Controls.Paint.Redraw(details);
        if (page is IPlace { Tools: { } tools }) Controls.Paint.Redraw(tools);
    }

    /// <summary>Everything in the colors that hold now.</summary>
    private void Redraw()
    {
        Controls.Paint.Theme = Preferences.ElementTheme == ElementTheme.Default ? Root.ActualTheme : Preferences.ElementTheme;
        Accent();
        Controls.Paint.Forget();
        drawing++;
        // What is open belongs to the window, too.
        if (open is { } dialog) dialog.RequestedTheme = Controls.Paint.Theme;
        if (jobs?.Content is FrameworkElement list) list.RequestedTheme = Controls.Paint.Theme;
        if (redraws) return;
        // Not as something that can wait: in a window that moves, that would never come.
        redraws = DispatcherQueue.TryEnqueue(() =>
        {
            redraws = false;
            // Nobody catches what goes wrong in here, and a wrong color is no reason to end.
            try
            {
                Controls.Paint.Redraw(Root);
                Freshen();
                if (open is { } question) Controls.Paint.Redraw(question);
                if (jobs?.Content is { } done) Controls.Paint.Redraw(done);
            }
            catch (Exception problem) { Log.Write("BAD  colors", problem); }
        });
    }

    public void ApplyTheme()
    {
        Root.RequestedTheme = Preferences.ElementTheme;
        Redraw();
        AppWindow.TitleBar.PreferredTheme = Preferences.Theme == "dark" ? TitleBarTheme.Dark : Preferences.Theme == "light" ? TitleBarTheme.Light : TitleBarTheme.UseDefaultAppMode;
    }

    // What is shown

    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        switch (args.PropertyName)
        {
            case nameof(AppModel.Setup): ShowSetup(); ApplyTheme(); ShowTray(); break;
            case nameof(AppModel.Servers): ShowServers(); ShowSign(); ShowTray(); break;
            case nameof(AppModel.Insights) or nameof(AppModel.Approvals): ShowBadges(); ShowSign(); ShowTray(); break;
            case nameof(AppModel.Online) or nameof(AppModel.ReadingsAt): ShowState(); break;
            case nameof(AppModel.Hello): ShowBadges(); break;
            case nameof(AppModel.Notice): ShowNotice(); break;
        }
    }

    private void FeatureChanged(object? sender, PropertyChangedEventArgs args)
    {
        switch (args.PropertyName)
        {
            case "guards": Guards.Show(this); break;
            case "tunnels": ShowBadges(); break;
            case "jobs": ShowProgress(); break;
        }
    }

    /// <summary>The main button of a page. While a change waits to be kept, nothing is more important than that.</summary>
    internal string PrimaryStyle => Model.Features.Waiting.Count > 0 ? "SoftButton" : "AccentButton";
    /// <summary>How often the colors have changed.</summary>
    internal int Drawing => drawing;

    private void ShowSetup()
    {
        var ready = Model.Setup.Kind == SetupKind.Ready;
        if (!ready) Welcome.Show(Model.Setup);
        Welcome.Visibility = ready ? Visibility.Collapsed : Visibility.Visible;
        Room.Visibility = Tools.Visibility = Crumbs.Visibility = ready ? Visibility.Visible : Visibility.Collapsed;
        Bar.IsPaneToggleButtonVisible = ready;
    }

    /// <summary>The bar at the lower edge: the connection and how old the readings are. A lost connection also gets a line above the page.</summary>
    private void ShowState()
    {
        State.Health = Model.Online ? Health.Ok : Health.Attention;
        StateText.Text = Model.Online ? "Connected" : "Connecting again";
        AutomationProperties.SetName(StateButton, StateText.Text);
        var at = Model.ReadingsAt?.ToLocalTime().ToString("T", System.Globalization.CultureInfo.CurrentCulture);
        AgeText.Text = at is null ? "" : $"Readings from {at}";
        BannerText.Text = $"The connection to Fleet was lost. {(at is null ? "" : $"What you see is from {at}. ")}Trying again";
        if (Banner.Visibility == Visibility.Visible != Model.Online) return;
        Banner.Visibility = Model.Online ? Visibility.Collapsed : Visibility.Visible;
        if (!Model.Online) Controls.Motion.Enter(Banner, 0, -12, Controls.Motion.Side);
    }

    /// <summary>The groups in the menu, each with its number of servers.</summary>
    private void ShowServers()
    {
        var groups = Model.Groups;
        // Without their names the groups would all look the same.
        var shows = Nav.IsPaneOpen ? Visibility.Visible : Visibility.Collapsed;
        WorkHeader.Visibility = shows;
        GroupsHeader.Visibility = groups.Count > 0 ? shows : Visibility.Collapsed;
        var first = Nav.MenuItems.IndexOf(GroupsHeader) + 1;
        // Windows moves the mark from the entry that was chosen to the next one. When entries come or go
        // while the pane closes, it can fail at that and end the app. So nothing is chosen meanwhile, and
        // entries that are not needed any more are only hidden.
        var chosen = Nav.SelectedItem;
        var isMore = Nav.MenuItems.Count < first + groups.Count;
        if (isMore) Nav.SelectedItem = null;
        for (var i = 0; i < groups.Count; i++)
        {
            if (first + i >= Nav.MenuItems.Count) Nav.MenuItems.Add(new NavigationViewItem { Icon = new FontIcon { Glyph = "\uE81E" } });
            var item = (NavigationViewItem)Nav.MenuItems[first + i];
            item.Visibility = shows;
            var count = Model.In(groups[i]).Count;
            (item.Tag, item.Content) = ("group:" + groups[i], groups[i]);
            Count(item, count);
            AutomationProperties.SetName(item, $"{groups[i]}, {(count == 1 ? "1 server" : $"{count} servers")}");
        }
        for (var i = first + groups.Count; i < Nav.MenuItems.Count; i++)
        {
            var spare = (NavigationViewItem)Nav.MenuItems[i];
            (spare.Tag, spare.Visibility) = ("", Visibility.Collapsed);
        }
        if (isMore) Nav.SelectedItem = chosen;
        ShowBadges();
    }

    private void ShowBadges()
    {
        int troubled = Model.About(Model.Servers).Count, waiting = Model.Waiting, asking = Model.Books.Questions.Count;
        var rows = Model.Servers.Select(server => UpdateRow.Of(server, Model.Jobs.Runs)).ToList();
        int updates = rows.Sum(r => r.Count), behind = rows.Count(r => r.Count > 0);
        Count(ServersItem, Model.Servers.Count);
        Count(UpdatesItem, updates);
        Count(PlaybooksItem, asking);
        var open = Model.Features.OpenTunnels;
        Count(TunnelsItem, open);
        // What this Fleet does not know yet is not offered.
        TunnelsItem.Visibility = Model.Has("tunnels") ? Visibility.Visible : Visibility.Collapsed;
        SecurityItem.Visibility = Model.Has("tokens") ? Visibility.Visible : Visibility.Collapsed;
        (TunnelsText.Text, TunnelsButton.Visibility, TunnelsLine.Visibility) = (open == 1 ? "1 tunnel" : $"{open} tunnels", open > 0 ? Visibility.Visible : Visibility.Collapsed, open > 0 ? Visibility.Visible : Visibility.Collapsed);
        AutomationProperties.SetName(TunnelsButton, TunnelsText.Text);
        AutomationProperties.SetName(TunnelsItem, open > 0 ? $"Tunnels, {open} open" : "Tunnels");
        ShowTerminals();
        Count(ApprovalsItem, waiting);
        AutomationProperties.SetName(ServersItem, $"Servers, {Model.Servers.Count}");
        AutomationProperties.SetName(UpdatesItem, behind > 0 ? $"Updates, {updates} on {(behind == 1 ? "one server" : $"{behind} servers")}" : "Updates");
        AutomationProperties.SetName(PlaybooksItem, asking > 0 ? $"Automation, {(asking == 1 ? "one playbook waits" : $"{asking} playbooks wait")} for your answer" : "Automation");
        WaitingText.Text = asking > 0 ? asking == 1 ? "A playbook asks" : $"{asking} playbooks ask" : waiting == 1 ? "1 waits for approval" : $"{waiting} wait for approval";
        AutomationProperties.SetName(WaitingButton, WaitingText.Text);
        WaitingButton.Visibility = WaitingLine.Visibility = asking + waiting > 0 ? Visibility.Visible : Visibility.Collapsed;
        AutomationProperties.SetName(HomeItem, troubled > 0 ? $"Overview, {Model.Headline.Title}" : "Overview");
        AutomationProperties.SetName(ApprovalsItem, waiting > 0 ? $"Approvals, {waiting} waiting" : "Approvals");
    }

    /// <summary>
    /// A number at the end of an entry, as long as there is room for it. Its place is there from the
    /// start: an entry that gets one while it is chosen forgets to look chosen.
    /// </summary>
    private void Count(NavigationViewItem item, int count)
    {
        var badge = item.InfoBadge ??= new InfoBadge { Style = Controls.Paint.Style("CountBadge") };
        (badge.Value, badge.Visibility) = (count, count > 0 && Nav.IsPaneOpen ? Visibility.Visible : Visibility.Collapsed);
    }

    /// <summary>The names above the entries are smaller than those. The control has no other way to say so.</summary>
    private void HeaderLoaded(object sender, RoutedEventArgs args)
    {
        if (Controls.Motion.Part((DependencyObject)sender, "HeaderText") is TextBlock words) (words.FontSize, words.FontWeight, words.LineHeight) = (12, Microsoft.UI.Text.FontWeights.Medium, 16);
    }

    private void NavLoaded(object sender, RoutedEventArgs args) { ShowUpdate(); ShowServers(); }
    private void PaneChanged(NavigationView sender, object args)
    {
        ShowServers();
        FitBar();
    }

    // What goes on

    private Flyout? jobs;

    /// <summary>How far everything is, in the bar at the lower edge, and how many servers have updates.</summary>
    private void ShowProgress()
    {
        int active = Model.Jobs.Active.Count(), quiet = Model.Features.Running.Count;
        // Of what goes on by itself nobody knows how far it is.
        JobsText.Text = active + quiet == 0 ? "Nothing running" : quiet == 0 ? $"{active} running, {Model.Jobs.Progress.Percent()}" : $"{active + quiet} running";
        AutomationProperties.SetName(JobsButton, JobsText.Text);
        ShowBadges();
    }

    private void ToggleJobs(object sender, RoutedEventArgs args) => ShowJobs();

    public void ShowJobs()
    {
        if (Model.Setup.Kind != SetupKind.Ready) return;
        if (jobs is null)
        {
            var look = new Style(typeof(FlyoutPresenter)) { BasedOn = Controls.Paint.Style("DefaultFlyoutPresenterStyle") };
            look.Setters.Add(new Setter(Control.PaddingProperty, new Thickness(0)));
            look.Setters.Add(new Setter(FrameworkElement.MaxWidthProperty, 480.0));
            jobs = new Flyout { Content = new JobsView(this), FlyoutPresenterStyle = look, Placement = FlyoutPlacementMode.TopEdgeAlignedLeft };
        }
        if (jobs.Content is FrameworkElement list) list.RequestedTheme = Controls.Paint.Theme;
        jobs.ShowAt(JobsButton);
    }

    public void HideJobs() => jobs?.Hide();

    public void LookForUpdates() => Model.Jobs.Ask("check-updates", [.. Model.Servers.Where(s => s.Health != Health.Offline).Select(s => s.Name)]);

    /// <summary>A question about a job; null when the answer is no.</summary>
    private async Task<JobQuestion?> AskJob(JobQuestion question)
    {
        if (busyDialog) return null;
        busyDialog = true;
        HideJobs();
        try
        {
            var dialog = new JobDialog(question) { XamlRoot = Root.XamlRoot, RequestedTheme = Root.ActualTheme };
            return await Show(dialog) == ContentDialogResult.Primary ? dialog.Answered : null;
        }
        finally { busyDialog = false; }
    }

    private async Task<ContentDialogResult> Show(ContentDialog dialog)
    {
        open = dialog;
        try { return await Controls.Dialogs.Show(dialog); }
        finally { open = null; }
    }

    /// <summary>The question that is open, for the pictures and the test.</summary>
    internal ContentDialog? open;

    // Terminals

    /// <summary>A new shell on a server, in a tab of its own.</summary>
    public void OpenTerminal(string server)
    {
        if (Page is TerminalPage page) page.Come(server, isNew: true); else To("terminal", typeof(TerminalPage), server);
    }

    /// <summary>For the test and the pictures.</summary>
    internal TerminalPage? Terminals => kept.GetValueOrDefault(typeof(TerminalPage)) as TerminalPage;
    /// <summary>How many shells are open has changed.</summary>
    public void ShowTerminals() => Count(TerminalItem, Terminals?.Count ?? 0);

    /// <summary>A dot on Settings while there is a new version of the app.</summary>
    private void ShowUpdate()
    {
        if (Nav.SettingsItem is NavigationViewItem settings) settings.InfoBadge = Updater.HasNews ? new InfoBadge { Style = Controls.Paint.Style("AttentionDotInfoBadgeStyle") } : null;
    }

    private void ShowTray() => tray?.Show(Model.Setup.Kind == SetupKind.Ready ? $"Fleet: {Model.Headline.Title}" : $"Fleet: {Model.Setup.Title}", Model.Setup.Kind == SetupKind.Ready && Model.About(Model.Servers).Count > 0);

    private void ShowNotice()
    {
        hush.Stop();
        // What is on its way says so quietly at the lower edge; only a result is a message.
        ProgressText.Text = Model.Notice is { IsProgress: true } way ? way.Text : "";
        if (Model.Notice is not { IsProgress: false } notice) { (Message.IsOpen, MessageFrame.Visibility) = (false, Visibility.Collapsed); return; }
        (Message.Title, Message.Message) = (notice.Text, notice.Hint ?? "");
        Message.Severity = notice.IsProblem ? InfoBarSeverity.Error : InfoBarSeverity.Success;
        if (MessageFrame.Visibility != Visibility.Visible) Controls.Motion.Enter(Message, 0, 12, Controls.Motion.Side);
        (Message.IsOpen, MessageFrame.Visibility) = (true, Visibility.Visible);
        hush.Interval = TimeSpan.FromSeconds(notice.IsProblem ? 12 : 4);
        hush.Start();
    }

    private void MessageClosed(InfoBar sender, InfoBarClosedEventArgs args) { if (args.Reason == InfoBarCloseReason.CloseButton) Model.Notice = null; }

    // Going places

    /// <summary>A place one has been to, and what was picked there.</summary>
    private sealed record Stop(string Place, Type Page, object? What, IReadOnlyCollection<string> Picked);
    private readonly Stack<Stop> behind = new(), ahead = new();
    private string shown = "";
    /// <summary>What the page that is shown was asked for.</summary>
    private object? about;
    /// <summary>The pages there is one of. They stay, so that coming back takes no time.</summary>
    private readonly Dictionary<Type, UserControl> kept = [];

    /// <summary>
    /// To one of the pages: home, servers, servers:problems, group:NAME, activity, updates, compare, run,
    /// terminal, files, files:NAME, tunnels, tunnel:NAME, automation or one of its lists, security or one of its lists, approvals, settings or settings:PART.
    /// </summary>
    public void Go(string page)
    {
        // A new tunnel to a server.
        if (page.StartsWith("tunnel:", StringComparison.Ordinal))
        {
            if (Page is TunnelsPage tunnels) tunnels.Begin(page[7..]); else To("tunnels", typeof(TunnelsPage), page[7..]);
            return;
        }
        if (page.StartsWith("settings:", StringComparison.Ordinal))
        {
            if (Page is SettingsTabs parts) parts.Choose(page[9..]); else To("settings", typeof(SettingsTabs), page[9..]);
            return;
        }
        if (page is "playbooks" or "schedules" or "jobs" or "scripts" or "templates" or "access" or "secrets" or "rules" or "keys" or "log")
        {
            var isWork = page is "playbooks" or "schedules" or "jobs" or "scripts" or "templates";
            if (Page is TabsPage tabs && shown == (isWork ? "automation" : "security")) tabs.Choose(page); else To(isWork ? "automation" : "security", isWork ? typeof(AutomationPage) : typeof(SecurityPage), page);
            return;
        }
        // Files are one place, whichever server is opened there.
        if (page.StartsWith("files:", StringComparison.Ordinal))
        {
            if (Page is FilesPage files) files.Come(page[6..], isNew: true); else To("files", typeof(FilesPage), page[6..]);
            return;
        }
        (Type, object?) place = page switch
        {
            "home" => (typeof(OverviewPage), null),
            "activity" => (typeof(ActivityPage), null),
            "updates" => (typeof(UpdatesPage), null),
            "compare" => (typeof(ComparePage), Model.Marked.Count > 1 ? Model.Marked.ToList() : null),
            "terminal" => (typeof(TerminalPage), null),
            "files" => (typeof(FilesPage), null),
            "run" => (typeof(RunPage), null),
            "tunnels" => (typeof(TunnelsPage), null),
            "automation" => (typeof(AutomationPage), null),
            "security" => (typeof(SecurityPage), null),
            "approvals" => (typeof(ApprovalsPage), null),
            "settings" => (typeof(SettingsTabs), null),
            "servers:problems" => (typeof(ServersPage), ServersPage.Problems),
            _ => (typeof(ServersPage), page.StartsWith("group:", StringComparison.Ordinal) ? page[6..] : null),
        };
        if (shown != page) To(page, place.Item1, place.Item2);
    }

    /// <summary>To one server, or a part of its page. Every server gets a page of its own.</summary>
    public void Open(string server, Part part = Part.Summary, string? folder = null)
    {
        if (shown == "server:" + server && Page is ServerPage page) { if (folder is null) page.Choose(part); else page.OpenFolder(folder); return; }
        To("server:" + server, typeof(ServerPage), new ServerPlace(server, part, folder));
    }

    /// <summary>To a playbook of either kind.</summary>
    public void OpenBook(PlaybookModel books, string path)
    {
        books.Choose(path);
        ShowBook(books);
    }

    /// <summary>To a run of one of Fleet's own playbooks.</summary>
    public void OpenRun(string run)
    {
        Model.Books.Open(run);
        ShowBook(Model.Books);
        (Page as BookPage)?.ShowRun();
    }

    /// <summary>To the playbook that is chosen among those of its kind.</summary>
    public void ShowBook(PlaybookModel books)
    {
        var place = books == Model.Books ? "book:fleet" : "book:ansible";
        if (shown == place && Page is BookPage) return;
        To(place, typeof(BookPage), books);
    }

    private void To(string place, Type page, object? what)
    {
        Leaving();
        if (Page is { } now) behind.Push(new(shown, now.GetType(), about, Model.Marked));
        ahead.Clear();
        Model.Mark([]);
        Show(place, page, what, isNew: true);
        Arrive(isBack: false);
    }

    private void Back() => Turn(behind, ahead, isBack: true);
    private void Forward() => Turn(ahead, behind, isBack: false);

    private void Turn(Stack<Stop> from, Stack<Stop> to, bool isBack)
    {
        if (Page is not { } now || !from.TryPop(out var stop)) return;
        Leaving();
        to.Push(new(shown, now.GetType(), about, Model.Marked));
        Model.Mark(stop.Picked);
        Show(stop.Place, stop.Page, stop.What, isNew: false);
        Arrive(isBack);
    }

    /// <summary>Puts a page in place of the one that is shown.</summary>
    private void Show(string place, Type type, object? what, bool isNew)
    {
        if (Page is { } old)
        {
            ((IPlace)old).Leave();
            old.Visibility = Visibility.Collapsed;
            // A server or a playbook has a page of its own, made for it alone.
            if (!kept.ContainsValue(old)) { Pages.Children.Remove(old); drawn.Remove(old); }
        }
        (shown, about) = (place, what);
        if (!kept.TryGetValue(type, out var page))
        {
            page = type switch
            {
                _ when type == typeof(OverviewPage) => new OverviewPage(),
                _ when type == typeof(ServersPage) => new ServersPage(),
                _ when type == typeof(ServerPage) => new ServerPage(),
                _ when type == typeof(ActivityPage) => new ActivityPage(),
                _ when type == typeof(UpdatesPage) => new UpdatesPage(),
                _ when type == typeof(ApprovalsPage) => new ApprovalsPage(),
                _ when type == typeof(ComparePage) => new ComparePage(),
                _ when type == typeof(RunPage) => new RunPage(),
                _ when type == typeof(TerminalPage) => new TerminalPage(),
                _ when type == typeof(FilesPage) => new FilesPage(),
                _ when type == typeof(TunnelsPage) => new TunnelsPage(),
                _ when type == typeof(AutomationPage) => new AutomationPage(),
                _ when type == typeof(SecurityPage) => new SecurityPage(),
                _ when type == typeof(BookPage) => new BookPage(),
                _ => new SettingsTabs(),
            };
            drawn[page] = drawing;
            if (type != typeof(ServerPage) && type != typeof(BookPage)) kept[type] = page;
            Pages.Children.Add(page);
        }
        Page = page;
        page.Visibility = Visibility.Visible;
        ((IPlace)page).Come(what, isNew);
        Freshen();
    }

    private bool wasInside;

    /// <summary>Whether the focus of the keyboard goes away with the page, or is on something that stays, such as the side bar.</summary>
    private void Leaving()
    {
        var item = Root.XamlRoot is { } root ? FocusManager.GetFocusedElement(root) as DependencyObject : null;
        wasInside = item is null || IsAdrift;
        for (; item is not null && !wasInside; item = Microsoft.UI.Xaml.Media.VisualTreeHelper.GetParent(item)) wasInside = ReferenceEquals(item, Pages) || ReferenceEquals(item, Side) || ReferenceEquals(item, PlaceTools);
    }

    /// <summary>The focus goes on in the page that has come, once it is there.</summary>
    private void Land()
    {
        if (!wasInside || busyDialog || Page is not { } page) return;
        DispatcherQueue.TryEnqueue(() =>
        {
            if (!ReferenceEquals(Page, page) || busyDialog) return;
            page.UpdateLayout();
            if ((page as IPlace)?.Land() == true) return;
            (FocusManager.FindFirstFocusableElement(page) as Control)?.Focus(FocusState.Programmatic);
        });
    }

    private DependencyObject? focused;

    /// <summary>
    /// The focus was moved to the bar at the lower edge while the window was in the background, which
    /// nobody is told: what had it is gone, and nobody went there.
    /// </summary>
    internal bool IsAdrift => Root.XamlRoot is { } root && ReferenceEquals(FocusManager.GetFocusedElement(root), StateButton) && !ReferenceEquals(focused, StateButton);

    /// <summary>
    /// What had the focus is gone, and Windows gives it to the next thing below the page. Nobody
    /// wanted to go there, so it goes on in the page.
    /// </summary>
    private void Focused(object sender, RoutedEventArgs args)
    {
        var before = focused;
        focused = args.OriginalSource as DependencyObject;
        if (!ReferenceEquals(focused, StateButton) || before is null || ReferenceEquals(before, StateButton) || Shows(before)) return;
        wasInside = true;
        Land();

        bool Shows(DependencyObject? item)
        {
            for (; item is not null; item = Microsoft.UI.Xaml.Media.VisualTreeHelper.GetParent(item))
                if (item is UIElement { Visibility: Visibility.Collapsed }) return false;
                else if (ReferenceEquals(item, Root)) return true;
            return false;
        }
    }

    /// <summary>Everything around the page belongs to where one is now.</summary>
    private void Arrive(bool isBack)
    {
        (BackButton.IsEnabled, ForwardButton.IsEnabled) = (behind.Count > 0, ahead.Count > 0);
        var isServer = shown.StartsWith("server:", StringComparison.Ordinal);
        var (parent, entry, title) = shown switch
        {
            "home" => ("", "home", "Overview"),
            "servers" or "servers:problems" => ("", "servers", "Servers"),
            "settings" => ("", "settings", "Settings"),
            "book:fleet" => ("Automation", "automation", "Playbook"),
            "book:ansible" => ("Automation", "automation", "Ansible playbook"),
            "run" => ("", "terminal", "Run on several servers"),
            "compare" => ("", "servers", "Compare"),
            var place when place.StartsWith("group:", StringComparison.Ordinal) => ("Servers", place, place[6..]),
            var place when isServer => ("Servers", "servers", place[7..]),
            var place => ("", place, char.ToUpperInvariant(place[0]) + place[1..]),
        };
        (ParentText.Text, PlaceText.Text) = (parent, title);
        ParentButton.Visibility = Slash.Visibility = parent.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        AutomationProperties.SetName(ParentButton, $"To {parent}");
        ShowSign();
        // The entry one came from stays lit: a server of a group belongs to it.
        if (isServer && behind.FirstOrDefault(s => !s.Place.StartsWith("server:", StringComparison.Ordinal))?.Place is { } from && from.StartsWith("group:", StringComparison.Ordinal)) entry = from;
        Nav.SelectedItem = entry == "settings" ? Nav.SettingsItem : Nav.MenuItems.OfType<NavigationViewItem>().FirstOrDefault(i => (string?)i.Tag == entry);
        var page = Page as IPlace;
        PlaceTools.Content = page?.Tools;
        PlaceTools.Visibility = page?.Tools is null ? Visibility.Collapsed : Visibility.Visible;
        Relate();
        if (isServer) Controls.Motion.Enter(Page, 12, 0, Controls.Motion.Side);
        else if (isBack && ahead.TryPeek(out var left) && left.Place.StartsWith("server:", StringComparison.Ordinal)) Controls.Motion.Enter(Page, -12, 0, Controls.Motion.Side);
        else Controls.Motion.Enter(Page, 0, 6, Controls.Motion.Page);
        Land();
    }

    /// <summary>The page has other details beside it now.</summary>
    internal void Relate()
    {
        SidePlace.Content = (Page as IPlace)?.Details;
        SideScroller.ChangeView(null, 0, null, true);
        peeks = false;
        FitSide(moves: false);
    }

    /// <summary>How the server is whose page is shown, beside its name.</summary>
    private void ShowSign()
    {
        var server = shown.StartsWith("server:", StringComparison.Ordinal) ? Model.Server(shown[7..]) : null;
        PlaceSign.Visibility = server is null ? Visibility.Collapsed : Visibility.Visible;
        if (server is not null) PlaceSign.Health = server.Health == Health.Ok && Model.Insight(server.Name) is not null ? Health.Attention : server.Health;
    }

    private void Navigate(NavigationView sender, NavigationViewItemInvokedEventArgs args) => Go(args.IsSettingsInvoked ? "settings" : (string)args.InvokedItemContainer.Tag);
    private void TogglePane(TitleBar sender, object args) => Nav.IsPaneOpen = !Nav.IsPaneOpen;
    private void BackClicked(object sender, RoutedEventArgs args) => Back();
    private void ForwardClicked(object sender, RoutedEventArgs args) => Forward();
    private void ParentClicked(object sender, RoutedEventArgs args) => Go(ParentText.Text == "Automation" ? "playbooks" : "servers");
    private void ShowTunnels(object sender, RoutedEventArgs args) => Go("tunnels");
    private void ShowController(object sender, RoutedEventArgs args) => Go("settings");
    private void ShowWaiting(object sender, RoutedEventArgs args) { if (Model.Books.Questions is [var one, ..]) OpenRun(one.Id); else Go("approvals"); }

    // Room

    private const double RoomForSide = 1160, RoomForSearch = 1060;

    private void Fit(object sender, SizeChangedEventArgs args) => Fit();

    /// <summary>Everything below the title bar has the size somebody likes to read. Its place is as much smaller, so that it fits.</summary>
    private void Fit()
    {
        var zoom = Math.Clamp(Preferences.Zoom, 0.85, 1.4);
        Stage.RenderTransform = new Microsoft.UI.Xaml.Media.ScaleTransform { ScaleX = zoom, ScaleY = zoom };
        (Stage.Width, Stage.Height) = (Math.Max(0, Room.ActualWidth / zoom), Math.Max(0, Room.ActualHeight / zoom));
        FitSide(moves: false);
        FitBar();
    }

    /// <summary>A step larger or smaller, or as it was.</summary>
    internal void Zoom(int by)
    {
        double[] steps = [0.85, 0.92, 1, 1.1, 1.2, 1.3, 1.4];
        var at = Array.FindIndex(steps, s => s >= Preferences.Zoom - 0.01);
        Preferences.Zoom = by == 0 ? 1 : steps[Math.Clamp(at + by, 0, steps.Length - 1)];
        if (!Script.Active) Preferences.Save();
        Fit();
    }

    /// <summary>In a narrow window the details are only there when somebody asks for them, over the page.</summary>
    private bool peeks;

    /// <summary>
    /// The details stand beside the page as long as both have room. Where the page is nothing
    /// without them they always do.
    /// </summary>
    private void FitSide(bool moves)
    {
        var page = Page as IPlace;
        var has = page?.Details is not null;
        var beside = has && (page!.Needs || Stage.Width >= RoomForSide && Preferences.Details);
        var over = has && !beside && peeks && Stage.Width < RoomForSide;
        SideButton.IsEnabled = has && page?.Needs != true;
        Grid.SetColumn(Side, over ? 0 : 1);
        Grid.SetColumnSpan(Side, over ? 2 : 1);
        Side.HorizontalAlignment = over ? HorizontalAlignment.Right : HorizontalAlignment.Stretch;
        Side.Translation = new(0, 0, over ? 32 : 0);
        Side.Shadow = over ? (Microsoft.UI.Xaml.Media.Shadow)Application.Current.Resources["SoftShadow"] : null;
        var shows = beside || over;
        if (shows == (Side.Visibility == Visibility.Visible)) return;
        if (shows)
        {
            Side.Visibility = Visibility.Visible;
            if (moves) Controls.Motion.Enter(Side, 40, 0, Controls.Motion.Side);
            else Controls.Motion.Enter(Side, 0, 0, 1);
        }
        else if (moves) Controls.Motion.Leave(Side, Side.Width, 160, () => { if (!Preferences.Details || Stage.Width < RoomForSide && !peeks) Side.Visibility = Visibility.Collapsed; });
        else Side.Visibility = Visibility.Collapsed;
    }

    private void ToggleSide(object sender, RoutedEventArgs args)
    {
        if (Stage.Width < RoomForSide) { peeks = !peeks; FitSide(moves: true); }
        else ShowDetails(!Preferences.Details);
    }

    /// <summary>Whether the details stand beside the lists from now on.</summary>
    public void ShowDetails(bool on)
    {
        Preferences.Details = on;
        if (!Script.Active) Preferences.Save();
        FitSide(moves: true);
    }

    /// <summary>Something is filled in there now, so it has to be seen.</summary>
    public void ShowSide()
    {
        if (Side.Visibility == Visibility.Visible) return;
        if (Stage.Width < RoomForSide) { peeks = true; FitSide(moves: true); } else ShowDetails(true);
    }

    /// <summary>The name of the page stands where the page begins; in a narrow window the search is only its sign.</summary>
    private void FitBar()
    {
        var wide = Nav.IsPaneOpen && Nav.DisplayMode == NavigationViewDisplayMode.Expanded;
        BrandText.Visibility = wide ? Visibility.Visible : Visibility.Collapsed;
        Brand.Width = wide ? Math.Max(120, 222 * Preferences.Zoom - 48) : 28;
        var roomy = Room.ActualWidth >= RoomForSearch;
        SearchButton.Width = roomy ? 220 : 34;
        SearchText.Visibility = SearchKeyText.Visibility = roomy ? Visibility.Visible : Visibility.Collapsed;
        PlaceText.MaxWidth = Math.Max(120, Room.ActualWidth - (wide ? 222 : 76) - (roomy ? 700 : 460));
    }

    private DateTimeOffset left = DateTimeOffset.Now;

    /// <summary>What happens while the window is left is news when somebody comes back, but not after a glance at something else.</summary>
    private void Look(bool isActive)
    {
        if (Model.IsDemo) return;
        if (!isActive) { left = DateTimeOffset.Now; Preferences.Looked = left; }
        else if (DateTimeOffset.Now - left > TimeSpan.FromMinutes(1)) Model.Looked = left;
    }

    /// <summary>The color somebody has chosen for Windows is used where one types and for the frame of the focus, nowhere else.</summary>
    private static void Accent()
    {
        if (Controls.Paint.HighContrast) return;
        var settings = new global::Windows.UI.ViewManagement.UISettings();
        foreach (var theme in new[] { ElementTheme.Dark, ElementTheme.Light })
            if (Controls.Paint.Find("Focus", theme) is Microsoft.UI.Xaml.Media.SolidColorBrush focus)
                focus.Color = settings.GetColorValue(theme == ElementTheme.Dark ? global::Windows.UI.ViewManagement.UIColorType.AccentLight2 : global::Windows.UI.ViewManagement.UIColorType.AccentDark1);
    }

    private void SearchKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { args.Handled = true; Find(""); }
    private void AddKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { args.Handled = true; AddServer(); }
    private void BackKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { args.Handled = true; Back(); }
    private void ForwardKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { args.Handled = true; Forward(); }
    private void JobsKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { args.Handled = true; ShowJobs(); }
    private void FilterKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { if (Page is ServersPage page) { args.Handled = true; page.Find(); } }
    /// <summary>The places with a number key, in the order of the side bar.</summary>
    private static readonly (string Page, string Title, string Glyph, string Also)[] Places =
    [
        ("home", "Overview", "\uF0E2", ""), ("servers", "Servers", "\uE977", ""), ("activity", "Activity", "\uE9D9", ""), ("updates", "Updates", "\uE896", ""), ("approvals", "Approvals", "\uE930", ""),
        ("terminal", "Terminal", "\uE756", ""), ("files", "Files", "\uE8B7", ""), ("tunnels", "Tunnels", "\uE71B", "port forward ssh"), ("automation", "Automation", "\uE9F5", ""),
    ];

    private void PageKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args)
    {
        args.Handled = true;
        if (Model.Setup.Kind == SetupKind.Ready) Go(Places[sender.Key - VirtualKey.Number1].Page);
    }

    // Search

    /// <summary>Opens the search, with some text already in it.</summary>
    public void Find(string text)
    {
        if (Model.Setup.Kind == SetupKind.Ready && !busyDialog) Search.Open(text);
    }

    private void OpenSearch(object sender, RoutedEventArgs args) => Find("");
    private void AddClicked(object sender, RoutedEventArgs args) => AddServer();
    private void AddOpening(object? sender, object args) => (AddPlaybook.Visibility, AddTunnel.Visibility) = (Model.Books.IsThere ? Visibility.Visible : Visibility.Collapsed, Model.Has("tunnels") && Model.Servers.Count > 0 ? Visibility.Visible : Visibility.Collapsed);
    private void AddTunnelClicked(object sender, RoutedEventArgs args) => Go("tunnel:");
    private void AddPlaybookClicked(object sender, RoutedEventArgs args)
    {
        Preferences.Playbooks = "fleet";
        Go("playbooks");
        ((Page as AutomationPage)?.Now as PlaybooksPage)?.Make();
    }

    internal void EndSearch() => Search.Close();

    private IEnumerable<Finding> Findings()
    {
        Finding Else(string glyph, string title, string about, Action action, string keys = "") => new(FindingKind.Else, glyph, title, about, action, keys);
        foreach (var server in Model.Servers)
        {
            var name = server.Name;
            Finding On(string glyph, string title, string about, Action action) => new(FindingKind.OnServer, glyph, title, about, action, server: name);
            var health = server.Health == Health.Ok && Model.Insight(name) is not null ? Health.Attention : server.Health;
            yield return new(FindingKind.Server, "", name, string.Join(", ", new[] { server.Doing, server.Group }.Where(t => t.Length > 0)), () => Open(name), health: health);
            if (health == Health.Offline) { yield return On("\uE72C", "Reconnect", "", () => Model.Reconnect(name)); continue; }
            if (Model.HasTerminal(name)) yield return On("\uE756", "Open a shell", "", () => OpenTerminal(name));
            yield return On("\uE8B7", "Browse files", "", () => Go("files:" + name));
            if (Model.HasTunnels(name)) yield return On("\uE71B", "Open a tunnel", "", () => Go("tunnel:" + name));
            if (Model.Has("guards") && !server.IsWindows) yield return new(FindingKind.OnServer, "\uE72E", "Try something risky", "goes back by itself", () => _ = Present(new GuardDialog(name)), server: name) { Also = "guard undo dead man" };
            yield return On("\uE8A5", "Read logs", "", () => Open(name, Part.Logs));
            var updates = UpdateRow.Of(server, Model.Jobs.Runs).Count;
            if (Model.Jobs.Can("install-updates", name) && updates > 0) yield return On("\uE896", updates == 1 ? "Install one update" : $"Install {updates} updates", "asks first", () => Model.Jobs.Ask("install-updates", [name]));
            if (Model.Jobs.Can("service", name)) yield return On("\uE9F5", "Restart a service", "asks which", () => Model.Jobs.Ask("service", [name], ("action", "restart")));
            if (Model.Jobs.Can("restart", name)) yield return On("\uE777", "Restart", "asks first", () => Model.Jobs.Ask("restart", [name]));
        }
        // Other words that people look for it with come after what is shown.
        foreach (var (at, (page, title, glyph, also)) in Places.Index()) if (page != "tunnels" || Model.Has("tunnels")) yield return new(FindingKind.Else, glyph, title, "", () => Go(page), $"Ctrl+{at + 1}") { Also = also };
        foreach (var (page, title, about, also, glyph, feature) in new[]
        {
            ("schedules", "Schedules", "Automation", "cron timer nightly", "\uE9F5", "schedules"), ("jobs", "Background jobs", "Automation", "nohup long running", "\uE9F5", "jobs"),
            ("access", "Access", "Security", "token permission agent", "\uEA18", "tokens"), ("secrets", "Secrets", "Security", "password credentials", "\uEA18", "secrets"), ("rules", "Rules", "Security", "policy forbid deny", "\uEA18", "rules"),
            ("keys", "Keys", "Security", "ssh rotate post-quantum", "\uEA18", "keys"), ("log", "Audit log", "Security", "who did what history", "\uEA18", "log"),
            ("scripts", "Scripts", "Automation", "automation shell", "\uE9F5", "scripts"), ("templates", "Templates", "Automation", "kind of server", "\uE9F5", "templates"),
            ("settings:notifications", "Tell a chat when something happens", "Settings", "slack webhook notification", "\uE713", "notify"), ("settings:warnings", "Change when Fleet warns", "Settings", "limit threshold alert", "\uE713", "alerts"),
            ("settings:helpers", "Teach an AI helper to use Fleet", "Settings", "claude codex skill agent", "\uE713", "helpers"), ("settings:fleet", "All settings of Fleet", "Settings", "config", "\uE713", "settings"),
        }) if (Model.Has(feature)) yield return new(FindingKind.Else, glyph, title, about, () => Go(page)) { Also = also };
        foreach (var group in Model.Groups) yield return Else("\uE81E", group, "group", () => Go("group:" + group));
        foreach (var book in Model.Books.Library.Playbooks) yield return Else("\uE82D", book.Heading, "playbook", () => OpenBook(Model.Books, book.Path));
        foreach (var book in Model.Playbooks.Library.Playbooks) yield return Else("\uE82D", book.Name, "Ansible playbook", () => OpenBook(Model.Playbooks, book.Path));
        foreach (var item in Model.Features.Schedules.Schedules ?? []) yield return new(FindingKind.Else, "\uE9F5", item.Name, $"schedule on {item.Server}", () => Go("schedules")) { Also = item.Command };
        foreach (var tunnel in Model.Features.Tunnels) yield return Else("\uE71B", tunnel.Name, $"tunnel to {tunnel.Server}:{tunnel.Port}", () => Go("tunnels"));
        foreach (var secret in Model.Features.Secrets) yield return Else("\uE72E", secret.Name, "secret", () => Go("secrets"));
        foreach (var script in Model.Features.Scripts) yield return new(FindingKind.Else, "\uE943", script.Heading, "script", () => Go("scripts")) { Also = script.Name };
        if (Model.Has("backups")) yield return new(FindingKind.Else, "\uE74E", "Back up Fleet now", "", () => Model.Attempt(async () => { if (Model.Client is { } client) await client.MakeBackup(); }, "Fleet is backed up")) { Also = "export save" };
        if (Model.Jobs.Offer("check-updates") is not null) yield return Else("\uE721", "Look for updates on all servers", "", () => { Go("updates"); LookForUpdates(); });
        if (Model.Jobs.Offer("compare") is not null) yield return Else("\uF57C", "Compare servers", "", () => Go("compare"));
        yield return Else("\uE943", "Run a command on several servers", "", () => Go("run"));
        yield return Else("\uE710", "Add a server", "", AddServer, "Ctrl+N");
        yield return Else("\uE713", "Settings", "", () => Go("settings"));
    }

    // Questions

    /// <summary>
    /// Does something that the rules may want a yes for. Then all is shown that the yes would agree
    /// to, and only after it the same is asked again. Without a yes it was cancelled.
    /// </summary>
    public async Task Carry(Func<FleetClient, bool, Task> work, string about = "")
    {
        if (Model.Client is not { } client) throw new FleetError(0, "offline", "Connect to Fleet to do this");
        try { await work(client, false); }
        catch (FleetError wants) when (wants.WantsConfirmation)
        {
            if (!await Agree(wants, about)) throw new OperationCanceledException();
            await work(client, true);
        }
    }

    private async Task<bool> Agree(FleetError wants, string about)
    {
        var all = new StackPanel { Width = 440, Children = { new TextBlock { Text = Model.Servers.Any(s => wants.Message.StartsWith(s.Name, StringComparison.Ordinal)) ? wants.Message : Fields.Capital(wants.Message), Style = Controls.Paint.Style("Reading"), IsTextSelectionEnabled = true } } };
        if (wants.Hint is { } hint) all.Children.Add(Inputs.About(hint, above: 6));
        foreach (var condition in wants.Conditions) all.Children.Add(Pane.Field(condition.Label, new TextBlock { Text = condition.Value, Style = Controls.Paint.Style(condition.Code ? "Code" : "Plain"), TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true }, above: 12));
        if (about.Length > 0 && wants.Conditions.Count == 0) all.Children.Add(new TextBlock { Text = about, Style = Controls.Paint.Style("Code"), TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true, Margin = new Thickness(0, 12, 0, 0) });
        var dialog = new ContentDialog
        {
            Title = "Continue?", Content = new ScrollViewer { Style = Controls.Paint.Style("PageScroller"), Content = all }, PrimaryButtonText = "Continue", CloseButtonText = "Cancel",
            DefaultButton = ContentDialogButton.Close, Style = Controls.Paint.Style("DefaultContentDialogStyle"),
        };
        return await Present(dialog) == ContentDialogResult.Primary;
    }

    /// <summary>Shows a dialog, unless there is one already.</summary>
    internal async Task<ContentDialogResult> Present(ContentDialog dialog)
    {
        if (busyDialog || Model.Setup.Kind != SetupKind.Ready) return ContentDialogResult.None;
        busyDialog = true;
        try
        {
            (dialog.XamlRoot, dialog.RequestedTheme) = (Root.XamlRoot, Root.ActualTheme);
            return await Show(dialog);
        }
        // Most of those who ask do not wait for the answer.
        catch (Exception problem) { Model.Report(problem); return ContentDialogResult.None; }
        finally { busyDialog = false; }
    }

    public async void AddServer()
    {
        if (busyDialog || Model.Setup.Kind != SetupKind.Ready) return;
        busyDialog = true;
        try
        {
            var dialog = new AddServerDialog { XamlRoot = Root.XamlRoot, RequestedTheme = Root.ActualTheme };
            await Show(dialog);
            if (dialog.Added is not { } name) return;
            Model.Notice = new($"{name} is part of the fleet");
            busyDialog = false;
            Open(name);
            // What had the focus before the dialog is gone with its page, so Windows moves it to the lower edge.
            await Task.Delay(150);
            if (ReferenceEquals(FocusManager.GetFocusedElement(Root.XamlRoot), StateButton)) { wasInside = true; Land(); }
        }
        finally { busyDialog = false; }
    }

    /// <summary>A question with a yes. There is only ever one dialog.</summary>
    public async Task<bool> Confirm(string title, string text, string yes)
    {
        if (busyDialog) return false;
        busyDialog = true;
        try
        {
            var dialog = new ContentDialog
            {
                Title = title, Content = new TextBlock { Text = text, TextWrapping = TextWrapping.Wrap }, PrimaryButtonText = yes, CloseButtonText = "Cancel",
                DefaultButton = ContentDialogButton.Close, XamlRoot = Root.XamlRoot, RequestedTheme = Root.ActualTheme, Style = Controls.Paint.Style("DefaultContentDialogStyle"),
            };
            return await Show(dialog) == ContentDialogResult.Primary;
        }
        finally { busyDialog = false; }
    }

    /// <summary>Shows the beginning of a text file.</summary>
    public async Task Read(string server, FileEntry entry)
    {
        if (busyDialog || Model.Client is not { } client) return;
        busyDialog = true;
        try { await Show(new ReaderDialog(client, server, entry) { XamlRoot = Root.XamlRoot, RequestedTheme = Root.ActualTheme }); }
        finally { busyDialog = false; }
    }

    /// <summary>Shows a text file that comes with the app.</summary>
    public async Task Read(string title, string file)
    {
        if (busyDialog) return;
        busyDialog = true;
        try { await Show(new ReaderDialog(title, file) { XamlRoot = Root.XamlRoot, RequestedTheme = Root.ActualTheme }); }
        finally { busyDialog = false; }
    }

    /// <summary>Shows a text that can be changed. Save answers what is wrong with it, or null; until then it stays open.</summary>
    public async Task EditText(string title, string text, string wrong, Func<string, Task<string?>> save)
    {
        if (busyDialog) return;
        busyDialog = true;
        try
        {
            var dialog = ReaderDialog.Of(title, text, wrong, save);
            (dialog.XamlRoot, dialog.RequestedTheme) = (Root.XamlRoot, Root.ActualTheme);
            await Show(dialog);
        }
        finally { busyDialog = false; }
    }

    /// <summary>Asks for a name; null when it was cancelled.</summary>
    public async Task<string?> Ask(string title, string text, string yes)
    {
        if (busyDialog) return null;
        busyDialog = true;
        try
        {
            var box = new TextBox { Text = text, IsSpellCheckEnabled = false, MinWidth = 340 };
            AutomationProperties.SetName(box, "Name");
            var dialog = new ContentDialog
            {
                Title = title, Content = box, PrimaryButtonText = yes, CloseButtonText = "Cancel", IsPrimaryButtonEnabled = text.Length > 0,
                DefaultButton = ContentDialogButton.Primary, XamlRoot = Root.XamlRoot, RequestedTheme = Root.ActualTheme, Style = Controls.Paint.Style("DefaultContentDialogStyle"),
            };
            box.TextChanged += (_, _) => dialog.IsPrimaryButtonEnabled = box.Text.Trim().Length > 0;
            // Without its ending, which one rarely wants to change.
            box.Loaded += (_, _) => { box.Focus(FocusState.Programmatic); box.Select(0, text.LastIndexOf('.') is var dot and > 0 ? dot : text.Length); };
            return await Show(dialog) == ContentDialogResult.Primary ? box.Text.Trim() : null;
        }
        finally { busyDialog = false; }
    }

    /// <summary>Does what an insight suggests.</summary>
    public void Act(Insight insight, InsightStep step)
    {
        if (Model.Act(insight, step)) return;
        switch (step.Id)
        {
            case "open-files" when insight.Server.Length > 0: Open(insight.Server, Part.Files); break;
            case "view-logs" when insight.Server.Length > 0: Open(insight.Server, Part.Logs); break;
            case "open-terminal" when Model.HasTerminal(insight.Server): OpenTerminal(insight.Server); break;
            case "history": Go("activity"); break;
            case "review-approval": Go("approvals"); break;
            case "answer" when step.Run is { } run: OpenRun(run); break;
        }
    }
}

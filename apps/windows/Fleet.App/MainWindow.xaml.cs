// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Views;
using Microsoft.UI;
using Microsoft.UI.Dispatching;
using Microsoft.UI.Windowing;
using Microsoft.UI.Xaml.Controls.Primitives;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Media.Animation;
using Microsoft.UI.Xaml.Navigation;
using Windows.Graphics;

namespace Fleet.App;

/// <summary>Something the search can find.</summary>
public sealed partial class Finding(string glyph, string title, string hint, Action action)
{
    public string Glyph { get; } = glyph;
    public string Title { get; } = title;
    public string Hint { get; } = hint;
    public void Do() => action();
}

public sealed partial class MainWindow : Window
{
    private readonly Notifier notifier = new();
    private readonly DispatcherQueueTimer hush;
    private Tray? tray;
    private TrayWindow? overview;
    private bool quitting, restarting, busyDialog;

    public MainWindow()
    {
        Current = this;
        Preferences = Script.Active ? new Preferences() : Preferences.Load();
        Model = new AppModel(Script.Demo, Preferences);
        Model.Jobs.Asked = AskJob;
        Model.Jobs.Started += ShowJobs;
        Model.Jobs.PropertyChanged += (_, _) => ShowProgress();
        Updater = new Updater(Preferences);
        Updater.PropertyChanged += (_, _) => ShowUpdate();
        InitializeComponent();
        ExtendsContentIntoTitleBar = true;
        SetTitleBar(Bar);
        ShowProgress();
        AppWindow.SetIcon(Path.Combine(AppContext.BaseDirectory, "Assets", "Fleet.ico"));
        AppWindow.TitleBar.PreferredHeightOption = TitleBarHeightOption.Tall;
        if (AppWindow.Presenter is OverlappedPresenter presenter) (presenter.PreferredMinimumWidth, presenter.PreferredMinimumHeight) = ((int)(980 * Scale), (int)(640 * Scale));
        Place();

        hush = DispatcherQueue.CreateTimer();
        hush.IsRepeating = false;
        hush.Tick += (_, _) => { if (Model.Notice is { IsProgress: false }) Model.Notice = null; };
        Activated += (_, args) =>
        {
            IsActive = args.WindowActivationState != WindowActivationState.Deactivated;
            ActiveChanged?.Invoke(IsActive);
            if (IsActive && Page is (Views.PlaybooksPage or Views.BookPage)) { Model.Books.LookAgain(); Model.Playbooks.LookAgain(); }
        };
        AppWindow.Closing += Close;
        // The back button of a mouse.
        Root.AddHandler(UIElement.PointerPressedEvent, new PointerEventHandler((_, args) =>
        {
            if (args.GetCurrentPoint(Root).Properties.IsXButton1Pressed) { Back(); args.Handled = true; }
        }), handledEventsToo: true);
        Welcome.Continued += Model.Continue;
        Model.PropertyChanged += Changed;
        Search.Asked = Findings;
        Root.ActualThemeChanged += (_, _) => Redraw();
        contrast = Microsoft.UI.System.ThemeSettings.CreateForWindowId(AppWindow.Id);
        contrast.Changed += (_, _) => Redraw();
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
    internal Page? Page => Pages.Content as Page;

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
        Remember();
        foreach (var window in terminals.Values.ToList()) window.Close();
        tray?.Dispose();
        notifier.Stop();
        Updater.Finish(restart: restarting);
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

    /// <summary>Everything in the colors that hold now. A page that is only kept is made anew when it is needed.</summary>
    private void Redraw()
    {
        Controls.Paint.Theme = Preferences.ElementTheme == ElementTheme.Default ? Root.ActualTheme : Preferences.ElementTheme;
        Pages.CacheSize = 0;
        Pages.CacheSize = 4;
        Light();
        DispatcherQueue.TryEnqueue(Microsoft.UI.Dispatching.DispatcherQueuePriority.Low, () => Controls.Paint.Redraw(Root));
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
            case nameof(AppModel.Servers): ShowServers(); ShowTray(); break;
            case nameof(AppModel.Insights) or nameof(AppModel.Approvals): ShowBadges(); ShowTray(); break;
            case nameof(AppModel.Online): ShowState(); break;
            case nameof(AppModel.Notice): ShowNotice(); break;
        }
    }

    private void ShowSetup()
    {
        var ready = Model.Setup.Kind == SetupKind.Ready;
        if (!ready) Welcome.Show(Model.Setup);
        Welcome.Visibility = ready ? Visibility.Collapsed : Visibility.Visible;
        Nav.Visibility = Tools.Visibility = ready ? Visibility.Visible : Visibility.Collapsed;
        Bar.IsPaneToggleButtonVisible = ready;
        Bar.IsBackButtonVisible = ready && Pages.CanGoBack;
    }

    private void ShowState()
    {
        State.Health = Model.Online ? Health.Ok : Health.Pending;
        StateText.Visibility = Nav.IsPaneOpen ? Visibility.Visible : Visibility.Collapsed;
        StateText.Text = Model.Online ? "Connected" : "Connecting again";
        ToolTipService.SetToolTip(State, StateText.Text);
    }

    /// <summary>The groups in the menu, each with its number of servers.</summary>
    private void ShowServers()
    {
        var groups = Model.Groups;
        // Without their names the groups would all look the same.
        var shows = Nav.IsPaneOpen ? Visibility.Visible : Visibility.Collapsed;
        GroupsHeader.Visibility = groups.Count > 0 ? shows : Visibility.Collapsed;
        var first = Nav.MenuItems.IndexOf(GroupsHeader) + 1;
        for (var i = 0; i < groups.Count; i++)
        {
            if (first + i >= Nav.MenuItems.Count) Nav.MenuItems.Add(new NavigationViewItem { Icon = new FontIcon { Glyph = "\uE81E" } });
            var item = (NavigationViewItem)Nav.MenuItems[first + i];
            item.Visibility = shows;
            var count = Model.In(groups[i]).Count;
            (item.Tag, item.Content) = ("group:" + groups[i], groups[i]);
            AutomationProperties.SetName(item, $"{groups[i]}, {(count == 1 ? "1 server" : $"{count} servers")}");
        }
        while (Nav.MenuItems.Count > first + groups.Count) Nav.MenuItems.RemoveAt(Nav.MenuItems.Count - 1);
        ShowBadges();
    }

    private void ShowBadges()
    {
        int troubled = Model.About(Model.Servers).Count, waiting = Model.Waiting, asking = Model.Books.Questions.Count;
        var behind = Model.Jobs.Behind;
        if (UpdatesItem.InfoBadge?.Value != behind) UpdatesItem.InfoBadge = behind > 0 ? new InfoBadge { Value = behind, Style = Controls.Paint.Style("CountBadge") } : null;
        AutomationProperties.SetName(UpdatesItem, behind > 0 ? $"Updates, {(behind == 1 ? "one server has" : $"{behind} servers have")} some" : "Updates");
        if (PlaybooksItem.InfoBadge?.Value != asking) PlaybooksItem.InfoBadge = asking > 0 ? new InfoBadge { Value = asking, Style = Controls.Paint.Style("CountBadge") } : null;
        AutomationProperties.SetName(PlaybooksItem, asking > 0 ? $"Playbooks, {(asking == 1 ? "one waits" : $"{asking} wait")} for your answer" : "Playbooks");
        (ApprovalsBadge.Value, ApprovalsBadge.Visibility) = (waiting, waiting > 0 ? Visibility.Visible : Visibility.Collapsed);
        AutomationProperties.SetName(HomeItem, troubled > 0 ? $"Overview, {Model.Headline().Title}" : "Overview");
        AutomationProperties.SetName(ApprovalsItem, waiting > 0 ? $"Approvals, {waiting} waiting" : "Approvals");
    }

    private void NavLoaded(object sender, RoutedEventArgs args) { Light(); ShowUpdate(); ShowServers(); }
    private void PaneChanged(NavigationView sender, object args)
    {
        ShowServers();
        ShowState();
    }

    // What goes on

    private Flyout? jobs;

    /// <summary>How far everything is, in the title bar, and how many servers have updates.</summary>
    private void ShowProgress()
    {
        var active = Model.Jobs.Active.Any();
        (JobsIcon.Visibility, JobsRing.Visibility) = active ? (Visibility.Collapsed, Visibility.Visible) : (Visibility.Visible, Visibility.Collapsed);
        // A ring without any arc would look like nothing.
        JobsRing.Value = Math.Max(0.06, Model.Jobs.Progress);
        AutomationProperties.SetName(JobsButton, active ? $"Going on, {Model.Jobs.Progress.Percent()} done" : "What was done");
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
            jobs = new Flyout { Content = new JobsView(this), FlyoutPresenterStyle = look, Placement = FlyoutPlacementMode.BottomEdgeAlignedRight };
        }
        if (jobs.Content is FrameworkElement list) list.RequestedTheme = Root.ActualTheme;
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
            open = dialog;
            return await Controls.Dialogs.Show(dialog) == ContentDialogResult.Primary ? dialog.Answered : null;
        }
        finally { (busyDialog, open) = (false, null); }
    }

    /// <summary>The question that is open, for the pictures and the test.</summary>
    internal ContentDialog? open;

    // Terminals

    private readonly Dictionary<string, TerminalWindow> terminals = [];

    /// <summary>The terminal of a server, in a window of its own. It is there once for each server.</summary>
    public void OpenTerminal(string server)
    {
        if (!terminals.TryGetValue(server, out var window))
        {
            terminals[server] = window = new TerminalWindow(this, server);
            window.Closed += (_, _) => terminals.Remove(server);
        }
        window.Activate();
    }

    internal TerminalWindow? Terminal(string server) => terminals.GetValueOrDefault(server);

    /// <summary>A dot on Settings while there is a new version of the app.</summary>
    private void ShowUpdate()
    {
        if (Nav.SettingsItem is NavigationViewItem settings) settings.InfoBadge = Updater.HasNews ? new InfoBadge { Style = Controls.Paint.Style("AttentionDotInfoBadgeStyle") } : null;
    }

    private void ShowTray() => tray?.Show(Model.Setup.Kind == SetupKind.Ready ? $"Fleet: {Model.Headline().Title}" : $"Fleet: {Model.Setup.Title}", Model.Setup.Kind == SetupKind.Ready && Model.About(Model.Servers).Count > 0);

    private void ShowNotice()
    {
        hush.Stop();
        if (Model.Notice is not { } notice) { (Message.IsOpen, MessageFrame.Visibility) = (false, Visibility.Collapsed); return; }
        (Message.Title, Message.Message) = (notice.Text, notice.Hint ?? "");
        Message.Severity = notice.IsProblem ? InfoBarSeverity.Error : notice.IsProgress ? InfoBarSeverity.Informational : InfoBarSeverity.Success;
        (Message.IsOpen, MessageFrame.Visibility) = (true, Visibility.Visible);
        if (notice.IsProgress) return;
        hush.Interval = TimeSpan.FromSeconds(notice.IsProblem ? 12 : 4);
        hush.Start();
    }

    private void MessageClosed(InfoBar sender, InfoBarClosedEventArgs args) { if (args.Reason == InfoBarCloseReason.CloseButton) Model.Notice = null; }

    // Going places

    /// <summary>To one of the pages: home, activity, updates, compare, run, playbooks, approvals, settings or group:NAME.</summary>
    public void Go(string page)
    {
        var (type, group) = page switch
        {
            "activity" => (typeof(ActivityPage), null),
            "updates" => (typeof(UpdatesPage), null),
            "compare" => (typeof(ComparePage), null),
            "run" => (typeof(RunPage), null),
            "playbooks" => (typeof(PlaybooksPage), null),
            "approvals" => (typeof(ApprovalsPage), null),
            "settings" => (typeof(SettingsPage), null),
            _ => (typeof(FleetPage), page.StartsWith("group:", StringComparison.Ordinal) ? page[6..] : null),
        };
        if (Pages.CurrentSourcePageType == type && shown == page) return;
        coming = page;
        Model.Mark([]);
        Pages.Navigate(type, group, new EntranceNavigationTransitionInfo());
    }

    /// <summary>To one server, or a part of its page. Every server gets a page of its own.</summary>
    public void Open(string server, Part part = Part.Summary, string? folder = null)
    {
        if (shown == "server:" + server && Page is ServerPage page) { page.Choose(part); return; }
        coming = "server:" + server;
        Model.Mark([]);
        Pages.Navigate(typeof(ServerPage), new ServerPlace(server, part, folder), Controls.Paint.Moves ? new DrillInNavigationTransitionInfo() : new SuppressNavigationTransitionInfo());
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
        coming = place;
        Model.Mark([]);
        Pages.Navigate(typeof(BookPage), books, Controls.Paint.Moves ? new DrillInNavigationTransitionInfo() : new SuppressNavigationTransitionInfo());
    }

    private string shown = "", coming = "";
    private readonly Stack<string> behind = new();

    private void Navigated(object sender, NavigationEventArgs args)
    {
        if (args.NavigationMode == NavigationMode.Back) shown = behind.Pop();
        else
        {
            if (shown.Length > 0) behind.Push(shown);
            shown = coming;
        }
        Bar.IsBackButtonVisible = Pages.CanGoBack && Model.Setup.Kind == SetupKind.Ready;
        // A server belongs to the group it was opened from, else to the overview.
        var place = shown;
        if (shown.StartsWith("server:", StringComparison.Ordinal)) place = behind.FirstOrDefault(p => !p.StartsWith("server:", StringComparison.Ordinal)) is { } from && from.StartsWith("group:", StringComparison.Ordinal) ? from : "home";
        if (shown.StartsWith("book:", StringComparison.Ordinal)) place = "playbooks";
        chosen = place;
        Light();
        Nav.SelectedItem = place == "settings" ? Nav.SettingsItem : Nav.MenuItems.OfType<NavigationViewItem>().FirstOrDefault(i => (string?)i.Tag == place) ?? HomeItem;
    }

    private string chosen = "home";

    /// <summary>The sign of the chosen entry is orange.</summary>
    private void Light()
    {
        foreach (var item in Nav.MenuItems.Append(Nav.SettingsItem).OfType<NavigationViewItem>())
        {
            if (item.Icon is not { } icon) continue;
            if (ReferenceEquals(item, Nav.SettingsItem) ? chosen == "settings" : (string?)item.Tag == chosen) icon.Foreground = Controls.Paint.Brush(Controls.Paint.HighContrast ? "InkChosen" : "InkAccent", Root.ActualTheme); else icon.ClearValue(IconElement.ForegroundProperty);
        }
    }

    private void Navigate(NavigationView sender, NavigationViewItemInvokedEventArgs args) => Go(args.IsSettingsInvoked ? "settings" : (string)args.InvokedItemContainer.Tag);
    private void BarBack(TitleBar sender, object args) => Back();
    private void Back() { if (Pages.CanGoBack) Pages.GoBack(); }
    private void TogglePane(TitleBar sender, object args) => Nav.IsPaneOpen = !Nav.IsPaneOpen;

    private void SearchKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { args.Handled = true; Find(""); }
    private void AddKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { args.Handled = true; AddServer(); }
    private void BackKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { args.Handled = true; Back(); }
    private void PageKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args)
    {
        args.Handled = true;
        if (Model.Setup.Kind == SetupKind.Ready) Go(new[] { "home", "activity", "updates", "compare", "playbooks", "approvals" }[sender.Key - Windows.System.VirtualKey.Number1]);
    }

    // Search

    /// <summary>Opens the search, with some text already in it.</summary>
    public void Find(string text)
    {
        if (Model.Setup.Kind == SetupKind.Ready && !busyDialog) Search.Open(text);
    }

    private void OpenSearch(object sender, RoutedEventArgs args) => Find("");
    private void AddClicked(object sender, RoutedEventArgs args) => AddServer();

    internal void EndSearch() => Search.Close();

    private IEnumerable<Finding> Findings()
    {
        foreach (var server in Model.Servers)
        {
            var name = server.Name;
            yield return new("\uE977", name, server.Doing, () => Open(name));
            if (server.Health == Health.Offline) yield return new("\uE703", $"Reconnect {name}", "", () => Model.Reconnect(name));
            yield return new("\uE8B7", $"Files on {name}", "", () => Open(name, Part.Files));
            if (Model.Jobs.Can("install-updates", name)) yield return new("\uE896", $"Install updates on {name}…", "", () => Model.Jobs.Ask("install-updates", [name]));
            if (Model.Jobs.Can("restart", name)) yield return new("\uE777", $"Restart {name}…", "", () => Model.Jobs.Ask("restart", [name]));
            if (Model.HasTerminal(name)) yield return new("\uE756", $"Terminal on {name}", "", () => OpenTerminal(name));
        }
        foreach (var book in Model.Playbooks.Library.Playbooks) yield return new("\uE82D", book.Name, "Ansible playbook", () => OpenBook(Model.Playbooks, book.Path));
        foreach (var book in Model.Books.Library.Playbooks) yield return new("\uE82D", book.Heading, "Playbook", () => OpenBook(Model.Books, book.Path));
        if (Model.Jobs.Offer("check-updates") is not null) yield return new("\uE896", "Look for updates on all servers", "Ctrl+3", () => { Go("updates"); LookForUpdates(); });
        if (Model.Jobs.Offer("compare") is not null) yield return new("\uF57C", "Compare servers", "Ctrl+4", () => Go("compare"));
        yield return new("\uE710", "Add a server", "Ctrl+N", AddServer);
        yield return new("\uE713", "Settings", "", () => Go("settings"));
        yield return new("\uE943", "Run a command…", "For engineers", () => Go("run"));
    }

    // Questions

    public async void AddServer()
    {
        if (busyDialog || Model.Setup.Kind != SetupKind.Ready) return;
        busyDialog = true;
        try
        {
            var dialog = new AddServerDialog { XamlRoot = Root.XamlRoot, RequestedTheme = Root.ActualTheme };
            open = dialog;
            await Controls.Dialogs.Show(dialog);
            if (dialog.Added is not { } name) return;
            Model.Notice = new($"{name} is part of the fleet");
            Open(name);
        }
        finally { (busyDialog, open) = (false, null); }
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
            return await Controls.Dialogs.Show(dialog) == ContentDialogResult.Primary;
        }
        finally { busyDialog = false; }
    }

    /// <summary>Shows the beginning of a text file.</summary>
    public async Task Read(string server, FileEntry entry)
    {
        if (busyDialog || Model.Client is not { } client) return;
        busyDialog = true;
        try { await Controls.Dialogs.Show(new ReaderDialog(client, server, entry) { XamlRoot = Root.XamlRoot, RequestedTheme = Root.ActualTheme }); }
        finally { busyDialog = false; }
    }

    /// <summary>Shows a text file that comes with the app.</summary>
    public async Task Read(string title, string file)
    {
        if (busyDialog) return;
        busyDialog = true;
        try { await Controls.Dialogs.Show(new ReaderDialog(title, file) { XamlRoot = Root.XamlRoot, RequestedTheme = Root.ActualTheme }); }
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
            await Controls.Dialogs.Show(dialog);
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
            // The name without its ending, as in Explorer.
            box.Loaded += (_, _) => { box.Focus(FocusState.Programmatic); box.Select(0, text.LastIndexOf('.') is var dot and > 0 ? dot : text.Length); };
            return await Controls.Dialogs.Show(dialog) == ContentDialogResult.Primary ? box.Text.Trim() : null;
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

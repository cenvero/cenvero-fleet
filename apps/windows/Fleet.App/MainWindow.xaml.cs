// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Views;
using Microsoft.UI;
using Microsoft.UI.Dispatching;
using Microsoft.UI.Windowing;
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
        Model = new AppModel(Script.Demo);
        Updater = new Updater(Preferences);
        Updater.PropertyChanged += (_, _) => ShowUpdate();
        InitializeComponent();
        ExtendsContentIntoTitleBar = true;
        SetTitleBar(Bar);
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
        };
        AppWindow.Closing += Close;
        // The back button of a mouse.
        Root.AddHandler(UIElement.PointerPressedEvent, new PointerEventHandler((_, args) =>
        {
            if (args.GetCurrentPoint(Root).Properties.IsXButton1Pressed) { Back(); args.Handled = true; }
        }), handledEventsToo: true);
        Welcome.Continued += Model.Continue;
        Model.PropertyChanged += Changed;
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
        notifier.Opened += server => DispatcherQueue.TryEnqueue(() => { Reveal(); if (server.Length > 0) Open(server); });
        notifier.Start();
        Model.InsightsRead += insights => notifier.Look(insights, IsActive, Preferences.Notify);
        tray = new Tray(Handle);
        tray.Clicked += () => (overview ??= new TrayWindow(this)).Toggle();
        tray.Open += Reveal;
        tray.Quit += Quit;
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
    public void Restart()
    {
        restarting = true;
        Quit();
    }

    public void Quit()
    {
        quitting = true;
        Remember();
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
        if (!Preferences.StayInTray || Model.Setup.Kind != SetupKind.Ready) { Quit(); return; }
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

    public void ApplyTheme()
    {
        var ready = Model.Setup.Kind == SetupKind.Ready;
        Root.RequestedTheme = Preferences.ElementTheme;
        // The welcome screen is dark, and so are the title and the buttons on it.
        Bar.RequestedTheme = ready ? ElementTheme.Default : ElementTheme.Dark;
        AppWindow.TitleBar.PreferredTheme = !ready || Preferences.Theme == "dark" ? TitleBarTheme.Dark : Preferences.Theme == "light" ? TitleBarTheme.Light : TitleBarTheme.UseDefaultAppMode;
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
        Nav.Visibility = Search.Visibility = ready ? Visibility.Visible : Visibility.Collapsed;
        Bar.IsPaneToggleButtonVisible = ready;
        Bar.IsBackButtonVisible = ready && Pages.CanGoBack;
    }

    private void ShowState()
    {
        State.Health = Model.Online ? Health.Ok : Health.Pending;
        StateText.Text = Model.Online ? "Connected" : "Connecting again";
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
            if (first + i >= Nav.MenuItems.Count) Nav.MenuItems.Add(new NavigationViewItem { Icon = new FontIcon { Glyph = "\uE8EC" } });
            var item = (NavigationViewItem)Nav.MenuItems[first + i];
            item.Visibility = shows;
            var count = Model.In(groups[i]).Count;
            if ((string?)item.Tag == "group:" + groups[i] && item.InfoBadge?.Value == count) continue;
            (item.Tag, item.Content) = ("group:" + groups[i], groups[i]);
            item.InfoBadge = new InfoBadge { Value = count, Style = Controls.Paint.Style("CountBadge") };
            AutomationProperties.SetName(item, $"{groups[i]}, {(count == 1 ? "1 server" : $"{count} servers")}");
        }
        while (Nav.MenuItems.Count > first + groups.Count) Nav.MenuItems.RemoveAt(Nav.MenuItems.Count - 1);
        ShowBadges();
    }

    private void ShowBadges()
    {
        int troubled = Model.About(Model.Servers).Count, waiting = Model.Waiting;
        (HomeBadge.Value, HomeBadge.Visibility) = (troubled, troubled > 0 ? Visibility.Visible : Visibility.Collapsed);
        (ApprovalsBadge.Value, ApprovalsBadge.Visibility) = (waiting, waiting > 0 ? Visibility.Visible : Visibility.Collapsed);
        AutomationProperties.SetName(HomeItem, troubled > 0 ? $"Fleet, {Model.Headline().Title}" : "Fleet");
        AutomationProperties.SetName(ApprovalsItem, waiting > 0 ? $"Approvals, {waiting} waiting" : "Approvals");
    }

    private void NavLoaded(object sender, RoutedEventArgs args) { ShowUpdate(); ShowServers(); }
    private void PaneChanged(NavigationView sender, object args) => ShowServers();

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

    /// <summary>To one of the pages: home, activity, run, playbooks, approvals, settings or group:NAME.</summary>
    public void Go(string page)
    {
        var (type, group) = page switch
        {
            "activity" => (typeof(ActivityPage), null),
            "run" => (typeof(RunPage), null),
            "playbooks" => (typeof(PlaybooksPage), null),
            "approvals" => (typeof(ApprovalsPage), null),
            "settings" => (typeof(SettingsPage), null),
            _ => (typeof(FleetPage), page.StartsWith("group:", StringComparison.Ordinal) ? page[6..] : null),
        };
        if (Pages.CurrentSourcePageType == type && shown == page) return;
        coming = page;
        Pages.Navigate(type, group, new EntranceNavigationTransitionInfo());
    }

    /// <summary>To one server.</summary>
    public void Open(string server)
    {
        if (shown == "server:" + server) return;
        coming = "server:" + server;
        Pages.Navigate(typeof(ServerPage), server, Controls.Paint.Moves ? new DrillInNavigationTransitionInfo() : new SuppressNavigationTransitionInfo());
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
        // A server belongs to the page it was opened from.
        var place = shown.StartsWith("server:", StringComparison.Ordinal) ? behind.FirstOrDefault(p => !p.StartsWith("server:", StringComparison.Ordinal)) ?? "home" : shown;
        Nav.SelectedItem = place == "settings" ? Nav.SettingsItem : Nav.MenuItems.OfType<NavigationViewItem>().FirstOrDefault(i => (string?)i.Tag == place) ?? HomeItem;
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
        if (Model.Setup.Kind == SetupKind.Ready) Go(new[] { "home", "activity", "run", "playbooks", "approvals" }[sender.Key - Windows.System.VirtualKey.Number1]);
    }

    // Search

    /// <summary>Opens the search, with some text already in it.</summary>
    public void Find(string text)
    {
        if (Model.Setup.Kind != SetupKind.Ready) return;
        Search.Text = text;
        Search.Focus(FocusState.Keyboard);
        Suggest();
    }

    internal void EndSearch()
    {
        (Search.Text, Search.IsSuggestionListOpen) = ("", false);
        Pages.Focus(FocusState.Programmatic);
    }

    private IEnumerable<Finding> Findings()
    {
        foreach (var server in Model.Servers)
        {
            yield return new("\uE977", server.Name, server.Doing, () => Open(server.Name));
            if (server.Health == Health.Offline) yield return new("\uE72C", $"Reconnect {server.Name}", "Command", () => Model.Reconnect(server.Name));
            else yield return new("\uE756", $"{(Model.HasTerminal(server.Name) ? "Terminal" : "Commands")} on {server.Name}", "Command", () => { TerminalFocus = true; Open(server.Name); });
        }
        foreach (var book in Model.Playbooks.Library.Playbooks) yield return new("\uE82D", book.Name, "Playbook", () => { Model.Playbooks.Choose(book.Path); Go("playbooks"); });
        yield return new("\uE710", "Add a server", "Ctrl+N", AddServer);
        yield return new("\uE756", "Run a command on many servers", "Ctrl+3", () => Go("run"));
        yield return new("\uE9D9", "Activity", "Ctrl+2", () => Go("activity"));
        yield return new("\uE713", "Settings", "", () => Go("settings"));
    }

    /// <summary>The next server page gives the keyboard to its terminal.</summary>
    internal bool TerminalFocus { get; set; }

    private void Suggest()
    {
        var words = Search.Text.Split(' ', StringSplitOptions.RemoveEmptyEntries);
        // Without a word: what one does most, not the first letters of the alphabet.
        var all = Findings().Where(f => Array.TrueForAll(words, w => $"{f.Title} {f.Hint}".Contains(w, StringComparison.CurrentCultureIgnoreCase)));
        Search.ItemsSource = (words.Length == 0 ? all.TakeLast(4).Concat(all.Where(f => f.Glyph == "\uE977")).Take(8) : all.OrderBy(f => !f.Title.StartsWith(words[0], StringComparison.CurrentCultureIgnoreCase)).Take(8)).ToList();
        Search.IsSuggestionListOpen = true;
    }

    private void SearchFocused(object sender, RoutedEventArgs args) => Suggest();
    private void SearchTyped(AutoSuggestBox sender, AutoSuggestBoxTextChangedEventArgs args) { if (args.Reason == AutoSuggestionBoxTextChangeReason.UserInput) Suggest(); }
    private void SearchChosen(AutoSuggestBox sender, AutoSuggestBoxSuggestionChosenEventArgs args) { /* only looked at; it is done when it is submitted */ }

    private void SearchSubmitted(AutoSuggestBox sender, AutoSuggestBoxQuerySubmittedEventArgs args)
    {
        if ((args.ChosenSuggestion ?? (Search.ItemsSource as List<Finding>)?.FirstOrDefault()) is not Finding finding) return;
        EndSearch();
        finding.Do();
    }

    // Questions

    public async void AddServer()
    {
        if (busyDialog || Model.Setup.Kind != SetupKind.Ready) return;
        busyDialog = true;
        try
        {
            var dialog = new AddServerDialog { XamlRoot = Root.XamlRoot, RequestedTheme = Root.ActualTheme };
            await dialog.ShowAsync();
            if (dialog.Added is not { } name) return;
            Model.Notice = new($"{name} is part of the fleet");
            Open(name);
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
            return await dialog.ShowAsync() == ContentDialogResult.Primary;
        }
        finally { busyDialog = false; }
    }

    /// <summary>Shows the beginning of a text file.</summary>
    public async Task Read(string server, FileEntry entry)
    {
        if (busyDialog || Model.Client is not { } client) return;
        busyDialog = true;
        try { await new ReaderDialog(client, server, entry) { XamlRoot = Root.XamlRoot, RequestedTheme = Root.ActualTheme }.ShowAsync(); }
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
            return await dialog.ShowAsync() == ContentDialogResult.Primary ? box.Text.Trim() : null;
        }
        finally { busyDialog = false; }
    }

    /// <summary>Does what an insight suggests.</summary>
    public void Act(Insight insight, InsightStep step)
    {
        if (Model.Act(insight, step)) return;
        switch (step.Id)
        {
            case "open-files" or "open-terminal" or "view-logs" when insight.Server.Length > 0:
                TerminalFocus = step.Id == "open-terminal";
                Open(insight.Server);
                break;
            case "history": Go("activity"); break;
            case "review-approval": Go("approvals"); break;
        }
    }
}

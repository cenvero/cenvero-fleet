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
        MakePlaces();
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
            if (IsActive && Page is (Views.PlaybooksPage or Views.BookPage)) { Model.Books.LookAgain(); Model.Playbooks.LookAgain(); }
        };
        AppWindow.Closing += Close;
        // The buttons of a mouse for back and forward.
        Root.AddHandler(UIElement.PointerPressedEvent, new PointerEventHandler((_, args) =>
        {
            var buttons = args.GetCurrentPoint(Root).Properties;
            if (args.GetCurrentPoint(Root).Timestamp == FilesPanel.Took) return;
            if (buttons.IsXButton1Pressed) { Back(); args.Handled = true; }
            if (buttons.IsXButton2Pressed) { Forward(); args.Handled = true; }
        }), handledEventsToo: true);
        Welcome.Continued += Model.Continue;
        Root.GotFocus += Focused;
        Model.PropertyChanged += Changed;
        Search.Asked = Findings;
        Controls.Bars.Opens(AddButton, Additions);
        // Windows itself went from light to dark. What was chosen here is drawn already.
        Root.ActualThemeChanged += (_, _) => { if (Controls.Paint.Theme != Root.ActualTheme) Redraw(); };
        contrast = Microsoft.UI.System.ThemeSettings.CreateForWindowId(AppWindow.Id);
        contrast.Changed += (_, _) => Redraw();
        if (Preferences.Looked is { } looked && !Model.IsDemo) Model.Looked = looked;
        ApplyTheme();
        ShowSetup();
        ShowBadges();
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
            int w = Math.Min((int)(1440 * Scale), area.Width * 94 / 100), h = Math.Min((int)(940 * Scale), area.Height * 94 / 100);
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

    /// <summary>
    /// The page that is shown gets the colors that hold now, with its details and its tools. The
    /// others get theirs when they are shown again: all at once would take a second and more, in
    /// which nothing answers and lists stay empty.
    /// </summary>
    private void Freshen()
    {
        if (Page is not { } page || drawn.GetValueOrDefault(page) == drawing) return;
        drawn[page] = drawing;
        Controls.Paint.Redraw(page);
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
                Controls.Paint.Redraw(Root, Pages, Side, PlaceTools);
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
            case nameof(AppModel.Servers): ShowBadges(); ShowSign(); ShowTray(); LeaveGroup(); break;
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

    /// <summary>A lost connection has a line above the page, and a word in the bar at the lower edge.</summary>
    private void ShowState()
    {
        State.Health = Model.Online ? Health.Ok : Health.Attention;
        StateText.Text = Model.Online ? "Connected" : "Connecting again";
        AutomationProperties.SetName(StateButton, StateText.Text);
        var at = Model.ReadingsAt?.ToLocalTime().ToString("T", System.Globalization.CultureInfo.CurrentCulture);
        ToolTipService.SetToolTip(StatusBar, at is null ? null : $"Readings from {at}");
        ShowStatus();
        BannerText.Text = $"The connection to Fleet was lost. {(at is null ? "" : $"What you see is from {at}. ")}Trying again";
        if (Banner.Visibility == Visibility.Visible != Model.Online) return;
        Banner.Visibility = Model.Online ? Visibility.Collapsed : Visibility.Visible;
        if (!Model.Online) Controls.Motion.Enter(Banner, 0, -12, Controls.Motion.Side);
    }

    /// <summary>The bar at the lower edge is there only while it has something to say.</summary>
    private void ShowStatus()
    {
        static Visibility See(bool yes) => yes ? Visibility.Visible : Visibility.Collapsed;
        // The overview says itself that something waits.
        var waits = Model.Waiting + Model.Books.Questions.Count > 0 && shown != "home";
        var runs = Model.Jobs.Active.Any() || Model.Features.Running.Count > 0 || showsJobs;
        (StateButton.Visibility, WaitingButton.Visibility, JobsButton.Visibility, ProgressText.Visibility) = (See(!Model.Online), See(waits), See(runs), See(ProgressText.Text.Length > 0));
        StatusBar.Visibility = See(!Model.Online || waits || runs || ProgressText.Text.Length > 0);
    }

    // The side bar: every feature in plain sight

    /// <summary>The place in the side bar that belongs to what is shown.</summary>
    private string entry = "home";
    private readonly Dictionary<string, NavigationViewItem> entries = [];
    private readonly Dictionary<string, (NavigationViewItem Item, FontIcon Sign)> titles = [];
    /// <summary>One entry for each group. Those that are not needed are hidden and not taken away.</summary>
    private readonly List<NavigationViewItem> slots = [];
    private NavigationViewItem newGroup = null!;
    private const string GroupsTitle = "Groups", Folds = "fold:", NewGroupTag = "new-group";
    private const int Slots = 12;

    /// <summary>Two units of a rack, as in the app's icon.</summary>
    private const string Rack = "F0 M2,1 H14 A1.5,1.5 0 0 1 15.5,2.5 V5.5 A1.5,1.5 0 0 1 14,7 H2 A1.5,1.5 0 0 1 0.5,5.5 V2.5 A1.5,1.5 0 0 1 2,1 M2,2 A0.5,0.5 0 0 0 1.5,2.5 V5.5 A0.5,0.5 0 0 0 2,6 H14 A0.5,0.5 0 0 0 14.5,5.5 V2.5 A0.5,0.5 0 0 0 14,2 Z M3,3.5 H4.5 V4.5 H3 Z M2,9 H14 A1.5,1.5 0 0 1 15.5,10.5 V13.5 A1.5,1.5 0 0 1 14,15 H2 A1.5,1.5 0 0 1 0.5,13.5 V10.5 A1.5,1.5 0 0 1 2,9 M2,10 A0.5,0.5 0 0 0 1.5,10.5 V13.5 A0.5,0.5 0 0 0 2,14 H14 A0.5,0.5 0 0 0 14.5,13.5 V10.5 A0.5,0.5 0 0 0 14,10 Z M3,11.5 H4.5 V12.5 H3 Z";

    /// <summary>The sign of a place, the same wherever it stands.</summary>
    internal static IconElement Sign(string place, string glyph, double size) => place == "servers" ? new PathIcon { Data = Controls.Paint.Shape(Rack) } : new FontIcon { Glyph = glyph, FontSize = size };

    private static NavigationViewItem Entry(string title, string glyph, string tag) => new()
    {
        Content = title, Tag = tag, FontSize = 13,
        Icon = Sign(tag, glyph, 14),
    };

    private void MakePlaces()
    {
        void Add(Place place) => Nav.MenuItems.Add(entries[place.Id] = Entry(place.Title, place.Glyph, place.Id));
        void Title(string title)
        {
            var sign = new FontIcon { FontSize = 8, Opacity = 0.7, Margin = new Thickness(0, 2, 0, 0) };
            var words = new TextBlock { Text = title, Style = Controls.Paint.Style("Label"), VerticalAlignment = VerticalAlignment.Center };
            var item = new NavigationViewItem { Tag = Folds + title, SelectsOnInvoked = false, Margin = new Thickness(0, 5, 0, 0), Content = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 6, Children = { words, sign } } };
            AutomationProperties.SetHeadingLevel(item, Microsoft.UI.Xaml.Automation.Peers.AutomationHeadingLevel.Level2);
            titles[title] = (item, sign);
            Nav.MenuItems.Add(item);
        }
        foreach (var place in Places.Main) Add(place);
        Title(GroupsTitle);
        for (var i = 0; i < Slots; i++) AddSlot(Nav.MenuItems.Count);
        newGroup = Entry("New group", "\uE710", NewGroupTag);
        newGroup.SelectsOnInvoked = false;
        ToolTipService.SetToolTip(newGroup, "Put servers together that belong together (Ctrl+Shift+N)");
        Nav.MenuItems.Add(newGroup);
        foreach (var section in Places.Sections)
        {
            Title(section.Title);
            foreach (var place in section.Places) Add(place);
        }
    }

    private void AddSlot(int at)
    {
        var item = Entry("", "\uE81E", "");
        item.Visibility = Visibility.Collapsed;
        item.ContextRequested += (_, args) =>
        {
            if (item.Tag is not string { Length: > 6 } tag) return;
            args.Handled = true;
            GroupMenu.For(this, tag[6..]).ShowAt(item);
        };
        slots.Add(item);
        Nav.MenuItems.Insert(at, item);
    }

    private bool IsOpen(string title) => !Nav.IsPaneOpen || !Preferences.Folded.Contains(title);

    /// <summary>
    /// What stands in the side bar: all that this Fleet knows, without what somebody has folded.
    /// Where one is stays in sight.
    /// </summary>
    private void ShowPlaces()
    {
        static Visibility See(bool yes) => yes ? Visibility.Visible : Visibility.Collapsed;
        ShowGroups();
        newGroup.Visibility = See(IsOpen(GroupsTitle) && Model.Has("tags"));
        foreach (var place in Places.Main) entries[place.Id].Visibility = Visibility.Visible;
        foreach (var section in Places.Sections)
            foreach (var place in section.Places) entries[place.Id].Visibility = See(place.IsOffered(Model) && (IsOpen(section.Title) || place.Id == entry));
        foreach (var (title, (item, sign)) in titles)
        {
            var isThere = title == GroupsTitle ? Model.Has("tags") || slots.Exists(s => s.Visibility == Visibility.Visible) : Places.Sections.First(s => s.Title == title).Places.Any(p => p.IsOffered(Model));
            // In a narrow window only the signs stand there, and a title would be cut off.
            item.Visibility = See(isThere && Nav.IsPaneOpen);
            sign.Glyph = Preferences.Folded.Contains(title) ? "\uE76C" : "\uE70D";
            AutomationProperties.SetName(item, $"{title}, {(Preferences.Folded.Contains(title) ? "folded" : "open")}");
        }
    }

    /// <summary>
    /// The groups with how many servers each has. Windows moves the mark from the entry that was
    /// chosen to the next one, and can end the app when either is not there. So nothing is chosen
    /// while groups come, go or change their places.
    /// </summary>
    private void ShowGroups()
    {
        var groups = Model.Grouped;
        List<string> tags = [.. groups.Select(g => "group:" + g.Name)];
        var isOpen = IsOpen(GroupsTitle);
        bool Shows(string tag) => isOpen || tag == entry;
        var isSame = slots.Count >= tags.Count && slots.Index().All(s => s.Index < tags.Count ? (string)s.Item.Tag == tags[s.Index] && s.Item.Visibility == Visibility.Visible == Shows(tags[s.Index]) : s.Item.Visibility == Visibility.Collapsed);
        if (!isSame)
        {
            var isChosen = Nav.SelectedItem is NavigationViewItem now && slots.Contains(now) || slots.Count < tags.Count;
            if (isChosen) Nav.SelectedItem = null;
            while (slots.Count < tags.Count) AddSlot(Nav.MenuItems.IndexOf(newGroup));
            foreach (var (at, slot) in slots.Index())
            {
                var isThere = at < tags.Count;
                (slot.Tag, slot.Content) = isThere ? (tags[at], groups[at].Name) : ("", "");
                slot.Visibility = isThere && Shows(tags[at]) ? Visibility.Visible : Visibility.Collapsed;
            }
            if (isChosen) { Nav.UpdateLayout(); Nav.SelectedItem = Chosen; }
        }
        foreach (var (slot, group) in slots.Zip(groups))
        {
            Count(slot, group.Servers.Count);
            AutomationProperties.SetName(slot, $"{group.Name}, group with {(group.Servers.Count == 1 ? "1 server" : $"{group.Servers.Count} servers")}");
        }
    }

    /// <summary>The entry of what is shown. A group without one is a part of the servers.</summary>
    private object? Chosen => entry == "settings" ? Nav.SettingsItem : entries.GetValueOrDefault(entry) ?? slots.Find(s => (string)s.Tag == entry) ?? (entry.StartsWith("group:", StringComparison.Ordinal) ? entries["servers"] : null);

    /// <summary>Folds a section of the side bar, or opens it again.</summary>
    internal void Fold(string title)
    {
        if (!Preferences.Folded.Remove(title)) Preferences.Folded.Add(title);
        if (!Script.Active) Preferences.Save();
        ShowPlaces();
    }

    /// <summary>A number stands only where it asks for something, and how large a group is.</summary>
    private void ShowBadges()
    {
        int troubled = Model.About(Model.Servers).Count, waiting = Model.Waiting, asking = Model.Books.Questions.Count, both = waiting + asking;
        ShowPlaces();
        Count(entries["playbooks"], asking);
        Count(entries["approvals"], waiting);
        ShowTerminals();
        AutomationProperties.SetName(entries["playbooks"], asking > 0 ? $"Playbooks, {(asking == 1 ? "one waits" : $"{asking} wait")} for your answer" : "Playbooks");
        AutomationProperties.SetName(entries["home"], troubled > 0 ? $"Overview, {Model.Headline.Title}" : "Overview");
        AutomationProperties.SetName(entries["approvals"], waiting > 0 ? $"Approvals, {waiting} waiting" : "Approvals");
        WaitingText.Text = both == 1 ? "1 waits for you" : $"{both} wait for you";
        AutomationProperties.SetName(WaitingButton, WaitingText.Text);
        ShowStatus();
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

    private void NavLoaded(object sender, RoutedEventArgs args)
    {
        if (Nav.SettingsItem is NavigationViewItem settings) settings.FontSize = 13;
        ShowUpdate();
        ShowBadges();
    }
    private void PaneChanged(NavigationView sender, object args)
    {
        ShowBadges();
        FitBar();
    }

    // What goes on

    private Flyout? jobs;

    private bool showsJobs;

    /// <summary>How much goes on, in the bar at the lower edge.</summary>
    private void ShowProgress()
    {
        int active = Model.Jobs.Active.Count(), quiet = Model.Features.Running.Count;
        JobsText.Text = active + quiet == 0 ? "Nothing running" : $"{active + quiet} running";
        ToolTipService.SetToolTip(JobsButton, $"What the servers were asked to do (Ctrl+J){(active > 0 ? $", {Model.Jobs.Progress.Percent()}" : "")}");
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
            // A new one each time, see Bars.Opens.
            jobs = new Flyout { Content = new JobsView(this), FlyoutPresenterStyle = look, Placement = FlyoutPlacementMode.TopEdgeAlignedLeft };
            jobs.Closed += (_, _) => { (jobs, showsJobs) = (null, false); ShowStatus(); };
        }
        if (jobs.Content is FrameworkElement list) list.RequestedTheme = Controls.Paint.Theme;
        // It stands on its word in the bar, which may be away while nothing runs.
        showsJobs = true;
        ShowStatus();
        StatusBar.UpdateLayout();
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
    public void ShowTerminals() => Count(entries["terminal"], Terminals?.Count ?? 0);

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
        ShowStatus();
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
    /// To one of the pages: any place of the side bar, servers:problems, group:NAME, files:NAME, tunnel:NAME,
    /// settings or settings:PART.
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
            "approvals" => (typeof(ApprovalsPage), null),
            "terminal" => (typeof(TerminalPage), null),
            "files" => (typeof(FilesPage), null),
            "tunnels" => (typeof(TunnelsPage), null),
            "run" => (typeof(RunPage), null),
            "compare" => (typeof(ComparePage), Model.Marked.Count > 1 ? Model.Marked.ToList() : null),
            "health" => (typeof(HealthPage), null),
            "updates" => (typeof(UpdatesPage), null),
            "watched" => (typeof(WatchedPage), null),
            "backups" => (typeof(BackupsPage), null),
            "notices" => (typeof(NoticesPage), null),
            "playbooks" => (typeof(PlaybooksPage), null),
            "schedules" => (typeof(SchedulesView), null),
            "scripts" => (typeof(ScriptsView), null),
            "jobs" => (typeof(BackgroundJobsView), null),
            "templates" => (typeof(TemplatesView), null),
            "helpers" => (typeof(HelpersPage), null),
            "access" => (typeof(AccessView), null),
            "secrets" => (typeof(SecretsView), null),
            "rules" => (typeof(RulesView), null),
            "keys" => (typeof(KeysView), null),
            "log" => (typeof(LogView), null),
            "settings" => (typeof(SettingsTabs), null),
            "servers:problems" => (typeof(ServersPage), ServersPage.Problems),
            _ => (typeof(ServersPage), page.StartsWith("group:", StringComparison.Ordinal) ? page[6..] : null),
        };
        if (shown != page) To(page, place.Item1, place.Item2);
    }

    /// <summary>The group that is shown is gone, by somebody else or on the command line: then these are all servers.</summary>
    private void LeaveGroup()
    {
        if (busyDialog || Page is null || !shown.StartsWith("group:", StringComparison.Ordinal) || Model.Groups.Contains(shown[6..])) return;
        Leaving();
        Show("servers", typeof(ServersPage), null, isNew: true);
        Arrive(isBack: false, isSame: true);
    }

    /// <summary>Makes a group, beginning with these servers.</summary>
    public void NewGroup(IEnumerable<string>? servers = null) => ShowGroup(new GroupDialog(null, servers ?? []));
    /// <summary>Changes who belongs to a group, its name, or deletes it.</summary>
    public void EditGroup(string name) => ShowGroup(new GroupDialog(name, Model.In(name).Select(s => s.Name)), name);

    private async void ShowGroup(GroupDialog dialog, string? was = null)
    {
        var answer = await Present(dialog);
        if (dialog.Made is { } made)
        {
            Model.Notice = new(was is null ? $"The group {made} is there" : "Saved");
            Go("group:" + made);
        }
        else if (answer == ContentDialogResult.Secondary && was is not null && await Confirm($"Delete the group {was}?", "Its servers stay in Fleet, and nothing changes on them.", "Delete the group") && Model.Grouped.FirstOrDefault(g => g.Name == was) is { } group)
        {
            Go("servers");
            Model.Attempt(() => Model.Retag(group.Tag.Changes(Model.Servers, was, [])), $"The group {was} is gone");
        }
        LeaveGroup();
    }

    /// <summary>Changes the labels of a server.</summary>
    public void EditTags(string server) { if (Model.Server(server) is { } known) _ = Present(new TagDialog(known)); }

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
        var before = Page;
        if (before is not null) behind.Push(new(shown, before.GetType(), about, Model.Marked));
        ahead.Clear();
        Model.Mark([]);
        Show(place, page, what, isNew: true);
        Arrive(isBack: false, isSame: ReferenceEquals(before, Page));
    }

    private void Back() => Turn(behind, ahead, isBack: true);
    private void Forward() => Turn(ahead, behind, isBack: false);

    private void Turn(Stack<Stop> from, Stack<Stop> to, bool isBack)
    {
        if (Page is not { } now || !from.TryPop(out var stop)) return;
        Leaving();
        to.Push(new(shown, now.GetType(), about, Model.Marked));
        Model.Mark(stop.Picked);
        // A group that is gone has left its servers.
        if (stop.Place.StartsWith("group:", StringComparison.Ordinal) && !Model.Groups.Contains(stop.Place[6..])) stop = stop with { Place = "servers", What = null };
        Show(stop.Place, stop.Page, stop.What, isNew: false);
        Arrive(isBack);
    }

    /// <summary>Puts a page in place of the one that is shown.</summary>
    private void Show(string place, Type type, object? what, bool isNew)
    {
        arrives = true;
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
                _ when type == typeof(ApprovalsPage) => new ApprovalsPage(),
                _ when type == typeof(TerminalPage) => new TerminalPage(),
                _ when type == typeof(FilesPage) => new FilesPage(),
                _ when type == typeof(TunnelsPage) => new TunnelsPage(),
                _ when type == typeof(RunPage) => new RunPage(),
                _ when type == typeof(ComparePage) => new ComparePage(),
                _ when type == typeof(HealthPage) => new HealthPage(),
                _ when type == typeof(UpdatesPage) => new UpdatesPage(),
                _ when type == typeof(WatchedPage) => new WatchedPage(),
                _ when type == typeof(BackupsPage) => new BackupsPage(),
                _ when type == typeof(NoticesPage) => new NoticesPage(),
                _ when type == typeof(PlaybooksPage) => new PlaybooksPage(),
                _ when type == typeof(BookPage) => new BookPage(),
                _ when type == typeof(SchedulesView) => new SchedulesView(),
                _ when type == typeof(ScriptsView) => new ScriptsView(),
                _ when type == typeof(BackgroundJobsView) => new BackgroundJobsView(),
                _ when type == typeof(TemplatesView) => new TemplatesView(),
                _ when type == typeof(HelpersPage) => new HelpersPage(),
                _ when type == typeof(AccessView) => new AccessView(),
                _ when type == typeof(SecretsView) => new SecretsView(),
                _ when type == typeof(RulesView) => new RulesView(),
                _ when type == typeof(KeysView) => new KeysView(),
                _ when type == typeof(LogView) => new LogView(),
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
        var item = Focus;
        wasInside = item is null || IsAdrift || IsPart(item);
    }

    /// <summary>The focus goes on in the page that has come, once it is there.</summary>
    private void Land()
    {
        if (!wasInside || busyDialog || Page is not { } page) return;
        DispatcherQueue.TryEnqueue(() =>
        {
            if (!ReferenceEquals(Page, page) || busyDialog || Focus is { } now && Within(now, page) && Shows(now)) return;
            page.UpdateLayout();
            Enter();
        });
    }

    private void Enter()
    {
        if (Page is not { } page || (page as IPlace)?.Land() == true) return;
        (FocusManager.FindFirstFocusableElement(page) as Control)?.Focus(FocusState.Programmatic);
    }

    private DependencyObject? focused;
    /// <summary>What had the focus last belongs to the page or to its details.</summary>
    private bool wasPart;

    private DependencyObject? Focus => Root.XamlRoot is { } root ? FocusManager.GetFocusedElement(root) as DependencyObject : null;

    private static bool Within(DependencyObject? item, params ReadOnlySpan<DependencyObject> places)
    {
        for (; item is not null; item = Microsoft.UI.Xaml.Media.VisualTreeHelper.GetParent(item)) foreach (var place in places) if (ReferenceEquals(item, place)) return true;
        return false;
    }

    private bool IsPart(DependencyObject? item) => Within(item, Pages, Side, PlaceTools);

    /// <summary>It is in the window, and nothing around it is hidden.</summary>
    private bool Shows(DependencyObject? item)
    {
        for (; item is not null; item = Microsoft.UI.Xaml.Media.VisualTreeHelper.GetParent(item))
            if (item is UIElement { Visibility: Visibility.Collapsed }) return false;
            else if (ReferenceEquals(item, Root)) return true;
        return false;
    }

    /// <summary>
    /// The focus was moved out of the page while the window was in the background, which nobody is
    /// told: what had it is gone, and nobody went there.
    /// </summary>
    internal bool IsAdrift => wasPart && !Shows(focused) && IsElsewhere(Focus);

    /// <summary>In the window, but neither in the page nor in what is open above it.</summary>
    private bool IsElsewhere(DependencyObject? item) => Within(item, Root) && !IsPart(item);

    /// <summary>
    /// What had the focus is gone, and Windows gives it to the next thing, often outside of the page.
    /// Nobody wanted to go there, so it goes on in the page.
    /// </summary>
    private void Focused(object sender, RoutedEventArgs args)
    {
        var (before, was) = (focused, wasPart);
        focused = args.OriginalSource as DependencyObject;
        // A list or a menu that opens belongs to whatever has opened it.
        wasPart = IsPart(focused) || was && !Within(focused, Root);
        if (!was || Shows(before) || !IsElsewhere(focused) && !Within(focused, SideClose)) return;
        wasInside = true;
        Land();
    }

    /// <summary>Everything around the page belongs to where one is now.</summary>
    private void Arrive(bool isBack, bool isSame = false)
    {
        (BackButton.IsEnabled, ForwardButton.IsEnabled) = (behind.Count > 0, ahead.Count > 0);
        var isServer = shown.StartsWith("server:", StringComparison.Ordinal);
        // A server that was opened from a group belongs to it.
        var home = behind.FirstOrDefault(b => !b.Place.StartsWith("server:", StringComparison.Ordinal))?.Place is { } from && from.StartsWith("group:", StringComparison.Ordinal) ? from : "servers";
        var (parent, place, title) = shown switch
        {
            "servers:problems" => ("", "servers", "Servers"),
            "settings" => ("", "settings", "Settings"),
            "book:fleet" => ("Playbooks", "playbooks", "Playbook"),
            "book:ansible" => ("Playbooks", "playbooks", "Ansible playbook"),
            var now when now.StartsWith("group:", StringComparison.Ordinal) => ("", now, now[6..]),
            var now when isServer => (home == "servers" ? "Servers" : home[6..], home, now[7..]),
            var now => ("", now, Places.Of(now)?.Title ?? now),
        };
        (ParentText.Text, PlaceText.Text) = (parent, title);
        ParentButton.Visibility = Slash.Visibility = parent.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        AutomationProperties.SetName(ParentButton, $"To {parent}");
        ShowSign();
        entry = place;
        if (Chosen is NavigationViewItem item) item.Visibility = Visibility.Visible;
        // The mark moves to where the entry stands, so it has to stand there already.
        Nav.UpdateLayout();
        Nav.SelectedItem = Chosen;
        ShowStatus();
        // In a folded section, what one has left is folded away again once the mark has moved on.
        DispatcherQueue.TryEnqueue(DispatcherQueuePriority.Low, ShowPlaces);
        var page = Page as IPlace;
        PlaceTools.Content = page?.Tools;
        PlaceTools.Visibility = page?.Tools is null ? Visibility.Collapsed : Visibility.Visible;
        Relate();
        // Another group is another filter on the same page and there at once.
        if (isSame) { Land(); return; }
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
        arrives = false;
        FitSide(moves: false);
    }

    /// <summary>How the server is whose page is shown, beside its name.</summary>
    private void ShowSign()
    {
        var server = shown.StartsWith("server:", StringComparison.Ordinal) ? Model.Server(shown[7..]) : null;
        PlaceSign.Visibility = server is null ? Visibility.Collapsed : Visibility.Visible;
        if (server is not null) PlaceSign.Health = server.Health == Health.Ok && Model.Insight(server.Name) is not null ? Health.Attention : server.Health;
    }

    private void Navigate(NavigationView sender, NavigationViewItemInvokedEventArgs args)
    {
        var place = args.IsSettingsInvoked ? "settings" : (string)args.InvokedItemContainer.Tag;
        if (place.StartsWith(Folds, StringComparison.Ordinal)) Fold(place[Folds.Length..]);
        else if (place == NewGroupTag) NewGroup(Model.Marked);
        else Go(place);
    }

    /// <summary>For the test: the places in the side bar now, the one that is chosen, and whether something stands beside the page.</summary>
    internal IEnumerable<string> Entries => Nav.MenuItems.OfType<NavigationViewItem>().Where(i => i.Visibility == Visibility.Visible).Select(i => (string)i.Tag);
    internal void OpenPane(bool on) => Nav.IsPaneOpen = on;
    internal string? ChosenEntry => (Nav.SelectedItem as NavigationViewItem)?.Tag as string;
    internal bool ShowsSide => showsSide;

    private void TogglePane(TitleBar sender, object args) => Nav.IsPaneOpen = !Nav.IsPaneOpen;
    private void BackClicked(object sender, RoutedEventArgs args) => Back();
    private void ForwardClicked(object sender, RoutedEventArgs args) => Forward();
    private void ParentClicked(object sender, RoutedEventArgs args) => Go(ParentText.Text == "Playbooks" ? "playbooks" : behind.FirstOrDefault(s => s.Page == typeof(ServersPage))?.Place ?? "servers");
    private void ShowController(object sender, RoutedEventArgs args) => Go("settings");
    private void ShowWaiting(object sender, RoutedEventArgs args) { if (Model.Books.Questions is [var one, ..]) OpenRun(one.Id); else Go("approvals"); }

    // Room

    private const double RoomForSide = 1080, RoomForSearch = 1060;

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

    /// <summary>Another page is put in place; until it stands there its details do not move.</summary>
    private bool arrives;
    private bool showsSide = true;

    /// <summary>The page has something else to tell beside it, or nothing any more.</summary>
    internal void FitDetails() { if (!arrives) FitSide(moves: IsReady); }
    private bool IsReady => Model.Setup.Kind == SetupKind.Ready && Side.IsLoaded;

    /// <summary>
    /// The details stand beside the page only while there is something to tell: something was
    /// picked, or is being made. In a narrow window they lie over its edge.
    /// </summary>
    private void FitSide(bool moves)
    {
        var page = Page as IPlace;
        var shows = page is { HasDetails: true } && (page.Needs || page.IsMaking || Preferences.Details);
        var over = shows && !page!.Needs && Stage.Width < RoomForSide;
        SideClose.Visibility = page is { Needs: false } ? Visibility.Visible : Visibility.Collapsed;
        if (shows)
        {
            Grid.SetColumn(Side, over ? 0 : 1);
            Grid.SetColumnSpan(Side, over ? 2 : 1);
            Side.HorizontalAlignment = over ? HorizontalAlignment.Right : HorizontalAlignment.Stretch;
            // It may lie over what is on the page, but not over the way to the other tabs.
            Side.Margin = new(0, over && page is ServerPage ? ServerPage.Tabs : 0, 0, 0);
            Side.Translation = new(0, 0, over ? 32 : 0);
            Side.Shadow = over ? (Microsoft.UI.Xaml.Media.Shadow)Application.Current.Resources["SoftShadow"] : null;
        }
        if (shows == showsSide) return;
        showsSide = shows;
        if (shows)
        {
            Side.Visibility = Visibility.Visible;
            if (moves) Controls.Motion.Enter(Side, 40, 0, Controls.Motion.Side);
            else { Controls.Motion.Enter(Side, 0, 0, 1); Controls.Motion.Come(Side, 0, 1); }
        }
        else if (moves) Controls.Motion.Leave(Side, Side.Width, 160, () => { if (!showsSide) Side.Visibility = Visibility.Collapsed; });
        else Side.Visibility = Visibility.Collapsed;
    }

    /// <summary>Whether the details stand beside the lists from now on.</summary>
    public void ShowDetails(bool on)
    {
        Preferences.Details = on;
        if (!Script.Active) Preferences.Save();
        FitSide(moves: true);
    }

    private void DetailsKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { args.Handled = true; ShowDetails(!Preferences.Details); }

    /// <summary>Lets go of what is picked. The focus goes back to where it was picked.</summary>
    private void CloseSide(object sender, RoutedEventArgs args) => CloseSide();

    internal void CloseSide()
    {
        if (Page is not IPlace { Needs: false } page) return;
        page.LetGo();
        FitDetails();
        Enter();
    }

    /// <summary>Something is filled in there now, so it has to be seen.</summary>
    public void ShowSide() => FitDetails();

    private void SideKey(object sender, KeyRoutedEventArgs args)
    {
        // Who types there means the text.
        if (args.Key != VirtualKey.Escape || Page is not IPlace { Needs: false, HasDetails: true } || args.OriginalSource is TextBox or PasswordBox) return;
        args.Handled = true;
        CloseSide();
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

    /// <summary>
    /// Color is for problems, so the frame of the focus and marked text are grey as well. Only who has
    /// chosen a color for Windows gets it there, and nowhere else. The blue of Windows is no choice.
    /// </summary>
    private static void Accent()
    {
        if (Controls.Paint.HighContrast) return;
        var settings = new global::Windows.UI.ViewManagement.UISettings();
        var chosen = settings.GetColorValue(global::Windows.UI.ViewManagement.UIColorType.Accent);
        var isOwn = chosen is not { R: 0x00, G: 0x78, B: 0xD4 };
        foreach (var theme in new[] { ElementTheme.Dark, ElementTheme.Light })
        {
            var isDark = theme == ElementTheme.Dark;
            Give("Focus", isOwn ? settings.GetColorValue(isDark ? global::Windows.UI.ViewManagement.UIColorType.AccentLight2 : global::Windows.UI.ViewManagement.UIColorType.AccentDark1) : Grey(isDark ? 0xB9B9BF : 0x5C5C61));
            Give("Marker", isOwn ? chosen : Grey(isDark ? 0x5A5A60 : 0x6B6B70));
            void Give(string name, global::Windows.UI.Color color) { if (Controls.Paint.Find(name, theme) is Microsoft.UI.Xaml.Media.SolidColorBrush brush) brush.Color = color; }
        }
        static global::Windows.UI.Color Grey(int rgb) => global::Windows.UI.Color.FromArgb(255, (byte)(rgb >> 16), (byte)(rgb >> 8), (byte)rgb);
    }

    private void SearchKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { args.Handled = true; Find(""); }
    private void AddKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { args.Handled = true; AddServer(); }
    private void BackKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { args.Handled = true; Back(); }
    private void ForwardKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { args.Handled = true; Forward(); }
    private void JobsKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { args.Handled = true; ShowJobs(); }
    private void FilterKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { if (Page is ServersPage page) { args.Handled = true; page.Find(); } }
    private void GroupKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args) { args.Handled = true; if (Model.Setup.Kind == SetupKind.Ready && Model.Has("tags")) NewGroup(Model.Marked); }

    private void PageKey(KeyboardAccelerator sender, KeyboardAcceleratorInvokedEventArgs args)
    {
        args.Handled = true;
        if (Model.Setup.Kind == SetupKind.Ready) { if (Places.All.First(p => p.Key == sender.Key - VirtualKey.Number0) is var place && place.IsOffered(Model)) Go(place.Id); }
    }

    // Search

    /// <summary>Opens the search, with some text already in it.</summary>
    public void Find(string text)
    {
        if (Model.Setup.Kind == SetupKind.Ready && !busyDialog) Search.Open(text);
    }

    private void OpenSearch(object sender, RoutedEventArgs args) => Find("");
    /// <summary>What can be made, as far as this Fleet knows it when somebody looks.</summary>
    private MenuFlyout Additions()
    {
        var menu = new MenuFlyout { Placement = FlyoutPlacementMode.BottomEdgeAlignedRight };
        List<(MenuFlyoutItem Item, Func<bool> IsThere)> all = [];
        void Add(string text, Action act, Func<bool> isThere, string keys = "")
        {
            var item = new MenuFlyoutItem { Text = text, KeyboardAcceleratorTextOverride = keys };
            item.Click += (_, _) => act();
            menu.Items.Add(item);
            all.Add((item, isThere));
        }
        bool For(string feature) => Model.Servers.Count > 0 && Model.Has(feature);
        Add("Server…", AddServer, () => true, "Ctrl+N");
        Add("Group…", () => NewGroup(Model.Marked), () => For("tags"), "Ctrl+Shift+N");
        menu.Items.Add(new MenuFlyoutSeparator());
        Add("Playbook", () => { Preferences.Playbooks = "fleet"; Begin("playbooks"); }, () => Model.Books.IsThere);
        Add("Schedule", () => Begin("schedules"), () => For("schedules"));
        Add("Access…", () => Begin("access"), () => Model.Has("tokens"));
        Add("Tunnel", () => Go("tunnel:"), () => For("tunnels"));
        menu.Opening += (_, _) => { foreach (var (item, isThere) in all) item.Visibility = isThere() ? Visibility.Visible : Visibility.Collapsed; };
        return menu;
    }

    /// <summary>To a page, to make there what can be made.</summary>
    private void Begin(string page) { Go(page); (Page as IPart)?.Make(); }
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
        foreach (var place in Places.All.Where(p => p.IsOffered(Model)))
            yield return new(FindingKind.Else, place.Glyph, place.Title, Places.Sections.FirstOrDefault(s => s.Places.Contains(place))?.Title ?? "", () => Go(place.Id), place.Key > 0 ? $"Ctrl+{place.Key}" : "") { Also = place.Also };
        yield return new(FindingKind.Else, "\uE823", "What the servers were asked to do", "", ShowJobs, "Ctrl+J") { Also = "jobs running" };
        foreach (var (page, title, about, also, glyph, feature) in new[]
        {
            ("settings:notifications", "Tell a chat when something happens", "Settings", "slack webhook notification", "\uE713", "notify"), ("settings:warnings", "Change when Fleet warns", "Settings", "limit threshold alert", "\uE713", "alerts"),
            ("settings:helpers", "Teach an AI helper to use Fleet", "Settings", "claude codex skill agent", "\uE713", "helpers"), ("settings:fleet", "All settings of Fleet", "Settings", "config", "\uE713", "settings"),
        }) if (Model.Has(feature)) yield return new(FindingKind.Else, glyph, title, about, () => Go(page)) { Also = also };
        foreach (var group in Model.Grouped) yield return new(FindingKind.Else, "\uE81E", group.Name, group.Servers.Count == 1 ? "group with 1 server" : $"group with {group.Servers.Count} servers", () => Go("group:" + group.Name)) { Also = group.Tag.Expression };
        if (Model.Has("tags")) yield return new(FindingKind.Else, "\uE710", "Make a group", "", () => NewGroup(Model.Marked), "Ctrl+Shift+N") { Also = "new group tag servers together" };
        if (Model.Has("tokens")) yield return new(FindingKind.Else, "\uE77B", "Give somebody access", "", () => Begin("access")) { Also = "token permission script agent" };
        foreach (var book in Model.Books.Library.Playbooks) yield return Else("\uE82D", book.Heading, "playbook", () => OpenBook(Model.Books, book.Path));
        foreach (var book in Model.Playbooks.Library.Playbooks) yield return Else("\uE82D", book.Name, "Ansible playbook", () => OpenBook(Model.Playbooks, book.Path));
        foreach (var item in Model.Features.Schedules.Schedules ?? []) yield return new(FindingKind.Else, "\uE9F5", item.Name, $"schedule on {item.Server}", () => Go("schedules")) { Also = item.Command };
        foreach (var tunnel in Model.Features.Tunnels) yield return Else("\uE71B", tunnel.Name, $"tunnel to {tunnel.Server}:{tunnel.Port}", () => Go("tunnels"));
        foreach (var secret in Model.Features.Secrets) yield return Else("\uE72E", secret.Name, "secret", () => Go("secrets"));
        foreach (var script in Model.Features.Scripts) yield return new(FindingKind.Else, "\uE943", script.Heading, "script", () => Go("scripts")) { Also = script.Name };
        if (Model.Has("backups")) yield return new(FindingKind.Else, "\uE74E", "Back up Fleet now", "", () => Model.Attempt(async () => { if (Model.Client is { } client) await client.MakeBackup(); }, "Fleet is backed up")) { Also = "export save" };
        if (Model.Jobs.Offer("check-updates") is not null) yield return Else("\uE721", "Look for updates on all servers", "", () => { Go("updates"); LookForUpdates(); });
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
            wasInside = true;
            Land();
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

    /// <summary>Shows a text file, which can be changed there. True when it was.</summary>
    public async Task<bool> Read(string server, FileEntry entry)
    {
        if (busyDialog || Model.Files is not { } files) return false;
        busyDialog = true;
        try
        {
            var dialog = new ReaderDialog(files, server, entry) { XamlRoot = Root.XamlRoot, RequestedTheme = Root.ActualTheme };
            await Show(dialog);
            return dialog.HasSaved;
        }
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

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Collections.ObjectModel;
using Fleet.App.Controls;
using Microsoft.UI.Input;
using Microsoft.UI.Xaml.Data;
using Microsoft.UI.Xaml.Input;
using Microsoft.UI.Xaml.Media;
using Microsoft.Windows.Storage.Pickers;
using Windows.ApplicationModel.DataTransfer;
using Windows.Foundation;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>
/// One folder of this PC or of a server, as the system shows one: its files as a table, a list or
/// large icons, chosen, dragged and renamed as everywhere in Windows.
/// </summary>
public sealed partial class FilesPanel : UserControl
{
    private readonly record struct Stop(string Server, string Path);

    /// <summary>Fleet packs on this PC. Every Windows has a tar, and none has a zip.</summary>
    internal const string Packs = "tar.gz";

    private readonly MainWindow main = MainWindow.Current;
    private readonly CancellationToken left;
    private readonly FileColumns columns;
    private readonly Stack<Stop> back = new(), ahead = new();
    private readonly ObservableCollection<FileRow> rows = [];
    private List<FileEntry> entries = [];
    private List<FileSpot> spots = [];
    private Api.Place place = new() { BrowseRoot = "/", InitialRoot = "/" };
    private Stop now;
    private string? wanted;
    private bool started, isRead, filling;
    /// <summary>Counts what somebody does here to choose files.</summary>
    private int picks;
    /// <summary>Counts what was asked for, so that a late answer to an earlier question is not shown.</summary>
    private int asked;
    private readonly AddressBar address = new();
    private readonly AutoSuggestBox search = new() { QueryIcon = new SymbolIcon(Symbol.Find), Width = 210, FontSize = 12, VerticalAlignment = VerticalAlignment.Center };
    private readonly Button backButton, aheadButton, upButton, againButton;
    private readonly ProgressRing busy = new() { Width = 14, Height = 14, MinWidth = 0, MinHeight = 0, IsActive = false };

    public FilesPanel(string server, CancellationToken left, string? folder, FileColumns columns)
    {
        (now, this.left, this.columns, wanted) = (new(server, ""), left, columns, folder);
        InitializeComponent();
        foreach (var list in Lists) Spoken.Follow(list);
        Head.Columns = columns;
        Head.Clicked += column => SortBy(Order.Click(column));
        Head.Sized += () => { Preferences.FilesColumns = columns.Kept; Keep(); };
        Head.Fits = Fit;
        Room.AddHandler(PointerPressedEvent, new PointerEventHandler(Press), handledEventsToo: true);
        Room.AddHandler(PointerMovedEvent, new PointerEventHandler(Move), handledEventsToo: true);
        Room.AddHandler(PointerEnteredEvent, new PointerEventHandler(Hover), handledEventsToo: true);
        Room.AddHandler(PointerReleasedEvent, new PointerEventHandler(Release), handledEventsToo: true);
        Room.AddHandler(PointerWheelChangedEvent, new PointerEventHandler((_, _) => { if (naming is not null) Rename(NameBox.Text, isLeft: true); }), handledEventsToo: true);
        // What is in here may have had the pointer before, and tells that it has it no more.
        Room.PointerCaptureLost += (_, args) => { if (ReferenceEquals(args.OriginalSource, Room)) Unframe(); };
        pull.Tick += (_, _) => Pull();
        GotFocus += (_, _) => Entered?.Invoke();

        backButton = Way("\uE72B", "Back", "Alt+Left", () => Back());
        aheadButton = Way("\uE72A", "Forward", "Alt+Right", () => Ahead());
        upButton = Way("\uE74A", "Up", "Alt+Up", Up);
        againButton = Way("\uE72C", "Refresh", "F5", () => Refresh());
        AutomationProperties.SetName(search, "Search this folder");
        search.TextChanged += (_, _) => { if (!filling) Show(); };
        address.Went += path => Go(now.Server, path);
        address.Typed += Type;
        address.Left += () => Land();
        address.Inside = Folders;
        Grid nav = new() { ColumnSpacing = 6, ColumnDefinitions = { new() { Width = GridLength.Auto }, new(), new() { Width = GridLength.Auto } } };
        FrameworkElement[] parts = [new StackPanel { Orientation = Orientation.Horizontal, Children = { backButton, aheadButton, upButton, againButton } }, address, search];
        foreach (var (at, part) in parts.Index()) { Grid.SetColumn(part, at); nav.Children.Add(part); }
        nav.SizeChanged += (_, args) =>
        {
            var width = args.NewSize.Width;
            search.Width = width < 560 ? 130 : 210;
            // Where there is next to no room the address goes first, and Ctrl+F brings the search.
            isNarrow = width < 420;
            againButton.Visibility = aheadButton.Visibility = isNarrow ? Visibility.Collapsed : Visibility.Visible;
            if (!isNarrow || search.Text.Length == 0) search.Visibility = isNarrow ? Visibility.Collapsed : Visibility.Visible;
        };
        search.LostFocus += (_, _) => { if (isNarrow && search.Text.Length == 0) search.Visibility = Visibility.Collapsed; };
        Nav = nav;

        Loaded += (_, _) =>
        {
            main.Model.Moving.Changed += Heard;
            FileClip.Changed += Fade;
            XamlRoot.Changed += Scaled;
            if (started) return;
            started = true;
            SetView(Preferences.FilesView);
            Start();
        };
        Unloaded += (_, _) =>
        {
            main.Model.Moving.Changed -= Heard;
            FileClip.Changed -= Fade;
            if (XamlRoot is { } root) root.Changed -= Scaled;
        };
    }

    private Button Way(string glyph, string name, string key, Action act)
    {
        var button = new Button { Style = Paint.Style("FileButton"), Width = 34, Padding = default, Content = new FontIcon { Glyph = glyph, FontSize = 14 } };
        AutomationProperties.SetName(button, name);
        ToolTipService.SetToolTip(button, $"{name} ({key})");
        button.Click += (_, _) => act();
        return button;
    }

    // What others know about it

    /// <summary>Back, forward, up, where one is, and the search.</summary>
    public FrameworkElement Nav { get; }
    /// <summary>Something has changed that the bars around it show.</summary>
    public event Action? Told;
    /// <summary>Somebody does something in here.</summary>
    public event Action? Entered;
    public event Action? Closed;
    public string Server => now.Server;
    /// <summary>The place it shows, or the one it is on its way to.</summary>
    internal string Heads => (going ?? now).Server;
    /// <summary>The folder that is shown; empty for all places of this PC.</summary>
    internal string Folder => now.Path;
    /// <summary>Whether it is shown already.</summary>
    internal bool IsRead => isRead;
    /// <summary>How paths look there.</summary>
    internal PathStyle Paths => FileWork.Style(place);
    /// <summary>The drives and folders of this PC are only there to be opened.</summary>
    public bool IsTop => now.Server.Length == 0 && now.Path.Length == 0;
    public string Called => Server.Length > 0 ? Server : "This PC";
    private string InWords => Server.Length > 0 ? Server : "this PC";
    /// <summary>The name of the folder, or of the place when it is its top.</summary>
    public string Named => now.Path.Length == 0 || Paths.Parts(now.Path).Count == 0 ? Called : Paths.Name(now.Path);
    public int Count => rows.Count;
    /// <summary>How many more the server has named in a way that a file can’t be called.</summary>
    public int LeftOut { get; private set; }
    /// <summary>In the order in which they are shown, for the test.</summary>
    internal List<string> Names => [.. rows.Select(r => r.Name)];
    internal ListViewItem? Row(string name) { Now.UpdateLayout(); return rows.FirstOrDefault(r => r.Name == name) is { } row ? Now.ContainerFromItem(row) as ListViewItem : null; }
    internal List<FileEntry> Chosen => [.. Now.SelectedItems.OfType<FileRow>().Select(r => r.Entry)];
    public FilesPanel? Beside { get; set { field = value; ShowTitle(); } }
    internal FileOrder Order => new(Preferences.FilesBy, Preferences.FilesDown);
    public ImageSource? PlaceIcon => Server.Length > 0 ? ShellIcons.Stock(ShellIcons.Server, 16, Sharp) : ShellIcons.Place(ShellIcons.Computer, 16, Sharp).Icon;
    internal double Sharp => XamlRoot?.RasterizationScale ?? 1;

    private IFiles? Files => main.Model.Files;
    private FileWork Work => main.Model.Moving;
    private Preferences Preferences => main.Preferences;
    private void Keep() { if (!Script.Active) Preferences.Save(); }
    private ListView[] Lists => [InDetails, InSmall, InIcons];
    private ListView Now => InSmall.Visibility == Visibility.Visible ? InSmall : InIcons.Visibility == Visibility.Visible ? InIcons : InDetails;

    private void ShowTitle()
    {
        Title.Visibility = Beside is null && !NeedsPlaces ? Visibility.Collapsed : Visibility.Visible;
        CloseButton.Visibility = Beside is null ? Visibility.Collapsed : Visibility.Visible;
        (TitleIcon.Source, PlaceText.Text, TitleText.Text) = (PlaceIcon, Called, now.Path);
        AutomationProperties.SetName(PlaceButton, IsFixed ? Called : $"{Called}, show another place here");
        ToolTipService.SetToolTip(PlaceButton, IsFixed ? null : "Show another place here");
        ToolTipService.SetToolTip(TitleText, now.Path);
    }

    /// <summary>The places at the side have no room, so they are in a menu above the files.</summary>
    internal bool NeedsPlaces { get; set { if (field == value) return; field = value; ShowTitle(); } }
    /// <summary>On the page of a server these are its files, and those of no other.</summary>
    internal bool IsFixed { get; init; }

    /// <summary>This PC and all servers, to show another one here.</summary>
    private void ShowPlaces(object sender, RoutedEventArgs args)
    {
        if (IsFixed) return;
        var menu = new MenuFlyout { Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.BottomEdgeAlignedLeft };
        foreach (var name in main.Model.Servers.Where(s => s.Health != Health.Offline).Select(s => s.Name).Prepend(""))
        {
            var item = new RadioMenuFlyoutItem { Text = name.Length > 0 ? name : "This PC", GroupName = "place", IsChecked = name == Server };
            item.Click += (_, _) => { Entered?.Invoke(); if (name != Server) Go(name, null); };
            menu.Items.Add(item);
            if (name.Length == 0) menu.Items.Add(new MenuFlyoutSeparator());
        }
        menu.ShowAt(PlaceButton);
    }

    /// <summary>Whether it is the one the bars are about.</summary>
    public bool IsActive { set => PlaceText.FontWeight = value ? Microsoft.UI.Text.FontWeights.SemiBold : Microsoft.UI.Text.FontWeights.Normal; }
    private void CloseThis(object sender, RoutedEventArgs args) => Closed?.Invoke();

    // Going places

    private async void Start()
    {
        if (wanted is null) { await Load(new(now.Server, ""), How.First, isStart: now.Server.Length > 0); return; }
        await Load(new(now.Server, wanted), How.First);
    }

    private enum How { First, New, Back, Ahead, Again }

    /// <summary>To a folder of any place. Without a path to where the place begins, which on this PC is all of it.</summary>
    public async void Go(string server, string? path) => await To(server, path);
    internal Task<bool> To(string server, string? path)
    {
        // Who asks again for a place that is on its way must not end at its beginning instead of the folder that was asked for.
        if (path is null && !isAgain && going is { } way && way.Server == server && loading is { IsCompleted: false }) return loading;
        return Way(server, path);
    }
    private Stop? going;
    /// <summary>It is only read again, and nobody is on the way to anywhere.</summary>
    private bool isAgain;
    private Task<bool>? loading;
    /// <summary>For the pictures: the folder is still on its way.</summary>
    internal bool IsLoading => loading is { IsCompleted: false };
    private Task<bool> Way(string server, string? path) => started ? Load(new(server, path ?? ""), How.New, isStart: path is null && server.Length > 0) : Task.FromResult(Wait(server, path));
    private bool Wait(string server, string? path) { if (path is not null || now.Server != server) (now, wanted) = (new(server, ""), path); return false; }
    /// <summary>To a folder of the place that is shown.</summary>
    internal void Open(string folder) { if (started) Go(now.Server, folder); else wanted = folder; }

    public async void Back() { if (back.TryPeek(out var to)) await Load(to, How.Back); }
    public async void Ahead() { if (ahead.TryPeek(out var to)) await Load(to, How.Ahead); }
    public bool CanBack => back.Count > 0;
    public async void Up() { if (Above is { } above) { var from = Paths.Name(now.Path); if (await Load(above, How.New)) Choose([from]); } }
    private Stop? Above
    {
        get
        {
            if (IsTop) return null;
            var parts = Paths.Parts(now.Path);
            if (parts.Count > 1) return new(now.Server, Paths.Parent(now.Path));
            if (now.Server.Length == 0) return new("", "");
            return parts.Count == 1 && !Paths.Windows ? new Stop(now.Server, "/") : null;
        }
    }
    public Task<bool> Refresh() => Load(now, How.Again);
    private async void Reload(object sender, RoutedEventArgs args) => await Refresh();
    private async void Heard(string server, string folder) { if (server == now.Server && !IsTop && Paths.IsSame(folder, now.Path)) await Refresh(); }

    private void Type(string text)
    {
        if (now.Server.Length == 0 && text.Trim().Equals("This PC", StringComparison.OrdinalIgnoreCase)) { Go("", ""); return; }
        if (now.Server.Length == 0 && !main.Model.IsDemo) text = Environment.ExpandEnvironmentVariables(text);
        if (Paths.Typed(text, now.Path.Length > 0 ? now.Path : place.InitialRoot, place.InitialRoot) is { } path) Go(now.Server, path);
        else if (text.Trim().Length > 0) main.Model.Notice = new($"“{text.Trim()}” is not a folder {(Paths.Windows ? "of Windows" : "on a server that is not a Windows one")}", IsProblem: true);
    }

    /// <summary>Shows a folder, and says whether it is shown now.</summary>
    private Task<bool> Load(Stop target, How how, bool isStart = false)
    {
        if (Files is not { } files) return Task.FromResult(false);
        (going, isAgain) = (target, how is How.Again);
        return loading = Load(files, target, how, isStart);
    }

    private async Task<bool> Load(IFiles files, Stop target, How how, bool isStart)
    {
        var mine = ++asked;
        busy.IsActive = true;
        try
        {
            var there = await Work.Place(target.Server, left);
            if (isStart) target = target with { Path = there.InitialRoot };
            Api.Folder folder = target is { Server: "", Path: "" } ? new() : await files.Folder(target.Server, target.Path, Preferences.FilesHidden, left);
            if (mine != asked) return false;
            Stop to = new(target.Server, folder.Path);
            var isSame = isRead && to == now;
            if (!isSame)
            {
                if (how is How.New && isRead) { back.Push(now); ahead.Clear(); }
                if (how is How.Back) { back.Pop(); ahead.Push(now); }
                if (how is How.Ahead) { ahead.Pop(); back.Push(now); }
                filling = true;
                search.Text = "";
                filling = false;
            }
            else if (how is How.Back) back.Pop();
            else if (how is How.Ahead) ahead.Pop();
            var chosen = isSame ? Chosen.Select(f => f.Name).ToHashSet() : [];
            Unname();
            (place, now, isRead) = (there, to, true);
            spots = IsTop ? FileSpot.All(main.Model) : [];
            (entries, LeftOut) = ([.. folder.Entries.Select(e => e.ToEntry(main.Model.Now))], folder.LeftOut);
            if (!isSame) rows.Clear();
            Show();
            if (chosen.Count > 0) Choose(chosen, moves: false); else if (!isSame && rows.Count > 0) Now.ScrollIntoView(rows[0]);
            Fade();
            return true;
        }
        catch (OperationCanceledException) { /* the page was left */ }
        catch (FleetError problem)
        {
            if (mine != asked) return false;
            // What is shown stays, and what is wrong with the other folder is said. Without anything to stay it is said here.
            if (isRead && how is not How.Again) { main.Model.Report(problem); return false; }
            (entries, spots, LeftOut) = ([], [], 0);
            if (!isRead) now = target;
            Show(problem.Message);
        }
        finally { if (mine == asked) (busy.IsActive, going) = (false, null); }
        return false;
    }

    /// <summary>The folders in a folder, for the address.</summary>
    private async Task<IReadOnlyList<(string, string, ImageSource?)>?> Folders(string path)
    {
        if (Files is not { } files) return null;
        try
        {
            if (now.Server.Length == 0 && path.Length == 0) return [.. FileSpot.All(main.Model).Select(s => (s.Title, s.Path, s.Icon(16, Sharp)))];
            var inside = (await files.Folder(now.Server, path, Preferences.FilesHidden, left)).Entries.Where(e => e.IsDir).Select(e => e.ToEntry(main.Model.Now));
            return [.. new FileOrder(FileColumn.Name, false).Sort(inside, e => e, _ => "").Select(e => (e.Name, e.Path, ShellIcons.For(e.Name, true, e.IsLink, 16, Sharp)))];
        }
        catch (Exception problem) when (problem is FleetError or OperationCanceledException) { return null; }
    }

    // What is shown

    private void Show() => Show(null);
    private void Show(string? problem)
    {
        var words = search.Text.Trim();
        List<FileRow> wanted = IsTop
            ? [.. spots.Select(s => new FileRow(new(s.Title, s.Path, true, false, 0, ""), columns, Sharp, s))]
            : Order.Sort(entries.Where(e => words.Length == 0 || e.Name.Contains(words, StringComparison.CurrentCultureIgnoreCase)).Select(e => new FileRow(e, columns, Sharp)), r => r.Entry, r => r.Type);
        filling = true;
        // What stays keeps its place and its choice. In a very large folder it is quicker to begin anew.
        if (rows.Count == 0 || Math.Max(rows.Count, wanted.Count) > 1500) { var chosen = Chosen.Select(f => f.Name).ToHashSet(); rows.Clear(); foreach (var row in wanted) rows.Add(row); if (chosen.Count > 0) Choose(chosen, moves: false); }
        else rows.Become(wanted, r => r.Name, r => r.Name, r => r, (old, one) => old.Take(one.Entry));
        filling = false;
        if (!ReferenceEquals(Now.ItemsSource, rows)) Now.ItemsSource = rows;
        // The keys work in an empty folder, too, and stay when something comes into it.
        var hasKeys = XamlRoot is { } root && ReferenceEquals(FocusManager.GetFocusedElement(root), Now);
        foreach (var list in Lists) list.IsTabStop = rows.Count == 0;
        if (hasKeys && rows.Count > 0) DispatcherQueue.TryEnqueue(KeepKeys);
        Head.Show(Order);
        NothingText.Text = problem ?? (rows.Count > 0 ? "" : words.Length > 0 ? $"Nothing in this folder has “{words}” in its name." : LeftOut > 0 ? "Nothing here can be shown." : "This folder is empty.");
        (Nothing.Visibility, Retry.Visibility) = (NothingText.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed, problem is null ? Visibility.Collapsed : Visibility.Visible);
        var parts = Paths.Parts(now.Path);
        address.Show(Called, PlaceIcon, now.Server.Length == 0 ? "" : Paths.Windows ? place.BrowseRoot : "/", parts, now.Path);
        search.PlaceholderText = $"Search {Named}";
        (backButton.IsEnabled, aheadButton.IsEnabled, upButton.IsEnabled) = (back.Count > 0, ahead.Count > 0, Above is not null);
        ShowTitle();
        Fade();
        Told?.Invoke();
    }

    private void Selected(object sender, SelectionChangedEventArgs args) { if (filling || !ReferenceEquals(sender, Now)) return; picks++; Told?.Invoke(); }

    /// <summary>What was cut is only half there until it is pasted.</summary>
    private void Fade()
    {
        var cut = FileClip.Cut is { } held && held.Server == now.Server ? held.Files.Select(f => f.Path).ToHashSet() : [];
        foreach (var row in rows) row.IsCut = cut.Contains(row.Entry.Path);
        Told?.Invoke();
    }

    private void Scaled(XamlRoot sender, XamlRootChangedEventArgs args) { foreach (var row in rows) row.Scale(Sharp); }

    /// <summary>"details", "list" or "icons".</summary>
    public void SetView(string view)
    {
        var chosen = Chosen.Select(f => f.Name).ToHashSet();
        var before = Now;
        foreach (var (list, id) in new[] { (InDetails, "details"), (InSmall, "list"), (InIcons, "icons") }) list.Visibility = id == view || id == "details" && view is not ("list" or "icons") ? Visibility.Visible : Visibility.Collapsed;
        Head.Visibility = Now == InDetails ? Visibility.Visible : Visibility.Collapsed;
        if (before != Now) before.ItemsSource = null;
        Now.ItemsSource = rows;
        if (chosen.Count > 0) { Now.UpdateLayout(); Choose(chosen); }
    }

    internal void SortBy(FileOrder order)
    {
        (Preferences.FilesBy, Preferences.FilesDown) = (order.By, order.IsDown);
        Keep();
        Show();
        if (Now.SelectedItems.Count > 0) Now.ScrollIntoView(Now.SelectedItems[0]);
    }

    /// <summary>Another order, view or choice of hidden files counts for all folders.</summary>
    public void Settle(bool reads) { SetView(Preferences.FilesView); if (reads) _ = Refresh(); else Show(); }

    private double Fit(int column)
    {
        var words = new TextBlock { FontSize = 12 };
        double Wide(string text) { words.Text = text; words.Measure(new(double.PositiveInfinity, double.PositiveInfinity)); return words.DesiredSize.Width; }
        return Math.Max(60, rows.Take(500).Select(r => Wide(column switch { 0 => r.Name, 1 => r.Date, 2 => r.Type, _ => r.Size }) + (column == 0 ? 42 : 24)).DefaultIfEmpty().Max());
    }

    /// <summary>Chooses files by their names, and shows the first of them.</summary>
    internal void Choose(IReadOnlyCollection<string> names, bool moves = true)
    {
        filling = true;
        Now.SelectedItems.Clear();
        foreach (var row in rows.Where(r => names.Contains(r.Name))) Now.SelectedItems.Add(row);
        filling = false;
        if (moves && Now.SelectedItems.FirstOrDefault() is { } first)
        {
            Now.ScrollIntoView(first);
            Now.UpdateLayout();
            if (FocusState != FocusState.Unfocused || Within(FocusManager.GetFocusedElement(XamlRoot) as DependencyObject)) (Now.ContainerFromItem(first) as Control)?.Focus(FocusState.Programmatic);
        }
        Told?.Invoke();
    }

    private bool Within(DependencyObject? item) { for (; item is not null; item = VisualTreeHelper.GetParent(item)) if (ReferenceEquals(item, this)) return true; return false; }

    public void All() => Now.SelectAll();

    /// <summary>What can have the focus without anything moving: a line that is in sight, or the list when it is empty.</summary>
    private Control Near => (Now.SelectedItem is { } chosen ? Now.ContainerFromItem(chosen) as Control : null) ?? Enumerable.Range(0, rows.Count).Select(i => Now.ContainerFromIndex(i) as Control).FirstOrDefault(c => c is not null) ?? Now;

    /// <summary>What had the keys may be gone with what it stood for; then they go on in the files, but never away from a field in which somebody types.</summary>
    private void KeepKeys() { if (FocusManager.GetFocusedElement(XamlRoot) is not TextBox) Land(); }

    /// <summary>Takes the keys to the files.</summary>
    public bool Land()
    {
        if (rows.Count == 0) return Now.Focus(FocusState.Programmatic);
        var row = Now.SelectedItem ?? rows[0];
        Now.ScrollIntoView(row);
        Now.UpdateLayout();
        return (Now.ContainerFromItem(row) as Control ?? Now).Focus(FocusState.Programmatic);
    }

    public void EditAddress() => address.Edit();
    private bool isNarrow;
    public void Find()
    {
        search.Visibility = Visibility.Visible;
        search.UpdateLayout();
        search.Focus(FocusState.Programmatic);
    }

    // Typing a name

    private string typed = "";
    private long typedAt;

    private void Typed(UIElement sender, CharacterReceivedRoutedEventArgs args)
    {
        if (args.Character < ' ' || args.OriginalSource is TextBox || Pressed(VirtualKey.Control) || Pressed(VirtualKey.Menu)) return;
        if (Environment.TickCount64 - typedAt > 1000) typed = "";
        // A blank alone is for the preview.
        if (args.Character == ' ' && typed.Length == 0) return;
        (typed, typedAt) = (typed + args.Character, Environment.TickCount64);
        var at = TypeAhead.Find([.. rows.Select(r => r.Name)], Now.SelectedItem is FileRow row ? rows.IndexOf(row) : -1, typed);
        if (at >= 0) Choose([rows[at].Name]);
        args.Handled = true;
    }

    internal bool IsTyping => Environment.TickCount64 - typedAt < 1000;
    private static bool Pressed(VirtualKey key) => InputKeyboardSource.GetKeyStateForCurrentThread(key).HasFlag(global::Windows.UI.Core.CoreVirtualKeyStates.Down);

    // Opening

    private void OpenTapped(object sender, DoubleTappedRoutedEventArgs args) { if (Spoken.Row(args.OriginalSource) is { Content: FileRow row }) Open(row.Entry); }

    public void OpenChosen()
    {
        if (Chosen is [var entry]) { Open(entry); return; }
        if (Chosen.Count > 1 && Chosen.TrueForAll(f => !f.IsFolder) && Server.Length == 0) foreach (var file in Chosen.Take(12)) Open(file);
    }

    /// <summary>A folder is shown here. A file of this PC opens in its program, and one of a server as text.</summary>
    private async void Open(FileEntry entry)
    {
        if (Files is not { } files) return;
        var isFolder = entry.IsFolder;
        if (entry.IsLink)
        {
            // It leads to either; only the place knows.
            try { await files.Folder(Server, entry.Path, stop: left); isFolder = true; }
            catch (OperationCanceledException) { return; }
            catch (FleetError) { /* then it is a file, or leads nowhere, which reading it says */ }
        }
        if (isFolder) { await Load(new(Server, entry.Path), How.New); return; }
        if (Server.Length > 0 || main.Model.IsDemo) { Read(entry); return; }
        if (FileNames.Runs(entry.Name) && !await main.Confirm($"Open “{entry.Shown}”?", "This is a program, or something that can start one. It can change this PC.", "Open")) return;
        try { System.Diagnostics.Process.Start(new System.Diagnostics.ProcessStartInfo(entry.Path) { UseShellExecute = true, WorkingDirectory = now.Path })?.Dispose(); }
        catch (Exception problem) when (problem is System.ComponentModel.Win32Exception or IOException) { Read(entry); }
    }

    /// <summary>Shows a file as text, which can be changed there.</summary>
    private async void Read(FileEntry entry) { if (await main.Read(Server, entry)) await Refresh(); }
    public void ReadChosen() { if (Chosen is [{ IsFolder: false } entry]) Read(entry); }

    // Changing things

    /// <summary>The folder is read again also when something failed half way.</summary>
    private void Change(Func<IFiles, Task> work, string? done = null)
    {
        if (Files is not { } files) return;
        main.Model.Attempt(async () =>
        {
            try { await work(files); }
            finally { Work.Tell(now.Server, now.Path); }
        }, done);
    }

    private HashSet<string> Taken => new(entries.Select(e => e.Name), place.CaseInsensitive ? StringComparer.OrdinalIgnoreCase : StringComparer.Ordinal);

    /// <summary>Something new, whose name can be typed at once.</summary>
    public async void New(bool isFolder)
    {
        if (IsTop || Files is not { } files) return;
        try
        {
            // What is hidden has a name, too.
            var all = (await files.Folder(Server, Folder, hidden: true, left)).Entries.Select(e => e.Name);
            var name = FileNames.Free(isFolder ? "New folder" : "New Text Document.txt", isFolder, new HashSet<string>(all, Taken.Comparer));
            if (isFolder) await files.MakeFolder(Server, Folder, name); else await files.MakeFile(Server, Folder, name);
            await Refresh();
            Choose([name]);
            Rename();
        }
        catch (OperationCanceledException) { /* the page was left */ }
        catch (Exception problem) { main.Model.Report(problem); }
    }

    private FileRow? naming;
    private TeachingTip? tip;

    /// <summary>The name becomes a field in its place.</summary>
    public void Rename()
    {
        if (IsTop || Now.SelectedItems is not [FileRow row]) return;
        Now.ScrollIntoView(row);
        Now.UpdateLayout();
        if (Now.ContainerFromItem(row) is not ListViewItem line || Word(line) is not { } word) return;
        var at = word.TransformToVisual(Over).TransformPoint(default);
        naming = row;
        var isIcon = Now == InIcons;
        var room = Now == InDetails ? columns.Place(Now.ActualWidth - 8)[0].Width - 30 : isIcon ? 108 : 226;
        (NameBox.Width, NameBox.TextAlignment, NameBox.Text) = (isIcon ? room : Math.Clamp(word.ActualWidth + 40, Math.Min(140, room), Math.Max(60, room)), isIcon ? TextAlignment.Center : TextAlignment.Left, row.Name);
        Canvas.SetLeft(NameBox, isIcon ? line.TransformToVisual(Over).TransformPoint(default).X : at.X - 6);
        Canvas.SetTop(NameBox, at.Y - 4);
        NameBox.Visibility = Visibility.Visible;
        NameBox.UpdateLayout();
        NameBox.Focus(FocusState.Programmatic);
        // Without its ending, which one rarely wants to change.
        NameBox.Select(0, FileNames.Split(row.Name, row.Entry.IsFolder).Stem.Length);
    }

    private static TextBlock? Word(DependencyObject item)
    {
        if (item is TextBlock { Tag: "name" } word) return word;
        for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) if (Word(VisualTreeHelper.GetChild(item, i)) is { } below) return below;
        return null;
    }

    private void Unname()
    {
        naming = null;
        NameBox.Visibility = Visibility.Collapsed;
        if (tip is not null) tip.IsOpen = false;
    }

    private void NameKey(object sender, KeyRoutedEventArgs args)
    {
        if (args.Key == VirtualKey.Escape) { Unname(); Land(); }
        else if (args.Key == VirtualKey.Enter) Rename(NameBox.Text);
        else return;
        args.Handled = true;
    }

    private void NameLeft(object sender, RoutedEventArgs args) { if (naming is not null) Rename(NameBox.Text, isLeft: true); }

    private void NameChanging(TextBox sender, TextBoxBeforeTextChangingEventArgs args)
    {
        // The name it has already may be one that could not be given here.
        if (naming is null || args.NewText == naming.Name || !args.NewText.Any(c => Paths.Windows ? FileNames.Forbidden.Contains(c) : c == '/')) return;
        args.Cancel = true;
        Say(FileNames.Problem(args.NewText, Paths) ?? "");
    }

    private void Say(string problem)
    {
        if (tip is null) Room.Children.Add(tip = new TeachingTip { Target = NameBox, PreferredPlacement = TeachingTipPlacementMode.Bottom, IsLightDismissEnabled = false });
        (tip.Subtitle, tip.IsOpen) = (problem, true);
    }

    private async void Rename(string name, bool isLeft = false)
    {
        if (naming is not { } row) return;
        name = Paths.Windows ? name.Trim() : name;
        if (name == row.Name || isLeft && name.Trim().Length == 0) { Unname(); if (!isLeft) Land(); return; }
        if (FileNames.Problem(name, Paths) is { } problem) { if (isLeft) Unname(); else Say(problem); return; }
        Unname();
        if (Files is not { } files) return;
        try
        {
            await files.Rename(Server, row.Entry.Path, name);
            await Refresh();
            Choose([name]);
            // The field had the keys. Without this they go to whatever comes next in the window.
            if (!isLeft) Land();
        }
        catch (FleetError wrong) when (wrong.Code == "exists") { main.Model.Notice = new($"There is already something with the name “{name}” in this folder", IsProblem: true); }
        catch (Exception wrong) { main.Model.Report(wrong); await Refresh(); }
    }

    public async void Delete()
    {
        var chosen = Chosen;
        if (IsTop || chosen.Count == 0) return;
        var hasBin = Work.HasBin(Server, chosen);
        // As the system does it: what can be fetched back is not asked about.
        if (!hasBin && !await main.Confirm(chosen.Count == 1 ? $"Delete “{chosen[0].Shown}” permanently?" : $"Delete these {chosen.Count} items permanently?", $"There is no recycle bin for them on {InWords}, so this can’t be undone.", "Delete")) return;
        var server = Server;
        main.Model.Attempt(() => Work.Delete(server, chosen, hasBin));
    }

    public void Compress()
    {
        var chosen = Chosen;
        if (IsTop || chosen.Count == 0) return;
        var name = FileNames.Free($"{(chosen.Count == 1 ? FileNames.Split(chosen[0].Name, chosen[0].IsFolder).Stem : Named)}.{Packs}", false, Taken);
        Change(files => files.Compress(Server, Folder, chosen.Select(f => f.Name), name, Packs));
    }

    /// <summary>What is in it comes into the folder it is in.</summary>
    public void Unpack() { if (Chosen is [{ IsArchive: true } entry]) Change(files => files.Unpack(Server, entry.Path)); }

    public void CopyPath() { if (Chosen is { Count: > 0 } chosen) FileClip.Text(string.Join(Environment.NewLine, chosen.Select(f => f.Path))); }

    // Between places

    public void Cut() { if (!IsTop && Chosen is { Count: > 0 } chosen) FileClip.Put(new(Server, chosen, true)); }
    public void Copy() { if (!IsTop && Chosen is { Count: > 0 } chosen) FileClip.Put(new(Server, chosen, false)); }

    public async void Paste() => await Paste(Folder);
    private async Task Paste(string folder)
    {
        if (IsTop) return;
        var (server, picked) = (Server, picks);
        try
        {
            if (await FileClip.Take() is not { } held) return;
            var names = held.Files.Select(f => f.Name).ToHashSet();
            if (!await Work.Bring(held.Server, held.Files, server, folder, held.IsCut)) return;
            if (held.IsCut) FileClip.Done(held);
            if (server != Server || folder != Folder || held.Server == server && !held.IsCut) return;
            await Refresh();
            // It can have taken long. Whoever has chosen something else meanwhile is at work with that.
            if (picked != picks) return;
            Choose(names);
            KeepKeys();
        }
        catch (Exception problem) { main.Model.Report(problem); }
    }

    public void Download()
    {
        var chosen = Chosen;
        if (chosen.Count == 0 || Server.Length == 0) return;
        var folder = main.Model.IsDemo ? DemoFiles.Home + @"\Downloads" : global::Windows.Storage.UserDataPaths.GetDefault().Downloads;
        var server = Server;
        // Never over a file that is there already.
        main.Model.Attempt(async () => { if (await Work.Bring(server, chosen, "", folder, false, Clash.Both)) main.Model.Notice = new(chosen.Count == 1 ? "Saved to Downloads" : $"{chosen.Count} items saved to Downloads"); });
    }

    public async void Upload()
    {
        if (IsTop) return;
        var picker = new FileOpenPicker(main.AppWindow.Id) { CommitButtonText = "Upload" };
        picker.FileTypeFilter.Add("*");
        var (server, folder) = (Server, Folder);
        if (await picker.PickMultipleFilesAsync() is { Count: > 0 } files) await Work.Bring("", FileWork.Of(files.Select(f => f.Path)), server, folder, false);
    }

    /// <summary>To the folder beside this one.</summary>
    public async void Across(bool moves) { if (Beside is { IsTop: false } other && Chosen is { Count: > 0 } chosen) await Work.Bring(Server, chosen, other.Server, other.Folder, moves); }

    public void ShowProperties()
    {
        if (IsTop && Chosen.Count == 0) return;
        List<FileEntry> what = Chosen is { Count: > 0 } chosen ? chosen : [new(Named, Folder, true, false, 0, "")];
        _ = main.Present(new PropertiesDialog(Server, Paths, what, () => _ = Refresh()));
    }

    // The menu

    /// <summary>The menu is about what the pointer is on, or about all that is chosen when that is one of them; beside the files it is about the folder.</summary>
    private void ShowContext(UIElement sender, ContextRequestedEventArgs args)
    {
        if (args.OriginalSource is TextBox) return;
        var line = Spoken.Row(args.OriginalSource);
        if (line is { IsSelected: false }) Now.SelectedItem = line.Content;
        if (line is null && args.TryGetPosition(Room, out _)) Now.SelectedItems.Clear();
        Entered?.Invoke();
        if (Chosen is { Count: > 0 } chosen) Bars.Open(What(chosen), Room, args); else if (!IsTop) Bars.Open(Around(), Room, args);
    }

    private static MenuFlyoutItem Entry(string text, string glyph, Action act, string key = "", bool can = true)
    {
        var item = new MenuFlyoutItem { Text = text, KeyboardAcceleratorTextOverride = key, IsEnabled = can };
        if (glyph.Length > 0) item.Icon = new FontIcon { Glyph = glyph };
        item.Click += (_, _) => act();
        return item;
    }

    /// <summary>What can be done with files.</summary>
    private MenuFlyout What(List<FileEntry> chosen)
    {
        var menu = new MenuFlyout();
        void Add(string text, string glyph, Action act, bool isThere = true, string key = "", bool can = true) { if (isThere) menu.Items.Add(Entry(text, glyph, act, key, can)); }
        void Line() => menu.Items.Add(new MenuFlyoutSeparator());
        var one = chosen.Count == 1 ? chosen[0] : null;
        Add("Open", "\uE8E5", OpenChosen, one is not null, "Enter");
        if (IsTop) return menu;
        Add("Read or change…", "\uE70F", ReadChosen, one is { IsFolder: false } && Server.Length == 0 && !main.Model.IsDemo);
        // On this PC there is nothing to bring here from this PC.
        Add("Download", "\uE896", Download, Server.Length > 0);
        Add($"Copy to {Beside?.InWords}", "\uE8C8", () => Across(false), Beside is not null);
        Add($"Move to {Beside?.InWords}", "\uE8DE", () => Across(true), Beside is not null);
        Line();
        Add("Cut", "\uE8C6", Cut, key: "Ctrl+X");
        Add("Copy", "\uE8C8", Copy, key: "Ctrl+C");
        Add("Paste into it", "\uE77F", () => _ = Paste(one!.Path), one is { IsFolder: true }, can: FileClip.IsThere);
        Line();
        Add("Unpack here", "\uE8B7", Unpack, one is { IsArchive: true });
        Add("Pack into an archive", "\uE7B8", Compress);
        Add("Copy path", "\uE71B", CopyPath, key: "Ctrl+Shift+C");
        Line();
        Add("Rename", "\uE8AC", Rename, one is not null, "F2");
        Add("Delete", "\uE74D", Delete, key: "Del");
        Line();
        Add("Properties", "\uE946", ShowProperties, key: "Alt+Enter");
        return menu;
    }

    /// <summary>What can be done with the folder that is shown.</summary>
    private MenuFlyout Around()
    {
        var menu = new MenuFlyout();
        var make = new MenuFlyoutSubItem { Text = "New", Icon = new FontIcon { Glyph = "\uE710" }, Items = { Entry("Folder", "\uE8B7", () => New(true), "Ctrl+Shift+N"), Entry("Text file", "\uE8A5", () => New(false)) } };
        foreach (var item in new MenuFlyoutItemBase[]
        {
            Entry("Refresh", "\uE72C", () => _ = Refresh(), "F5"), new MenuFlyoutSeparator(), Entry("Paste", "\uE77F", Paste, "Ctrl+V", FileClip.IsThere), make, Entry("Upload…", "\uE898", Upload), Entry("Select all", "\uE8B3", All, "Ctrl+A"), new MenuFlyoutSeparator(), Entry("Properties", "\uE946", ShowProperties, "Alt+Enter"),
        }) menu.Items.Add(item);
        return menu;
    }

    // Dragging

    private void DragRows(object sender, DragItemsStartingEventArgs args)
    {
        List<FileEntry> files = [.. args.Items.OfType<FileRow>().Select(r => r.Entry)];
        if (framing || IsTop || files.Count == 0) { args.Cancel = true; return; }
        FileClip.Drag(args.Data, new(Server, files, false));
        args.Data.RequestedOperation = DataPackageOperation.Copy | DataPackageOperation.Move;
        pressed = false;
    }

    /// <summary>The sign and the name of a file, by which it is taken. Beside them the mouse draws a frame, as in the system's file manager.</summary>
    private bool IsOnName(object source)
    {
        for (var item = source as DependencyObject; item is not null && !ReferenceEquals(item, Room); item = VisualTreeHelper.GetParent(item)) if (item is FrameworkElement { Tag: "drag" }) return true;
        return false;
    }

    /// <summary>The list takes files along only where they can be taken; it has to know that before somebody presses.</summary>
    private void Hover(object sender, PointerRoutedEventArgs args)
    {
        if (pressed || args.Pointer.IsInContact) return;
        var takes = !IsTop && IsOnName(args.OriginalSource);
        if (Now.CanDragItems != takes) Now.CanDragItems = takes;
    }

    /// <summary>The folder below the pointer, or the one that is shown.</summary>
    private (string Path, string Name, ListViewItem? Line) Below(DragEventArgs args)
    {
        foreach (var item in VisualTreeHelper.FindElementsInHostCoordinates(args.GetPosition(null), Now)) if (item is ListViewItem { Content: FileRow { Entry.IsFolder: true } row } line) return (row.Entry.Path, row.Name, line);
        return (Folder, Beside is null ? Named : InWords, null);
    }

    private void OverDrop(object sender, DragEventArgs args)
    {
        var (path, name, line) = Below(args);
        if (path.Length == 0 || !FileClip.Over(args, Server, path, Paths, name)) { NoDrop(sender, args); return; }
        var at = line?.TransformToVisual(Room).TransformPoint(default);
        (Target.Margin, Target.Width, Target.Height, Target.HorizontalAlignment, Target.VerticalAlignment) = line is null ? (new Thickness(2), double.NaN, double.NaN, HorizontalAlignment.Stretch, VerticalAlignment.Stretch) : (new Thickness(at!.Value.X, at.Value.Y, 0, 0), line.ActualWidth, line.ActualHeight, HorizontalAlignment.Left, VerticalAlignment.Top);
        Target.Visibility = Visibility.Visible;
    }

    private void NoDrop(object sender, DragEventArgs args) => Target.Visibility = Visibility.Collapsed;

    private void Dropped(object sender, DragEventArgs args)
    {
        NoDrop(sender, args);
        var (path, _, _) = Below(args);
        if (path.Length > 0) FileClip.Drop(args, Server, path, Paths);
    }

    // The frame of the mouse

    /// <summary>For the test: what the mouse does here.</summary>
    internal string Mouse => $"{(framing ? "frames" : pressed ? "is pressed" : "is up")}{(Now.CanDragItems ? ", can take files" : "")}{(Scroller is null ? ", nothing scrolls" : "")}";

    /// <summary>When the buttons for back and forward of a mouse were used here, so that the window does not go back as well.</summary>
    internal static ulong Took { get; private set; }

    private readonly DispatcherTimer pull = new() { Interval = TimeSpan.FromMilliseconds(30) };
    private bool pressed, framing, adds;
    private Point from, last;
    private HashSet<int> kept = [], held = [];

    private ScrollViewer? Scroller => field is { } known && IsIn(known, Now) ? known : field = Below<ScrollViewer>(Now);
    private static bool IsIn(DependencyObject? item, DependencyObject place) { for (; item is not null; item = VisualTreeHelper.GetParent(item)) if (ReferenceEquals(item, place)) return true; return false; }
    private static T? Below<T>(DependencyObject item) where T : DependencyObject
    {
        for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) { var child = VisualTreeHelper.GetChild(item, i); if ((child as T ?? Below<T>(child)) is { } found) return found; }
        return null;
    }

    private void Press(object sender, PointerRoutedEventArgs args)
    {
        var point = args.GetCurrentPoint(Room);
        if (point.Properties.IsXButton1Pressed || point.Properties.IsXButton2Pressed)
        {
            Took = point.Timestamp;
            args.Handled = true;
            if (point.Properties.IsXButton1Pressed) Back(); else Ahead();
            return;
        }
        // Also on what is chosen already.
        picks++;
        if (args.Pointer.PointerDeviceType == PointerDeviceType.Touch || !point.Properties.IsLeftButtonPressed) return;
        for (var item = args.OriginalSource as DependencyObject; item is not null && !ReferenceEquals(item, Room); item = VisualTreeHelper.GetParent(item)) if (item is FrameworkElement { Tag: "drag" } or Microsoft.UI.Xaml.Controls.Primitives.ScrollBar or TextBox or Button or TeachingTip) return;
        if (Scroller is not { } scroller) return;
        (pressed, adds) = (true, Pressed(VirtualKey.Control) || Pressed(VirtualKey.Shift));
        (last, from) = (point.Position, new(point.Position.X + scroller.HorizontalOffset, point.Position.Y + scroller.VerticalOffset));
        kept = adds ? [.. Now.SelectedItems.OfType<FileRow>().Select(rows.IndexOf)] : [];
        if (Spoken.Row(args.OriginalSource) is not null) return;
        // Nothing there can have the keys, so Windows would take them away from the files once the click is over.
        args.Handled = true;
        Near.Focus(FocusState.Pointer);
    }

    private void Move(object sender, PointerRoutedEventArgs args)
    {
        Hover(sender, args);
        if (!pressed) return;
        last = args.GetCurrentPoint(Room).Position;
        if (Scroller is not { } scroller) return;
        if (!framing)
        {
            if (Math.Abs(last.X + scroller.HorizontalOffset - from.X) + Math.Abs(last.Y + scroller.VerticalOffset - from.Y) < 6) return;
            framing = true;
            held = [.. Now.SelectedItems.OfType<FileRow>().Select(rows.IndexOf)];
            Room.CapturePointer(args.Pointer);
            Frame.Visibility = Visibility.Visible;
            pull.Start();
        }
        Stretch();
    }

    /// <summary>Where the files are in what can be scrolled.</summary>
    private (FileGrid Grid, double X, double Y) Shape()
    {
        if (Now == InSmall) return (new(270, 30, Math.Max(1, (int)((Now.ActualHeight - 12) / 30)), true), 0, 4);
        if (Now == InIcons) return (new(112, 128, Math.Max(1, (int)((Now.ActualWidth - 8) / 112)), false), 4, 4);
        var high = Enumerable.Range(0, rows.Count).Select(i => Now.ContainerFromIndex(i) as ListViewItem).FirstOrDefault(c => c is { ActualHeight: > 0 })?.ActualHeight ?? 30;
        return (new(Now.ActualWidth, high, 1, false), 0, 4);
    }

    /// <summary>What the frame touches is chosen, and what it touched before no more.</summary>
    private void Stretch()
    {
        if (Scroller is not { } scroller) return;
        double x = Math.Clamp(last.X, 0, Room.ActualWidth), y = Math.Clamp(last.Y, 0, Room.ActualHeight);
        double left = from.X - scroller.HorizontalOffset, top = from.Y - scroller.VerticalOffset;
        Canvas.SetLeft(Frame, Math.Max(0, Math.Min(x, left)));
        Canvas.SetTop(Frame, Math.Max(0, Math.Min(y, top)));
        (Frame.Width, Frame.Height) = (Math.Min(Room.ActualWidth, Math.Max(x, left)) - Math.Max(0, Math.Min(x, left)), Math.Min(Room.ActualHeight, Math.Max(y, top)) - Math.Max(0, Math.Min(y, top)));
        var (grid, padX, padY) = Shape();
        double atX = x + scroller.HorizontalOffset, atY = y + scroller.VerticalOffset;
        HashSet<int> touched = [.. grid.In(Math.Min(atX, from.X) - padX, Math.Min(atY, from.Y) - padY, Math.Max(atX, from.X) - padX, Math.Max(atY, from.Y) - padY, rows.Count)];
        if (adds) touched.SymmetricExceptWith(kept);
        filling = true;
        foreach (var gone in held.Except(touched)) Now.DeselectRange(new ItemIndexRange(gone, 1));
        foreach (var come in touched.Except(held)) Now.SelectRange(new ItemIndexRange(come, 1));
        filling = false;
        held = touched;
        Told?.Invoke();
    }

    /// <summary>At the edge the files move along.</summary>
    private void Pull()
    {
        if (Scroller is not { } scroller) return;
        double down = last.Y > Room.ActualHeight - 4 ? 24 : last.Y < 4 ? -24 : 0, right = last.X > Room.ActualWidth - 4 ? 24 : last.X < 4 ? -24 : 0;
        if (down == 0 && right == 0) return;
        scroller.ChangeView(scroller.HorizontalOffset + right, scroller.VerticalOffset + down, null, disableAnimation: true);
        Stretch();
    }

    private void Release(object sender, PointerRoutedEventArgs args)
    {
        if (!pressed) return;
        pressed = false;
        if (!framing)
        {
            // Beside the files nothing is chosen any more.
            if (Spoken.Row(args.OriginalSource) is not null) return;
            if (!adds) Now.SelectedItems.Clear();
            args.Handled = true;
            DispatcherQueue.TryEnqueue(KeepKeys);
            return;
        }
        var chosen = held;
        Room.ReleasePointerCapture(args.Pointer);
        Unframe();
        // The line below the pointer takes this for a click on it.
        DispatcherQueue.TryEnqueue(() =>
        {
            HashSet<int> chosenNow = [.. Now.SelectedItems.OfType<FileRow>().Select(rows.IndexOf)];
            if (chosenNow.SetEquals(chosen)) return;
            Now.SelectedItems.Clear();
            foreach (var at in chosen) Now.SelectRange(new ItemIndexRange(at, 1));
        });
        args.Handled = true;
    }

    private void Unframe()
    {
        if (!framing) return;
        (framing, pressed) = (false, false);
        pull.Stop();
        Frame.Visibility = Visibility.Collapsed;
    }
}

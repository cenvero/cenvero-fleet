// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;

namespace Fleet.App.Views;

/// <summary>The parts of a server's page, in the order of the bar.</summary>
public enum Part { Summary, Services, Files, Logs, Network, Health, Changes }

/// <summary>Which server to show, and what of it.</summary>
public sealed record ServerPlace(string Name, Part Part = Part.Summary, string? Folder = null);

/// <summary>
/// One server. Every server gets a page of its own, and everything on it is
/// made for that server: nothing of another one can stay behind.
/// </summary>
public sealed partial class ServerPage : UserControl, IPlace
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly CancellationTokenSource left = new();
    private readonly Dictionary<Part, FrameworkElement> parts = [];
    private readonly StackPanel tools = new() { Orientation = Orientation.Horizontal, Spacing = 6 };
    private ServerPlace place = new("");
    private AboutServer about = null!;
    private string offered = "";
    internal static readonly string[] Titles = ["Summary", "Services", "Files", "Logs", "Network", "Health", "Changed files"];
    private int going;

    /// <summary>Beside another server: the pages stand above both, and here is told when one of them was chosen in here.</summary>
    private readonly Action<Part>? turned;

    public ServerPage(Action<Part>? turned = null)
    {
        this.turned = turned;
        InitializeComponent();
        if (IsHalf) Top.Visibility = Visibility.Collapsed;
        SizeChanged += (_, _) => Shorten();
        ToolTipService.SetToolTip(Parts.Items[(int)Part.Services], Glossary.Services);
        ToolTipService.SetToolTip(Parts.Items[(int)Part.Network], Glossary.OpenPorts);
    }

    /// <summary>Tools whose words go when there is little room beside the name of the server, and below which width.</summary>
    private readonly List<(Button Tool, double Room)> shorter = [];
    private void Shorten()
    {
        if (ActualWidth <= 0) return;
        foreach (var (tool, room) in shorter) if (tool.Content is StackPanel words) words.Children[1].Visibility = ActualWidth >= room ? Visibility.Visible : Visibility.Collapsed;
    }

    /// <summary>For the test and the pictures.</summary>
    internal string Server => place.Name;
    internal FilesView? Files => parts.GetValueOrDefault(Part.Files) as FilesView;
    internal void Choose(Part part)
    {
        if (!IsHalf) { Parts.SelectedItem = Parts.Items[(int)part]; return; }
        Now = part;
        ShowPart();
    }

    /// <summary>To another page from in here. Beside another server that one goes along.</summary>
    private void Turn(Part part) { if (turned is not null) turned(part); else Choose(part); }

    public FrameworkElement Details => about;
    /// <summary>What there is to know about the server stands beside its summary, for those who want it.</summary>
    private bool IsHalf => turned is not null;
    public bool HasDetails => !IsHalf && main.Preferences.ServerMore && Now == Part.Summary && about is not null;
    public void LetGo() => TellMore(false);
    /// <summary>How high the tabs are. What lies over the page begins below them.</summary>
    internal double Tabs => Top.ActualHeight;
    internal Part Now { get; private set; }

    internal void TellMore(bool now)
    {
        main.Preferences.ServerMore = now;
        if (!Script.Active) main.Preferences.Save();
        Show();
        main.FitDetails();
    }

    internal static bool IsOffered(AppModel model, Part part) => part switch { Part.Health => model.Has("health"), Part.Changes => model.Has("drift"), _ => true };
    private bool IsThere(Part part) => IsOffered(main.Model, part);
    /// <summary>A number stands only where something is wrong.</summary>
    private int Bad(Part part) => part switch
    {
        Part.Services => main.Model.Facts.Of(place.Name)?.Telling.Count(s => s.Failed) ?? 0,
        Part.Health => main.Model.Features.HealthOf(place.Name)?.Checks?.Count(c => c.State == "problem") ?? 0,
        Part.Changes => main.Model.Features.WatchedOn(place.Name)?.Files?.Count(f => f.HasChanged) ?? 0,
        _ => 0,
    };

    private void ShowTabs()
    {
        foreach (var (at, item) in Parts.Items.Index())
        {
            item.Visibility = IsThere((Part)at) ? Visibility.Visible : Visibility.Collapsed;
            item.Text = Bad((Part)at) is > 0 and var bad ? $"{Titles[at]}  {bad}" : Titles[at];
        }
    }

    public UIElement Tools => tools;
    public bool Land() => Parts.SelectedItem?.Focus(FocusState.Programmatic) == true;

    public void Come(object? what, bool isNew)
    {
        place = what as ServerPlace ?? place;
        about = new AboutServer(place.Name, OpenFolder);
        main.Model.PropertyChanged += Changed;
        main.Model.Jobs.PropertyChanged += JobsChanged;
        main.Model.Features.PropertyChanged += FeaturesChanged;
        main.Model.Facts.Read += Read;
        Show();
        Loaded += (_, _) => { if (place.Part == Part.Summary) ShowPart(); else Choose(place.Part); };
        main.Model.Facts.Look(place.Name);
    }

    public void Leave()
    {
        main.Model.PropertyChanged -= Changed;
        main.Model.Jobs.PropertyChanged -= JobsChanged;
        main.Model.Features.PropertyChanged -= FeaturesChanged;
        main.Model.Facts.Read -= Read;
        left.Cancel();
    }

    private void Changed(object? sender, PropertyChangedEventArgs args)
    {
        if (args.PropertyName is nameof(AppModel.Servers) or nameof(AppModel.Insights)) Show();
        if (args.PropertyName is nameof(AppModel.Past)) main.Model.Facts.Look(place.Name);
    }

    private void JobsChanged(object? sender, PropertyChangedEventArgs args)
    {
        // What was done to the server may have changed it.
        var now = main.Model.Jobs.Active.Count(r => r.On(place.Name) is { IsOver: false });
        if (now < going) main.Model.Facts.Look(place.Name, again: true);
        going = now;
        Show();
    }

    private void FeaturesChanged(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName is "health" or "drift") Show(); }
    private void Read(string server) { if (server == place.Name) Show(); }

    private void Show()
    {
        var model = main.Model;
        var (server, facts) = (model.Server(place.Name), model.Facts.Of(place.Name));
        about.Show();
        if (!IsHalf) ShowTools(server);
        ShowTabs();
        (parts.GetValueOrDefault(Part.Summary) as SummaryPanel)?.Show(server, facts);
        (parts.GetValueOrDefault(Part.Network) as NetworkPanel)?.Show(facts?.Detail?.Record);
    }

    private void ShowTools(Server? server)
    {
        var name = place.Name;
        var lost = server?.Health == Health.Offline;
        var now = $"{server is null} {lost} {main.Model.HasTerminal(name)} {main.Model.CanOpenShell(name)} {main.Model.Has("connection")}";
        if (now == offered) return;
        offered = now;
        tools.Children.Clear();
        shorter.Clear();
        if (server is null) return;
        void Add(string title, string glyph, Action act, double room, string about)
        {
            var tool = Pane.Act(title, glyph, act);
            ToolTipService.SetToolTip(tool, about);
            shorter.Add((tool, room));
            tools.Children.Add(tool);
        }
        if (lost) tools.Children.Add(Pane.Act("Reconnect", "\uE72C", () => main.Model.Reconnect(name)));
        else
        {
            if (main.Model.HasTerminal(name)) Add("Shell", "\uE756", () => main.OpenTerminal(name), 600, "Open a terminal");
            Add("Files", "\uE8B7", () => Choose(Part.Files), 600, "Its files");
            if (main.Model.CanOpenShell(name)) Add(TerminalWindow.Called, TerminalWindow.Glyph, () => main.OpenFloating(name), 800, $"{TerminalWindow.Called}. {TerminalWindow.About} ({TerminalWindow.Keys})");
        }
        // This one keeps its word in every window: somebody whose server has moved looks for it.
        if (main.Model.Has("connection")) Add(ServerMenu.Configuration, ServerMenu.Gear, () => main.Configure(name), 0, ServerMenu.ConfigurationAbout);
        Shorten();
        var more = new Button { Style = Controls.Paint.Style("QuietButton"), Padding = default, Width = 28, Height = 28, HorizontalContentAlignment = HorizontalAlignment.Center, Content = new FontIcon { Glyph = "\uE712", FontSize = 14 } };
        AutomationProperties.SetName(more, $"More for {name}");
        more.Click += (_, _) => ServerMenu.For(main, [name], isOpen: true).ShowAt(more);
        tools.Children.Add(more);
    }

    /// <summary>Beside another one there is no room for all that is known, so it is told on the page of this one alone.</summary>
    private void More()
    {
        if (IsHalf) { main.Preferences.ServerMore = true; main.Open(place.Name); } else TellMore(true);
    }

    private void ChoosePart(SelectorBar sender, SelectorBarSelectionChangedEventArgs args)
    {
        if (Parts.SelectedItem is not { } item) return;
        Now = (Part)Parts.Items.IndexOf(item);
        item.StartBringIntoView();
        ShowPart();
    }

    /// <summary>Shows a folder on the part for files.</summary>
    internal void OpenFolder(string folder)
    {
        place = place with { Folder = folder };
        Files?.Open(folder);
        Turn(Part.Files);
    }

    /// <summary>Shows the log of a service.</summary>
    private void OpenLog(string unit)
    {
        log = unit;
        (parts.GetValueOrDefault(Part.Logs) as LogsPanel)?.Choose(unit);
        Turn(Part.Logs);
    }

    private string? log;

    /// <summary>Parts are made when they are first looked at and stay until the page is left.</summary>
    private void ShowPart()
    {
        if (!IsLoaded) return;
        var part = Now;
        if (!parts.TryGetValue(part, out var view))
        {
            var name = place.Name;
            parts[part] = view = part switch
            {
                Part.Files => new FilesView(name, left.Token, place.Folder, hasTree: false),
                Part.Services => new ServicesPanel(name, left.Token, OpenLog),
                Part.Logs => new LogsPanel(name, left.Token, log),
                // An older Fleet only knows what it has opened itself.
                Part.Network => main.Model.Has("ports") ? new PortsPanel(name, left.Token) : new NetworkPanel(name),
                Part.Health => new HealthPanel(name, left.Token),
                Part.Changes => new ChangesPanel(name, left.Token),
                _ => new SummaryPanel(name, OpenLog, Turn, part => (IsThere(part), Bad(part)), More, IsHalf),
            };
            Place.Children.Add(view);
            Show();
        }
        ShowTabs();
        main.FitDetails();
        foreach (var other in parts.Values) other.Visibility = other == view ? Visibility.Visible : Visibility.Collapsed;
    }
}

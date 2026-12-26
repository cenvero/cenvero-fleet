// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Microsoft.UI.Xaml.Navigation;

namespace Fleet.App.Views;

/// <summary>The parts of a server's page, in the order of the bar.</summary>
public enum Part { Summary, Services, Files, Logs, Network }

/// <summary>Which server to show, and what of it.</summary>
public sealed record ServerPlace(string Name, Part Part = Part.Summary, string? Folder = null);

/// <summary>
/// One server. Every server gets a page of its own, and everything on it is
/// made for that server: nothing of another one can stay behind.
/// </summary>
public sealed partial class ServerPage : Page, IPlace
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly CancellationTokenSource left = new();
    private readonly Dictionary<Part, FrameworkElement> parts = [];
    private readonly StackPanel tools = new() { Orientation = Orientation.Horizontal, Spacing = 6 };
    private ServerPlace place = new("");
    private AboutServer about = null!;
    private string offered = "";
    private int going;

    public ServerPage()
    {
        InitializeComponent();
        Controls.Motion.Follow(Parts);
        ToolTipService.SetToolTip(Parts.Items[(int)Part.Services], Help.Services);
        ToolTipService.SetToolTip(Parts.Items[(int)Part.Network], Help.Network);
    }

    /// <summary>For the test and the pictures.</summary>
    internal string Server => place.Name;
    internal FilesPanel? Files => parts.GetValueOrDefault(Part.Files) as FilesPanel;
    internal void Choose(Part part) => Parts.SelectedItem = Parts.Items[(int)part];

    public FrameworkElement Details => about;
    public UIElement Tools => tools;

    protected override void OnNavigatedTo(NavigationEventArgs args)
    {
        place = args.Parameter as ServerPlace ?? place;
        about = new AboutServer(place.Name, OpenFolder);
        main.Model.PropertyChanged += Changed;
        main.Model.Jobs.PropertyChanged += JobsChanged;
        main.Model.Facts.Read += Read;
        Show();
        Loaded += (_, _) => { if (place.Part == Part.Summary) ShowPart(); else Choose(place.Part); };
        main.Model.Facts.Look(place.Name);
    }

    protected override void OnNavigatedFrom(NavigationEventArgs args)
    {
        main.Model.PropertyChanged -= Changed;
        main.Model.Jobs.PropertyChanged -= JobsChanged;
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

    private void Read(string server) { if (server == place.Name) Show(); }

    private void Show()
    {
        var model = main.Model;
        var (server, facts) = (model.Server(place.Name), model.Facts.Of(place.Name));
        about.Show();
        ShowTools(server);
        Parts.Items[1].Text = facts?.Services?.Count is > 0 and var services ? $"Services  {services}" : "Services";
        Parts.Items[4].Text = facts?.Detail?.Record.OpenPorts.Distinct().Count() is > 0 and var ports ? $"Network  {ports}" : "Network";
        (parts.GetValueOrDefault(Part.Summary) as SummaryPanel)?.Show(server, facts);
        (parts.GetValueOrDefault(Part.Network) as NetworkPanel)?.Show(facts?.Detail?.Record);
    }

    private void ShowTools(Server? server)
    {
        var name = place.Name;
        var lost = server?.Health == Health.Offline;
        var now = $"{server is null} {lost} {main.Model.HasTerminal(name)}";
        if (now == offered) return;
        offered = now;
        tools.Children.Clear();
        if (server is null) return;
        if (lost) tools.Children.Add(Pane.Act("Reconnect", "\uE72C", () => main.Model.Reconnect(name)));
        else
        {
            if (main.Model.HasTerminal(name)) tools.Children.Add(Pane.Act("Shell", "\uE756", () => main.OpenTerminal(name)));
            tools.Children.Add(Pane.Act("Files", "\uE8B7", () => Choose(Part.Files)));
        }
        var more = new Button { Style = Controls.Paint.Style("QuietButton"), Padding = default, Width = 28, Height = 28, HorizontalContentAlignment = HorizontalAlignment.Center, Content = new FontIcon { Glyph = "\uE712", FontSize = 14 } };
        AutomationProperties.SetName(more, $"More for {name}");
        more.Click += (_, _) => ServerMenu.For(main, [name], isOpen: true).ShowAt(more);
        tools.Children.Add(more);
    }

    private void ChoosePart(SelectorBar sender, SelectorBarSelectionChangedEventArgs args) => ShowPart();

    /// <summary>Shows a folder on the part for files.</summary>
    internal void OpenFolder(string folder)
    {
        place = place with { Folder = folder };
        Files?.Open(folder);
        Choose(Part.Files);
    }

    /// <summary>Shows the log of a service.</summary>
    private void OpenLog(string unit)
    {
        log = unit;
        (parts.GetValueOrDefault(Part.Logs) as LogsPanel)?.Choose(unit);
        Choose(Part.Logs);
    }

    private string? log;

    /// <summary>Parts are made when they are first looked at and stay until the page is left.</summary>
    private void ShowPart()
    {
        if (!IsLoaded || Parts.SelectedItem is not { } item) return;
        var part = (Part)Parts.Items.IndexOf(item);
        if (!parts.TryGetValue(part, out var view))
        {
            var name = place.Name;
            parts[part] = view = part switch
            {
                Part.Files => new FilesPanel(name, left.Token, place.Folder),
                Part.Services => new ServicesPanel(name, left.Token, OpenLog),
                Part.Logs => new LogsPanel(name, left.Token, log),
                Part.Network => new NetworkPanel(name),
                _ => new SummaryPanel(name, OpenLog, () => Choose(Part.Services)),
            };
            Place.Children.Add(view);
            Show();
        }
        foreach (var other in parts.Values) other.Visibility = other == view ? Visibility.Visible : Visibility.Collapsed;
    }
}
